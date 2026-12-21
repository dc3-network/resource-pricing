// resource-pricing: a public dataset of cloud and hardware list prices.
// Copyright (C) 2026 DC3 Network Inc.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package aws

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Component prices come from the price maps AWS's pricing pages resolve their price tokens against: the EBS pricing page
// (https://aws.amazon.com/ebs/pricing/) writes "{priceOf!ec2/ebs!Storage!General!Purpose!GB!Mo} per GB-month of provisioned
// storage", the EC2 on-demand page "{priceOf!datatransfer/datatransfer!DataTransfer!External!Outbound!Next!40!TB}" and the VPC
// pricing page (https://aws.amazon.com/vpc/pricing/) the public IPv4 address charge. A token's path names the map
// (service/file) and its key, with "!" for spaces, the row in each location; each map is one request. Rows carry the Price
// List rate code: the egress rows are the AWSDataTransfer offer's "DataTransfer-Out-Bytes" tiers to "External", in GB with
// beginRange and endRange in GB, and the IPv4 row is the AmazonVPC offer's "PublicIPv4:InUseAddress", "$0.005 per In-use
// public IPv4 address per hour" (both matched in us-east-1 on 2026-12-20).
const (
	mapsURL     = "https://" + host + "/pricing/2.0/meteredUnitMaps/"
	ebsURL      = mapsURL + "ec2/" + currency + "/current/ebs.json"
	transferURL = mapsURL + "datatransfer/" + currency + "/current/datatransfer.json"
	vpcURL      = mapsURL + "vpc/" + currency + "/current/vpc.json"
)

// volumes are the EBS volume types sold, by their price map key: the capacity price per GB-month of provisioned storage,
// keyed by the volume's API name. The adaptive types (gp3a, io2a) are left out: they are charged per GB-month of storage
// used, in tiers, not per GB provisioned, and their map keys are opaque hashes the EBS page alone labels.
var volumes = []struct{ key, sku string }{
	{"Storage General Purpose gp2 GB Mo", "gp2"},
	{"Storage General Purpose gp3 GB Mo", "gp3"},
	{"Storage Provisioned IOPS io1 GB Mo", "io1"},
	{"Storage Provisioned IOPS io2 GB month", "io2"},
	{"Storage Throughput Optimized HDD st1 GB Mo", "st1"},
	{"Storage Cold HDD sc1 GB Mo", "sc1"},
	{"Storage Magnetic standard GB Mo", "standard"},
}

// egressKey prefixes the internet egress tiers' keys, egressTiers, in tier order. The map repeats each tier under "New" and
// "No Wavelength" keys at the same rate code; those are not read.
const egressKey = "DataTransfer External Outbound "

var egressTiers = []string{"Next 10 TB", "Next 40 TB", "Next 100 TB", "Greater than 150 TB"}

// ipv4Key is the in-use public IPv4 address, charged per address per hour.
const ipv4Key = "Hourly charge for In use Public IPv4 Addresses per Hrs"

// lastTier is the EndingRange of an open-ended tier.
const lastTier = "Inf"

// freeAllowance is the data transfer out to the internet AWS gives free, as the EC2 on-demand page states it: "AWS customers
// receive 100 GB of free data transfer out to the internet free each month, aggregated across all AWS Services and Regions
// (except China and GovCloud)".
const freeAllowance = "100 GB per month, aggregated across all AWS services and Regions"

// govCloud prefixes the GovCloud regions, which the free allowance excludes.
const govCloud = "us-gov-"

// Sanity floors of a full run: today the published locations hold 347 volume prices (every region all seven types; most
// Local Zones gp2 only), 296 egress tiers (74 locations of four) and 74 IPv4 prices. A renamed key empties its component.
const (
	minVolumes = 300
	minEgress  = 250
	minIPv4    = 60
)

// priceMap is one price map: its rows keyed by location name, then by key.
type priceMap struct {
	Manifest manifest                   `json:"manifest"`
	Regions  map[string]map[string]rate `json:"regions"`
}

// rate is a price map row; a tier's bounds are in the unit its price is per.
type rate struct {
	RateCode      string `json:"rateCode"`
	Price         string `json:"price"`
	StartingRange string `json:"StartingRange,omitempty"`
	EndingRange   string `json:"EndingRange,omitempty"`
}

// componentMaps are the three price maps a run reads.
type componentMaps struct {
	ebs, transfer, vpc priceMap
}

// mapSpecs name each price map's URL, manifest source and whether a key is read, for fetching and fixture trimming alike.
var mapSpecs = []struct {
	url, source string
	read        func(key string) bool
}{
	{ebsURL, "ebs", func(k string) bool { return volumeSku(k) != "" }},
	{transferURL, "datatransfer", func(k string) bool { return egressTier(k) >= 0 }},
	{vpcURL, "vpc", func(k string) bool { return k == ipv4Key }},
}

// volumeSku returns the volume type of a price map key, or "".
func volumeSku(key string) string {
	for _, v := range volumes {
		if v.key == key {
			return v.sku
		}
	}

	return ""
}

// egressTier returns the tier index of a price map key, or -1.
func egressTier(key string) int {
	for i, t := range egressTiers {
		if key == egressKey+t {
			return i
		}
	}

	return -1
}

// fetchComponents reads the three price maps, failing with format_changed when one is not the map in USD.
func (c *Collector) fetchComponents(ctx context.Context) (componentMaps, error) {
	var cm componentMaps
	dst := []*priceMap{&cm.ebs, &cm.transfer, &cm.vpc}

	for i, s := range mapSpecs {
		if err := c.client.GetJSON(ctx, s.url, nil, dst[i]); err != nil {
			return componentMaps{}, err
		}

		if dst[i].Manifest.CurrencyCode != currency || dst[i].Manifest.Source != s.source {
			return componentMaps{}, collector.Fail(collector.ClassFormat)
		}
	}

	return cm, nil
}

// componentCounts counts the component records of a run, per component.
type componentCounts struct {
	volumes, egress, ipv4 int
}

// components returns the component records of a location: its volume prices, egress tiers and IPv4 price, each when the maps
// price it there (a Local Zone sells fewer volume types; a few locations have no egress or IPv4 row).
func (m componentMaps) components(loc location) ([]*model.CloudOffer, componentCounts, error) {
	var out []*model.CloudOffer
	var n componentCounts

	for _, v := range volumes {
		r, ok := m.ebs.Regions[loc.Name][v.key]

		if !ok {
			continue
		}

		o, oErr := volume(loc, v.sku, r)

		if oErr != nil {
			return nil, componentCounts{}, oErr
		}

		if o != nil {
			out = append(out, o)
			n.volumes++
		}
	}

	tiers, tErr := egress(loc, m.transfer.Regions[loc.Name])

	if tErr != nil {
		return nil, componentCounts{}, tErr
	}

	out = append(out, tiers...)
	n.egress = len(tiers)

	if r, ok := m.vpc.Regions[loc.Name][ipv4Key]; ok {
		o, oErr := ipv4(loc, r)

		if oErr != nil {
			return nil, componentCounts{}, oErr
		}

		if o != nil {
			out = append(out, o)
			n.ipv4++
		}
	}

	return out, n, nil
}

// add returns the sum of two counts.
func (n componentCounts) add(o componentCounts) componentCounts {
	return componentCounts{volumes: n.volumes + o.volumes, egress: n.egress + o.egress, ipv4: n.ipv4 + o.ipv4}
}

// total is the component records counted.
func (n componentCounts) total() int {
	return n.volumes + n.egress + n.ipv4
}

// checkComponents fails with format_changed when a full run yields implausibly few records of a component.
func checkComponents(n componentCounts, capped bool) error {
	if !capped && (n.volumes < minVolumes || n.egress < minEgress || n.ipv4 < minIPv4) {
		return collector.Fail(collector.ClassFormat)
	}

	return nil
}

// volume builds the block storage record of a volume type: the price per GB-month, per GiB (times 1.073741824) over 728
// hours. A row without a positive price is skipped.
func volume(loc location, sku string, r rate) (*model.CloudOffer, error) {
	stated, normalized, ok, pErr := statedPrice(r.Price)

	if pErr != nil || !ok {
		return nil, pErr
	}

	amount := collector.MonthlyToHourly(new(big.Rat).Mul(stated, perGiB))
	attrs := map[string]string{"storage_type": "block", "stated_price": normalized, "stated_unit": "GB-month"}

	return component(loc, sku, "storage_gib", model.Component_COMPONENT_STORAGE_GIB, hourly(amount), attrs), nil
}

// egress builds the internet egress records of a location, one per tier, priced per GB and published per GiB. The tiers must
// be the four of egressTiers, each starting where the one before ends, from 0 GB to an open end; a location without any is
// skipped. Bounds are per month in GB, published in GiB.
func egress(loc location, rows map[string]rate) ([]*model.CloudOffer, error) {
	var tiers []rate

	for _, t := range egressTiers {
		if r, ok := rows[egressKey+t]; ok {
			tiers = append(tiers, r)
		}
	}

	if len(tiers) == 0 {
		return nil, nil
	}

	if len(tiers) != len(egressTiers) || tiers[0].StartingRange != "0" || tiers[len(tiers)-1].EndingRange != lastTier {
		return nil, collector.Fail(collector.ClassFormat)
	}

	out := make([]*model.CloudOffer, 0, len(tiers))

	for i, r := range tiers {
		if i > 0 && r.StartingRange != tiers[i-1].EndingRange {
			return nil, collector.Fail(collector.ClassFormat)
		}

		o, oErr := egressRecord(loc, r)

		if oErr != nil {
			return nil, oErr
		}

		if o != nil {
			out = append(out, o)
		}
	}

	return out, nil
}

// egressRecord builds one egress tier's record, or nil for a tier without a positive price.
func egressRecord(loc location, r rate) (*model.CloudOffer, error) {
	stated, normalized, ok, pErr := statedPrice(r.Price)

	if pErr != nil || !ok {
		return nil, pErr
	}

	from, fErr := gibBound(r.StartingRange)
	amount, aErr := decimal.Format(new(big.Rat).Mul(stated, perGiB), r.Price)

	if fErr != nil || aErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	attrs := map[string]string{"stated_price": normalized, "stated_unit": "GB", "tier_from_gib": from}

	if r.EndingRange != lastTier {
		to, tErr := gibBound(r.EndingRange)

		if tErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		attrs["tier_to_gib"] = to
	}

	if !strings.HasPrefix(loc.Code, govCloud) {
		attrs["free_allowance"] = freeAllowance
	}

	p := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_GIB, Currency: currency, Amount: amount}

	return component(loc, "internet", "egress_gib.from-"+r.StartingRange+"gb", model.Component_COMPONENT_EGRESS_GIB, p, attrs), nil
}

// ipv4 builds the public IPv4 address record: the in-use address's price per hour, as stated.
func ipv4(loc location, r rate) (*model.CloudOffer, error) {
	_, amount, ok, pErr := statedPrice(r.Price)

	if pErr != nil || !ok {
		return nil, pErr
	}

	return component(loc, "public-ipv4", "ipv4", model.Component_COMPONENT_IPV4, hourly(amount), map[string]string{}), nil
}

// perGiB converts a price per GB to one per GiB: 2^30 / 10^9.
var perGiB = big.NewRat(int64(collector.GiB), int64(collector.GB))

// statedPrice parses a price map amount ("0.0800000000") into its value and normalized form ("0.08"), reporting whether it is
// positive; it fails with parse_error on one that is not a decimal.
func statedPrice(s string) (*big.Rat, string, bool, error) {
	n, nErr := decimal.Normalize(s)

	if nErr != nil {
		return nil, "", false, collector.Fail(collector.ClassParse)
	}

	r, _ := decimal.Parse(n)

	return r, n, r.Sign() > 0, nil
}

// gibBound returns a tier bound stated in GB in GiB, exactly: 10240 GB is 9536.7431640625 GiB.
func gibBound(s string) (string, error) {
	r, pErr := decimal.Parse(s)

	if pErr != nil || r.Sign() < 0 {
		return "", collector.Fail(collector.ClassParse)
	}

	return decimal.Format(new(big.Rat).Quo(r, perGiB), s)
}

// hourly is an on-demand price per hour in USD.
func hourly(amount string) *model.Price {
	return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: amount}
}

// component builds a COMPONENT record of a location, marked as a Local Zone's like its instance offers.
func component(loc location, sku string, qualifier string, part model.Component, p *model.Price, attrs map[string]string) *model.CloudOffer {
	if t := locationTypes[loc.Type]; t != "" {
		attrs["location_type"] = t
	}

	return &model.CloudOffer{
		Id:        provider + ":" + loc.Code + ":" + sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    loc.Code,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: p},
		Attrs:     attrs,
		Source:    ID,
	}
}

// trimMap keeps only the rows a price map's spec reads, so the maps fit in fixtures.
func trimMap(body []byte, read func(key string) bool) ([]byte, error) {
	var m priceMap

	if err := json.Unmarshal(body, &m); err != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	for name, rows := range m.Regions {
		for k := range rows {
			if !read(k) {
				delete(rows, k)
			}
		}

		if len(rows) == 0 {
			delete(m.Regions, name)
		}
	}

	return json.Marshal(m)
}

// mapSpecFor returns the read filter of a price map request, or nil for any other request.
func mapSpecFor(req *http.Request) func(key string) bool {
	for _, s := range mapSpecs {
		if req.URL.String() == s.url {
			return s.read
		}
	}

	return nil
}
