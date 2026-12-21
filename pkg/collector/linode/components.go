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

package linode

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// The add-on products are priced by unauthenticated price lists shaped like the types listing (id, price, region_prices):
// GET /volumes/types (Block Storage), /network-transfer/prices (outbound transfer beyond the pooled allowance) and
// /networking/reserved/ips/types (Reserved IPs), each listing one entry per product today. GET /regions lists the regions
// with their capabilities and site_type. Akamai bills Block Storage and compute network transfer in binary units: "Certain
// compute services (Object Storage, Block Storage, and compute network transfer) use the base-2 (binary) conversion, where
// 1 GB is 2^30 bytes" (https://techdocs.akamai.com/cloud-computing/docs/understanding-how-billing-works), so their prices per
// GB are prices per GiB, published as stated.
const (
	volumesPath   = "/volumes/types"
	transferPath  = "/network-transfer/prices"
	reservedPath  = "/networking/reserved/ips/types"
	regionsPath   = "/regions"
	volumeType    = "volume"
	reservedIPv4  = "reserved-ipv4"
	capLinodes    = "Linodes"
	capBlock      = "Block Storage"
	attrAllowance = "free_allowance"
	// freeAllowance quotes the transfer Akamai includes with Linodes in core regions
	// (https://techdocs.akamai.com/cloud-computing/docs/network-transfer-usage-and-costs); the types API states each plan's
	// allowance as transfer. Distributed regions have none: "Network transfer isn't pooled in distributed compute regions".
	freeAllowance = "Older plans include transfer that scales based on plan family and size, from 0-20 TB per month"
)

// transferPrices is the network transfer price of each site_type. A region of another site type has no egress record.
var transferPrices = map[string]string{"core": "network_transfer", "distributed": "distributed_network_transfer"}

// addOn is an entry of an add-on price list. The network transfer list states its rate per GB in the field the schema calls
// hourly: transfer is billed by the GB used beyond the pool, never per hour (the docs' "Cost (in US dollars) per hour" is
// the schema every price list shares).
type addOn struct {
	ID           string        `json:"id"`
	Price        price         `json:"price"`
	RegionPrices []regionPrice `json:"region_prices"`
}

type linodeRegion struct {
	ID           string   `json:"id"`
	Capabilities []string `json:"capabilities"`
	SiteType     string   `json:"site_type"`
}

// addOns are the add-on price lists and the regions they are sold in.
type addOns struct {
	regions  []linodeRegion
	volumes  []addOn
	transfer []addOn
	reserved []addOn
}

// fetchAddOns fetches the regions and the add-on price lists.
func fetchAddOns(ctx context.Context, client *collector.HTTPClient) (*addOns, error) {
	regions, rErr := fetchAll[linodeRegion](ctx, client, regionsPath)

	if rErr != nil {
		return nil, rErr
	}

	volumes, vErr := fetchAll[addOn](ctx, client, volumesPath)

	if vErr != nil {
		return nil, vErr
	}

	transfer, tErr := fetchAll[addOn](ctx, client, transferPath)

	if tErr != nil {
		return nil, tErr
	}

	reserved, sErr := fetchAll[addOn](ctx, client, reservedPath)

	if sErr != nil {
		return nil, sErr
	}

	return &addOns{regions: regions, volumes: volumes, transfer: transfer, reserved: reserved}, nil
}

// components returns the COMPONENT records of the add-ons: per GiB-hour of a Block Storage volume in each region with Block
// Storage, per GiB of network transfer and per hour of a reserved IPv4 address in each region with Linodes. It fails with
// format_changed when a price list lacks the volume, a transfer price a region's site type needs or the reserved IPv4
// entry, or when fewer than minRegions regions sell Linodes or Block Storage (today 33 regions sell both), and with
// parse_error on an amount that is not a decimal. An add-on without a positive price in a region has no record there.
func components(in *addOns) ([]*model.CloudOffer, error) {
	volume, vOK := find(in.volumes, volumeType)
	reserved, rOK := find(in.reserved, reservedIPv4)

	if !vOK || !rOK {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var out []*model.CloudOffer

	linodes, blocks := 0, 0

	for _, r := range in.regions {
		if slices.Contains(r.Capabilities, capBlock) {
			blocks++
			o, oErr := hourly(r.ID, volume, model.Component_COMPONENT_STORAGE_GIB, "storage_gib", map[string]string{"storage_type": "block"})

			if oErr != nil {
				return nil, oErr
			}

			out = appendOffer(out, o)
		}

		if !slices.Contains(r.Capabilities, capLinodes) {
			continue
		}

		linodes++
		o, oErr := hourly(r.ID, reserved, model.Component_COMPONENT_IPV4, "ipv4", map[string]string{})

		if oErr != nil {
			return nil, oErr
		}

		out = appendOffer(out, o)
		e, eErr := egress(r, in.transfer)

		if eErr != nil {
			return nil, eErr
		}

		out = appendOffer(out, e)
	}

	if linodes < minRegions || blocks < minRegions {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// hourly returns the record of an add-on priced per hour in region, its monthly price a monthly_cap when it caps the bill
// (see collector.OnDemandPrice), or nil when it has no positive hourly price there.
func hourly(regionID string, a addOn, part model.Component, qualifier string, attrs map[string]string) (*model.CloudOffer, error) {
	pr, pErr := toPrice(regional(a.Price, a.RegionPrices, regionID))

	if pErr != nil || pr == nil {
		return nil, pErr
	}

	return component(regionID, a.ID, part, qualifier, pr, attrs), nil
}

// egress returns the network transfer record of a region: the price of its site type's transfer entry per GiB, with the
// allowance core regions include. It fails with format_changed when the list lacks that entry, and returns nil for a region
// of an unknown site type or without a positive price.
func egress(r linodeRegion, transfer []addOn) (*model.CloudOffer, error) {
	id, known := transferPrices[r.SiteType]

	if !known {
		return nil, nil
	}

	a, ok := find(transfer, id)

	if !ok {
		return nil, collector.Fail(collector.ClassFormat)
	}

	amount, aErr := positive(regional(a.Price, a.RegionPrices, r.ID).Hourly)

	if aErr != nil || amount == "" {
		return nil, aErr
	}

	attrs := map[string]string{}

	if r.SiteType == "core" {
		attrs[attrAllowance] = freeAllowance
	}

	pr := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_GIB, Currency: currency, Amount: amount}

	return component(r.ID, a.ID, model.Component_COMPONENT_EGRESS_GIB, "egress_gib", pr, attrs), nil
}

// component builds a COMPONENT record. Add-ons serve Linodes, so they are classed RESOURCE_CLASS_VM.
func component(regionID string, sku string, part model.Component, qualifier string, pr *model.Price, attrs map[string]string) *model.CloudOffer {
	return &model.CloudOffer{
		Id:        provider + ":" + regionID + ":" + sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    regionID,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     attrs,
		Source:    ID,
	}
}

// find returns the entry of list with id.
func find(list []addOn, id string) (addOn, bool) {
	i := slices.IndexFunc(list, func(a addOn) bool { return a.ID == id })

	if i < 0 {
		return addOn{}, false
	}

	return list[i], true
}

// appendOffer appends o unless it is nil.
func appendOffer(out []*model.CloudOffer, o *model.CloudOffer) []*model.CloudOffer {
	if o == nil {
		return out
	}

	return append(out, o)
}

// positive returns the normalized literal of a positive amount, "" for a missing, zero or negative one, failing with
// parse_error when it is not a decimal.
func positive(n *json.Number) (string, error) {
	s := text(n)

	if s == "" {
		return "", nil
	}

	v, nErr := decimal.Normalize(s)

	if nErr != nil {
		return "", collector.Fail(collector.ClassParse)
	}

	if !decimal.Positive(v) {
		return "", nil
	}

	return v, nil
}
