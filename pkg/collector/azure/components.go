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

package azure

import (
	"context"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// meter is a price list meter (product and meter name) published as a component: block storage capacity, internet egress or
// a public IPv4 address. A disk's sku is its type's ARM disk sku name, egress's the public IP's routing preference (Microsoft
// network, the default, or internet) and the address's its public IP sku. Managed disks other than Premium SSD v2 and Ultra
// Disk are priced per disk of a fixed size per month, not per GiB, so they are left out, as are Elastic SAN (priced per SAN
// unit, not per volume), Basic public IPs (retired) and Global ones (cross-region load balancer frontends). floor is the
// fewest records a run may yield: today (2026-12-20) the price list yields, in the regions that sell VMs, 61 Premium SSD v2
// and 56 Ultra Disk prices, 333 egress tiers routed over Microsoft's network and 269 over the internet, and 73 addresses.
type meter struct {
	product, name, sku string
	part               model.Component
	floor              int
}

var meters = []meter{
	{"Azure Premium SSD v2", "Premium LRS Provisioned Capacity", "PremiumV2_LRS", model.Component_COMPONENT_STORAGE_GIB, 45},
	{"Ultra Disks", "Ultra LRS Provisioned Capacity", "UltraSSD_LRS", model.Component_COMPONENT_STORAGE_GIB, 40},
	{"Rtn Preference: MGN", "Standard Data Transfer Out", "routing-microsoft", model.Component_COMPONENT_EGRESS_GIB, 250},
	{"Bandwidth - Routing Preference: Internet", "Standard Data Transfer Out", "routing-internet", model.Component_COMPONENT_EGRESS_GIB, 200},
	{"IP Addresses", "Standard IPv4 Static Public IP", "standard-public-ipv4", model.Component_COMPONENT_IPV4, 55},
}

// qualifiers are the id qualifiers of the components; an egress tier appends ".from-<start>".
var qualifiers = map[model.Component]string{model.Component_COMPONENT_STORAGE_GIB: "storage_gib", model.Component_COMPONENT_EGRESS_GIB: "egress_gib", model.Component_COMPONENT_IPV4: "ipv4"}

// hourlyUnit is a unit of measure priced per hour or month, per unit of size ("1 GiB/Hour", "1 GB/Month") or per item
// ("1 Hour"); sizeUnit one priced per unit of size ("1 GB").
var (
	hourlyUnit = regexp.MustCompile(`^1 (?:([A-Za-z]+)/)?(Hour|Month)$`)
	sizeUnit   = regexp.MustCompile(`^1 ([A-Za-z]+)$`)
)

// tierKey is one region's price list of a meter.
type tierKey struct {
	region string
	m      meter
}

// componentsPage is the URL of the first page of the components' price list: the meters, consumption prices only.
func componentsPage() string {
	clauses := make([]string, 0, len(meters))

	for _, m := range meters {
		clauses = append(clauses, "(productName eq '"+m.product+"' and meterName eq '"+m.name+"')")
	}

	return endpoint + "?" + url.Values{"$filter": {"priceType eq 'Consumption' and (" + strings.Join(clauses, " or ") + ")"}}.Encode()
}

// componentRows returns every row of the components' price list.
func (c *Collector) componentRows(ctx context.Context) ([]item, error) {
	var rows []item

	if err := c.walk(ctx, componentsPage(), func(p page) error {
		rows = append(rows, p.Items...)

		return nil
	}); err != nil {
		return nil, err
	}

	return rows, nil
}

// components converts rows to component offers in the regions that sell VMs. Global rows are left out: every component has
// regional prices, and copying a global tier into regions whose own tiers differ would mix two price lists. It fails with
// format_changed when a meter yields fewer records than its floor.
func components(rows []item, regions []string, now string) ([]*model.CloudOffer, error) {
	byKey := map[tierKey]map[string]item{}

	for _, it := range rows {
		m, ok := meterOf(it)
		region := strings.ToLower(strings.TrimSpace(it.ArmRegionName))

		if !ok || it.Type != "Consumption" || !slices.Contains(regions, region) {
			continue
		}

		// Parse every row before preferred compares amounts.
		if _, pErr := decimal.Parse(it.RetailPrice.String()); pErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		from, fErr := decimal.Normalize(it.TierMinimumUnits.String())

		if fErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		key := tierKey{region: region, m: m}

		if byKey[key] == nil {
			byKey[key] = map[string]item{}
		}

		if prev, seen := byKey[key][from]; seen && !preferred(it, prev, now) {
			continue
		}

		byKey[key][from] = it
	}

	var out []*model.CloudOffer
	counts := map[meter]int{}

	for key, tiers := range byKey {
		offers := meterOffers(key, tiers)
		counts[key.m] += len(offers)
		out = append(out, offers...)
	}

	for _, m := range meters {
		if counts[m] < m.floor {
			return nil, collector.Fail(collector.ClassFormat)
		}
	}

	return out, nil
}

// meterOf returns the meter a row prices.
func meterOf(it item) (meter, bool) {
	for _, m := range meters {
		if it.ProductName == m.product && it.MeterName == m.name {
			return m, true
		}
	}

	return meter{}, false
}

// meterOffers converts one region's rows of a meter, by tier start, to offers. A storage or IPv4 meter has one row; an egress
// meter one per tier.
func meterOffers(key tierKey, tiers map[string]item) []*model.CloudOffer {
	if key.m.part == model.Component_COMPONENT_EGRESS_GIB {
		return egressOffers(key, tiers)
	}

	// A tiered storage or address price is not one price per unit: none is published.
	it, ok := tiers["0"]

	if len(tiers) != 1 || !ok {
		return nil
	}

	amount, stated := hourlyAmount(it, key.m.part == model.Component_COMPONENT_STORAGE_GIB)

	if amount == "" {
		return nil
	}

	o := componentOffer(key, it, amount, model.PriceUnit_PRICE_UNIT_HOUR, qualifiers[key.m.part])

	if stated {
		o.Attrs["stated_price"], o.Attrs["stated_unit"] = statedPrice(it), it.UnitOfMeasure
	}

	if key.m.part == model.Component_COMPONENT_STORAGE_GIB {
		o.Attrs["storage_type"] = "block"
	}

	return []*model.CloudOffer{o}
}

// hourlyAmount returns a row's price per hour, per GiB when sized, and whether it was converted from the stated price. It is ""
// for a price that is not positive or a unit of measure it cannot read.
func hourlyAmount(it item, sized bool) (string, bool) {
	m := hourlyUnit.FindStringSubmatch(it.UnitOfMeasure)

	if m == nil || (m[1] != "") != sized {
		return "", false
	}

	r, size, ok := perUnit(it, m[1])

	if !ok || r.Sign() <= 0 {
		return "", false
	}

	if m[2] == "Month" {
		return collector.MonthlyToHourly(r), true
	}

	return roundExact(r), size != collector.GiB
}

// perUnit returns a row's price per GiB when symbol names a size, else as stated, and the size unit (GiB when unsized).
func perUnit(it item, symbol string) (*big.Rat, collector.Unit, bool) {
	// Rows reaching here parsed in components.
	r, _ := decimal.Parse(it.RetailPrice.String())

	if symbol == "" {
		return r, collector.GiB, true
	}

	size, ok := collector.ParseUnit(symbol)

	if !ok {
		return nil, 0, false
	}

	return new(big.Rat).Mul(r, big.NewRat(int64(collector.GiB), int64(size))), size, true
}

// roundExact renders a price per unit that a size conversion left exact: a per-GB price of at most nine places times 2^30/10^9
// has at most 18, so rounding to 18 places changes nothing that Azure states.
func roundExact(r *big.Rat) string {
	return decimal.Round(r, 18)
}

// egressOffers converts one region's tiers of an egress meter, keyed by their start as stated (in GB), to one offer per paid
// tier, priced per GiB. A free first tier becomes the free_allowance of the paid ones; a single tier is untiered.
func egressOffers(key tierKey, tiers map[string]item) []*model.CloudOffer {
	starts := make([]string, 0, len(tiers))

	for s := range tiers {
		starts = append(starts, s)
	}

	// Starts were normalized, so they parse.
	slices.SortFunc(starts, func(a string, b string) int {
		ra, _ := decimal.Parse(a)
		rb, _ := decimal.Parse(b)

		return ra.Cmp(rb)
	})

	allowance := ""
	var out []*model.CloudOffer

	for i, s := range starts {
		it := tiers[s]
		m := sizeUnit.FindStringSubmatch(it.UnitOfMeasure)

		if m == nil {
			continue
		}

		r, size, ok := perUnit(it, m[1])

		if !ok {
			continue
		}

		if r.Sign() <= 0 {
			if i == 0 && len(starts) > 1 {
				allowance = starts[1] + " " + m[1] + " per month"
			}

			continue
		}

		qualifier := qualifiers[key.m.part]

		if len(starts) > 1 {
			qualifier += ".from-" + s + strings.ToLower(m[1])
		}

		o := componentOffer(key, it, roundExact(r), model.PriceUnit_PRICE_UNIT_GIB, qualifier)

		if size != collector.GiB {
			o.Attrs["stated_price"], o.Attrs["stated_unit"] = statedPrice(it), it.UnitOfMeasure
		}

		if len(starts) > 1 {
			o.Attrs["tier_from_gib"] = boundGiB(s, size)

			if i+1 < len(starts) {
				o.Attrs["tier_to_gib"] = boundGiB(starts[i+1], size)
			}
		}

		out = append(out, o)
	}

	if allowance == "" {
		return out
	}

	for _, o := range out {
		o.Attrs["free_allowance"] = allowance
	}

	return out
}

// boundGiB converts a tier bound of a size unit to GiB, rounded half up to 12 places as amounts per month are: 100 GB is
// 93.1322574615478515625 GiB, 93.132257461548.
func boundGiB(bound string, size collector.Unit) string {
	// Bounds were normalized, so they parse.
	r, _ := decimal.Parse(bound)

	return decimal.Round(new(big.Rat).Mul(r, big.NewRat(int64(size), int64(collector.GiB))), 12)
}

// statedPrice is a row's price as Azure states it, normalized; rows reaching here parsed.
func statedPrice(it item) string {
	s, _ := decimal.Normalize(it.RetailPrice.String())

	return s
}

// componentOffer is the offer of a meter's row in a region.
func componentOffer(key tierKey, it item, amount string, unit model.PriceUnit, qualifier string) *model.CloudOffer {
	return &model.CloudOffer{
		Id:        provider + ":" + key.region + ":" + key.m.sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    key.region,
		Sku:       key.m.sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: key.m.part,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: unit, Currency: it.CurrencyCode, Amount: amount}},
		Attrs:     map[string]string{"product": it.ProductName, "meter": it.MeterName},
		Source:    ID,
	}
}
