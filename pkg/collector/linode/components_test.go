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
	"maps"
	"strconv"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// TestComponentFixtures checks the add-on records of the recorded API responses: one record of each add-on per region (33
// regions sell Linodes and Block Storage today), with region_prices overrides.
func TestComponentFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient("../../../testdata/linode")).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID, counts := map[string]*model.CloudOffer{}, map[model.Component]int{}

	for _, o := range res.Offers {
		byID[o.GetId()] = o

		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			counts[o.GetComponent()]++
		}
	}

	for _, part := range []model.Component{model.Component_COMPONENT_STORAGE_GIB, model.Component_COMPONENT_EGRESS_GIB, model.Component_COMPONENT_IPV4} {
		if counts[part] < minRegions || counts[part] > 60 {
			t.Errorf("%v: %d records", part, counts[part])
		}
	}

	hour, gib := model.PriceUnit_PRICE_UNIT_HOUR, model.PriceUnit_PRICE_UNIT_GIB
	allowance := map[string]string{attrAllowance: freeAllowance}
	cases := []struct {
		id, amount, monthlyCap string
		unit                   model.PriceUnit
		part                   model.Component
		attrs                  map[string]string
	}{
		// Block Storage per GiB-hour as stated, the monthly price per GiB its cap.
		{"linode:us-east:volume:on_demand:storage_gib", "0.00015", "0.1", hour, model.Component_COMPONENT_STORAGE_GIB, map[string]string{"storage_type": "block"}},
		{"linode:br-gru:volume:on_demand:storage_gib", "0.00021", "0.14", hour, model.Component_COMPONENT_STORAGE_GIB, map[string]string{"storage_type": "block"}},
		// Network transfer per GiB, one tier above the pooled allowance; Jakarta overrides it.
		{"linode:us-east:network_transfer:on_demand:egress_gib", "0.005", "", gib, model.Component_COMPONENT_EGRESS_GIB, allowance},
		{"linode:id-cgk:network_transfer:on_demand:egress_gib", "0.015", "", gib, model.Component_COMPONENT_EGRESS_GIB, allowance},
		// A reserved IPv4 address per hour, with no monthly price.
		{"linode:us-east:reserved-ipv4:on_demand:ipv4", "0.0068", "", hour, model.Component_COMPONENT_IPV4, map[string]string{}},
	}

	for _, c := range cases {
		o := byID[c.id]
		p := o.GetPrice()

		if o == nil || p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || p.GetUnit() != c.unit || p.GetCurrency() != "USD" || o.GetComponent() != c.part || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || !maps.Equal(o.GetAttrs(), c.attrs) {
			t.Errorf("%s: got %v", c.id, o)
		}
	}
}

// fakeAddOns returns n core regions selling Linodes and Block Storage and the price lists as the API lists them.
func fakeAddOns(n int) *addOns {
	in := &addOns{
		volumes:  []addOn{{ID: volumeType, Price: price{Hourly: num("0.00015"), Monthly: num("0.1")}}},
		transfer: []addOn{{ID: "network_transfer", Price: price{Hourly: num("0.005")}, RegionPrices: []regionPrice{{ID: "r1", price: price{Hourly: num("0.015")}}}}, {ID: "distributed_network_transfer", Price: price{Hourly: num("0.01")}}},
		reserved: []addOn{{ID: reservedIPv4, Price: price{Hourly: num("0.0068")}}},
	}

	for i := range n {
		in.regions = append(in.regions, linodeRegion{ID: "r" + strconv.Itoa(i), Capabilities: []string{capLinodes, capBlock}, SiteType: "core"})
	}

	return in
}

func TestComponentsSites(t *testing.T) {
	in := fakeAddOns(minRegions)
	in.regions = append(in.regions, linodeRegion{ID: "edge-1", Capabilities: []string{capLinodes}, SiteType: "distributed"}, linodeRegion{ID: "odd-1", Capabilities: []string{capLinodes}, SiteType: "satellite"})
	out, cErr := components(in)

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}

	for _, o := range out {
		byID[o.GetId()] = o
	}

	// Block Storage where the region sells it; a reserved IPv4 wherever Linodes are sold; egress by site type, with no
	// allowance in a distributed region and no record in a region of an unknown site type.
	if len(out) != 3*minRegions+3 || byID["linode:r1:network_transfer:on_demand:egress_gib"].GetPrice().GetAmount() != "0.015" {
		t.Fatalf("got %d records", len(out))
	}

	edge := byID["linode:edge-1:distributed_network_transfer:on_demand:egress_gib"]

	if edge.GetPrice().GetAmount() != "0.01" || len(edge.GetAttrs()) != 0 || byID["linode:edge-1:volume:on_demand:storage_gib"] != nil || byID["linode:odd-1:reserved-ipv4:on_demand:ipv4"] == nil {
		t.Fatalf("distributed: %v", edge)
	}

	for id := range byID {
		if byID[id].GetRegion() == "odd-1" && byID[id].GetComponent() == model.Component_COMPONENT_EGRESS_GIB {
			t.Errorf("egress for an unknown site type: %s", id)
		}
	}
}

// TestComponentsFormatChecks fails with format_changed when a price list lacks an add-on or too few regions sell them, and
// with parse_error on an amount that is not a decimal. Each case breaks one check only.
func TestComponentsFormatChecks(t *testing.T) {
	if _, bErr := components(fakeAddOns(minRegions)); bErr != nil {
		t.Fatalf("baseline: %v", bErr)
	}

	cases := map[string]func(in *addOns){
		"no volume":            func(in *addOns) { in.volumes[0].ID = "volume-v2" },
		"no reserved IPv4":     func(in *addOns) { in.reserved = nil },
		"no transfer price":    func(in *addOns) { in.transfer = in.transfer[1:] },
		"too few Linode sites": func(in *addOns) { in.regions[0].Capabilities = []string{capBlock} },
		"too few block sites":  func(in *addOns) { in.regions[0].Capabilities = []string{capLinodes} },
	}

	for name, breakIt := range cases {
		in := fakeAddOns(minRegions)
		breakIt(in)

		if _, err := components(in); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	bad := fakeAddOns(minRegions)
	bad.transfer[0].Price.Hourly = num("0,005")

	if _, err := components(bad); err == nil || err.Error() != collector.ClassParse {
		t.Errorf("bad amount: %v", err)
	}
}
