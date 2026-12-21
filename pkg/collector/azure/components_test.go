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
	"encoding/json"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const testNow = "2026-12-20T00:00:00Z"

// meterRow is a row of meter m in region at a tier start, priced as stated in unit.
func meterRow(m meter, region string, from string, price string, unit string) item {
	return item{CurrencyCode: "USD", RetailPrice: json.Number(price), TierMinimumUnits: json.Number(from), ArmRegionName: region, ProductName: m.product, MeterName: m.name, UnitOfMeasure: unit, Type: "Consumption", IsPrimaryMeterRegion: true, EffectiveStartDate: "2026-01-01T00:00:00Z"}
}

// meterUnits are the units of measure Azure states for each component today.
var meterUnits = map[model.Component]string{model.Component_COMPONENT_STORAGE_GIB: "1 GiB/Hour", model.Component_COMPONENT_EGRESS_GIB: "1 GB", model.Component_COMPONENT_IPV4: "1 Hour"}

// floorRows returns, for each meter, rows yielding exactly its floor of records: one region each, the egress meters as one
// untiered price.
func floorRows(regions *[]string) []item {
	var rows []item
	seen := map[string]bool{}

	for _, m := range meters {
		for i := range m.floor {
			region := "region" + strconv.Itoa(i)
			rows = append(rows, meterRow(m, region, "0.0", "0.01", meterUnits[m.part]))

			if !seen[region] {
				seen[region] = true
				*regions = append(*regions, region)
			}
		}
	}

	return rows
}

func TestCollectComponentFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient("../../../testdata/azure")).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	bySku := map[string]int{}

	for _, o := range res.Offers {
		byID[o.GetId()] = o

		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			bySku[o.GetSku()]++
		}
	}

	// The recorded list holds 933 rows; components are kept in the 80 regions the recorded VM pages name.
	want := map[string]int{"PremiumV2_LRS": 61, "UltraSSD_LRS": 56, "routing-microsoft": 333, "routing-internet": 265, "standard-public-ipv4": 72}

	if !maps.Equal(bySku, want) || len(byID) != len(res.Offers) {
		t.Fatalf("components %v, %d offers, %d distinct", bySku, len(res.Offers), len(byID))
	}

	tier := func(region string, sku string, product string, from string, to string, stated string, amount string, qualifier string) *model.CloudOffer {
		attrs := map[string]string{"product": product, "meter": "Standard Data Transfer Out", "stated_price": stated, "stated_unit": "1 GB"}

		for k, v := range map[string]string{"tier_from_gib": from, "tier_to_gib": to} {
			if v != "" {
				attrs[k] = v
			}
		}

		if from != "" && product == "Rtn Preference: MGN" {
			attrs["free_allowance"] = "100 GB per month"
		}

		return &model.CloudOffer{Id: "azure:" + region + ":" + sku + ":on_demand:" + qualifier, Provider: "azure", Region: region, Sku: sku, Kind: model.OfferKind_OFFER_KIND_COMPONENT, Class: model.ResourceClass_RESOURCE_CLASS_VM, Component: model.Component_COMPONENT_EGRESS_GIB, Pricing: &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_GIB, Currency: "USD", Amount: amount}}, Attrs: attrs, Source: ID}
	}
	hourly := func(region string, sku string, part model.Component, qualifier string, amount string, attrs map[string]string) *model.CloudOffer {
		return &model.CloudOffer{Id: "azure:" + region + ":" + sku + ":on_demand:" + qualifier, Provider: "azure", Region: region, Sku: sku, Kind: model.OfferKind_OFFER_KIND_COMPONENT, Class: model.ResourceClass_RESOURCE_CLASS_VM, Component: part, Pricing: &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: amount}}, Attrs: attrs, Source: ID}
	}
	cases := []*model.CloudOffer{
		// block storage stated per GiB per hour, used as stated
		hourly("eastus", "PremiumV2_LRS", model.Component_COMPONENT_STORAGE_GIB, "storage_gib", "0.00011", map[string]string{"product": "Azure Premium SSD v2", "meter": "Premium LRS Provisioned Capacity", "storage_type": "block"}),
		hourly("eastus", "UltraSSD_LRS", model.Component_COMPONENT_STORAGE_GIB, "storage_gib", "0.000164", map[string]string{"product": "Ultra Disks", "meter": "Ultra LRS Provisioned Capacity", "storage_type": "block"}),
		// a middle tier after a free first 100 GB: 0.083 per GB, 10,335 GB to 51,295 GB
		tier("eastus", "routing-microsoft", "Rtn Preference: MGN", "9625.21880865097", "47772.19146490097", "0.083", "0.089120571392", "egress_gib.from-10335gb"),
		// the last tier has no upper bound
		tier("eastus", "routing-microsoft", "Rtn Preference: MGN", "476925.63384771347", "", "0.05", "0.0536870912", "egress_gib.from-512095gb"),
		// a paid first tier, from 0 GB
		tier("belgiumcentral", "routing-internet", "Bandwidth - Routing Preference: Internet", "0", "9313.225746154785", "0.08", "0.08589934592", "egress_gib.from-0gb"),
		// a single, untiered price
		tier("austriaeast", "routing-internet", "Bandwidth - Routing Preference: Internet", "", "", "0.08", "0.08589934592", "egress_gib"),
		hourly("eastus", "standard-public-ipv4", model.Component_COMPONENT_IPV4, "ipv4", "0.005", map[string]string{"product": "IP Addresses", "meter": "Standard IPv4 Static Public IP"}),
	}

	for _, c := range cases {
		if got := byID[c.GetId()]; !proto.Equal(got, c) {
			t.Errorf("%s:\ngot  %v\nwant %v", c.GetId(), got, c)
		}
	}

	// The free first tier is not published.
	for _, id := range []string{"azure:eastus:routing-microsoft:on_demand:egress_gib.from-0gb", "azure:eastus:routing-microsoft:on_demand:egress_gib"} {
		if byID[id] != nil {
			t.Errorf("emitted %s", id)
		}
	}
}

func TestComponentsPageFiltersEveryMeter(t *testing.T) {
	u, pErr := url.Parse(componentsPage())

	if pErr != nil {
		t.Fatal(pErr)
	}

	f := u.Query().Get("$filter")

	if !strings.HasPrefix(f, "priceType eq 'Consumption' and (") || strings.Count(f, " or ") != len(meters)-1 {
		t.Fatalf("filter: %s", f)
	}

	for _, m := range meters {
		if clause := "(productName eq '" + m.product + "' and meterName eq '" + m.name + "')"; !strings.Contains(f, clause) {
			t.Errorf("filter lacks %s: %s", clause, f)
		}
	}
}

// TestComponentsFloors fails a run in which any one meter yields fewer records than its floor.
func TestComponentsFloors(t *testing.T) {
	var regions []string
	rows := floorRows(&regions)

	if _, cErr := components(rows, regions, testNow); cErr != nil {
		t.Fatalf("at the floors: %v", cErr)
	}

	for _, m := range meters {
		var short []item
		dropped := false

		for _, it := range rows {
			if !dropped && it.ProductName == m.product && it.MeterName == m.name {
				dropped = true

				continue
			}

			short = append(short, it)
		}

		if _, cErr := components(short, regions, testNow); cErr == nil || cErr.Error() != collector.ClassFormat {
			t.Errorf("%s below its floor: %v", m.sku, cErr)
		}
	}
}

func TestComponentsRejectBadNumbers(t *testing.T) {
	var regions []string
	rows := floorRows(&regions)

	for name, edit := range map[string]func(*item){"price": func(it *item) { it.RetailPrice = "1/2" }, "tier": func(it *item) { it.TierMinimumUnits = "" }} {
		bad := append([]item(nil), rows...)
		edit(&bad[0])

		if _, cErr := components(bad, regions, testNow); cErr == nil || cErr.Error() != collector.ClassParse {
			t.Errorf("%s: %v", name, cErr)
		}
	}
}

// TestComponentsSkipRows leaves out rows outside the VM regions, global rows, other meters and price types, and keeps the
// preferred of two rows for the same tier.
func TestComponentsSkipRows(t *testing.T) {
	var regions []string
	rows := floorRows(&regions)
	ip := meters[len(meters)-1]
	other := meterRow(ip, "eastus", "0.0", "0.01", "1 Hour")
	other.MeterName = "Basic IPv4 Static Public IP"
	reservation := meterRow(ip, "region0", "0.0", "0.001", "1 Hour")
	reservation.Type = "Reservation"
	older := meterRow(ip, "region0", "0.0", "0.001", "1 Hour")
	older.EffectiveStartDate = "2025-01-01T00:00:00Z"
	rows = append(rows, meterRow(ip, "Global", "0.0", "0.01", "1 Hour"), meterRow(ip, "nowhere", "0.0", "0.01", "1 Hour"), other, reservation, older)
	regions = append(regions, "eastus")
	offers, cErr := components(rows, regions, testNow)

	if cErr != nil {
		t.Fatal(cErr)
	}

	ips := 0

	for _, o := range offers {
		if o.GetComponent() != model.Component_COMPONENT_IPV4 {
			continue
		}

		ips++

		if o.GetRegion() == "region0" && o.GetPrice().GetAmount() != "0.01" {
			t.Errorf("kept the older row: %v", o)
		}
	}

	if ips != ip.floor {
		t.Fatalf("%d addresses", ips)
	}
}

func TestHourlyAmount(t *testing.T) {
	cases := []struct {
		unit, price string
		sized       bool
		amount      string
		stated      bool
	}{
		{"1 GiB/Hour", "0.000164", true, "0.000164", false},
		// per GB: times 1.073741824
		{"1 GB/Hour", "0.0001", true, "0.0001073741824", true},
		// per GiB per month: over 728 hours, rounded to 12 places
		{"1 GiB/Month", "0.08", true, "0.00010989011", true},
		{"1 GB/Month", "0.08", true, "0.000117993607", true},
		{"1 Hour", "0.005", false, "0.005", false},
		{"1 Hour", "0.005", true, "", false},
		{"1 GiB/Hour", "0.005", false, "", false},
		{"1 PiB/Hour", "0.005", true, "", false},
		{"1/Month", "3.6", false, "", false},
		{"1 GiB/Hour", "0", true, "", false},
	}

	for _, c := range cases {
		it := item{RetailPrice: json.Number(c.price), UnitOfMeasure: c.unit}

		if amount, stated := hourlyAmount(it, c.sized); amount != c.amount || stated != c.stated {
			t.Errorf("%s %s: got %q %v", c.price, c.unit, amount, stated)
		}
	}
}

func TestEgressOffers(t *testing.T) {
	mgn := meters[2]
	key := tierKey{region: "eastus", m: mgn}
	tiers := func(unit string, pairs ...string) map[string]item {
		out := map[string]item{}

		for i := 0; i < len(pairs); i += 2 {
			out[pairs[i]] = meterRow(mgn, "eastus", pairs[i], pairs[i+1], unit)
		}

		return out
	}
	summary := func(offers []*model.CloudOffer) map[string]string {
		out := map[string]string{}

		for _, o := range offers {
			a := o.GetAttrs()
			out[o.GetId()] = o.GetPrice().GetAmount() + " " + a["tier_from_gib"] + "-" + a["tier_to_gib"] + " " + a["free_allowance"] + " " + a["stated_price"]
		}

		return out
	}
	id := "azure:eastus:routing-microsoft:on_demand:"
	cases := []struct {
		name  string
		tiers map[string]item
		want  map[string]string
	}{
		{"free first tier", tiers("1 GB", "0", "0", "100", "0.1", "1000", "0.05"), map[string]string{id + "egress_gib.from-100gb": "0.1073741824 93.132257461548-931.322574615479 100 GB per month 0.1", id + "egress_gib.from-1000gb": "0.0536870912 931.322574615479- 100 GB per month 0.05"}},
		// a free tier past the first is a bound, not an allowance
		{"free later tier", tiers("1 GB", "0", "0.1", "100", "0"), map[string]string{id + "egress_gib.from-0gb": "0.1073741824 0-93.132257461548  0.1"}},
		{"untiered", tiers("1 GB", "0", "0.08"), map[string]string{id + "egress_gib": "0.08589934592 -  0.08"}},
		{"stated per GiB", tiers("1 GiB", "0", "0.08"), map[string]string{id + "egress_gib": "0.08 -  "}},
		{"free", tiers("1 GB", "0", "0"), map[string]string{}},
		{"unknown unit", tiers("1 GB/Month", "0", "0.08"), map[string]string{}},
	}

	for _, c := range cases {
		offers := egressOffers(key, c.tiers)

		if got := summary(offers); !maps.Equal(got, c.want) {
			t.Errorf("%s: got %v", c.name, got)
		}

		for _, o := range offers {
			if o.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_GIB {
				t.Errorf("%s: unit %v", c.name, o.GetPrice().GetUnit())
			}
		}
	}
}

// TestTieredHourlyMeterIsLeftOut publishes no storage or address price that Azure tiers: it is not one price per unit.
func TestTieredHourlyMeterIsLeftOut(t *testing.T) {
	m := meters[0]
	tiers := map[string]item{"0": meterRow(m, "eastus", "0", "0.0001", "1 GiB/Hour"), "100": meterRow(m, "eastus", "100", "0.00005", "1 GiB/Hour")}

	if offers := meterOffers(tierKey{region: "eastus", m: m}, tiers); len(offers) != 0 {
		t.Fatalf("got %v", offers)
	}
}
