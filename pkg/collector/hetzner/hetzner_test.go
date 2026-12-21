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

package hetzner

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/hetzner"

// TestCollectFixtures parses the recorded pages and price list in testdata/hetzner without touching the network.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	regions := map[string]bool{}
	parts := map[model.Component]int{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o
		regions[o.GetRegion()] = true

		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			parts[o.GetComponent()]++

			continue
		}

		if r := o.GetResources(); r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0 || r.GetStorageGb() <= 0 || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM {
			t.Fatalf("%s: resources %v class %v", o.GetId(), r, o.GetClass())
		}
	}

	// Today: 26 server types in 79 records, and 18 components.
	if len(byID) < minOffers || len(byID) > 300 {
		t.Fatalf("%d offers", len(byID))
	}

	// Volumes, traffic and the primary IPv4 in each location.
	if parts[model.Component_COMPONENT_STORAGE_GIB] != 6 || parts[model.Component_COMPONENT_EGRESS_GIB] != 6 || parts[model.Component_COMPONENT_IPV4] != 6 || len(parts) != 3 {
		t.Fatalf("components %v", parts)
	}

	// The DC3 Latency Atlas lists exactly these locations.
	if got := slices.Sorted(maps.Keys(regions)); !slices.Equal(got, []string{"ash", "fsn1", "hel1", "hil", "nbg1", "sin"}) {
		t.Fatalf("regions %v", got)
	}

	cases := []struct {
		id, amount, monthlyCap, category, traffic, available string
		vcpu, memory, storage                                float64
	}{
		// RAM and drive in GB as the page states them: 4 GB is 3.725290298461914 GiB. The page's 5.99 a month includes the
		// primary IPv4 (0.50); the record prices the server alone.
		{"hetzner:nbg1:cx23:on_demand", "0.0088", "5.49", "cost-optimized", "20", "false", 2, 3.725290298461914, 40},
		{"hetzner:hel1:cax11:on_demand", "0.0096", "5.99", "cost-optimized", "20", "false", 2, 3.725290298461914, 40},
		// Prices differ by location.
		{"hetzner:hel1:cpx02:on_demand", "0.008", "4.99", "regular-performance", "20", "", 1, 0.931322574615478515625, 20},
		{"hetzner:fsn1:cpx02:on_demand", "0.0096", "5.99", "regular-performance", "20", "", 1, 0.931322574615478515625, 20},
		{"hetzner:sin:cpx02:on_demand", "0.012", "7.49", "regular-performance", "0.5", "", 1, 0.931322574615478515625, 20},
		{"hetzner:ash:cpx11:on_demand", "0.028", "17.49", "regular-performance", "1", "", 2, 1.862645149230957, 40},
		{"hetzner:sin:ccx63:on_demand", "1.661", "1036.49", "general-purpose", "8", "", 48, 178.81393432617188, 960},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r, a := o.GetPrice(), o.GetResources(), o.GetAttrs()

		if p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage || a["plan_category"] != c.category || a["traffic_tb"] != c.traffic || a["available"] != c.available || a["disk_type"] != "NVMe" {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	if cpu := byID["hetzner:nbg1:cx23:on_demand"].GetAttrs()["cpu"]; cpu != "Intel/AMD" {
		t.Errorf("cpu: got %q", cpu)
	}

	components := []struct {
		id                                   string
		part                                 model.Component
		unit                                 model.PriceUnit
		amount, monthlyCap                   string
		stated, statedUnit, allowance, scope string
	}{
		// 0.0572 per GB-month is 0.0572 * 1.073741824 / 728 per GiB-hour, 0.0000843654290 rounded to 12 places. SIN has a
		// price of its own; the others take the price for all locations.
		{"hetzner:nbg1:volume:on_demand:storage_gib", model.Component_COMPONENT_STORAGE_GIB, model.PriceUnit_PRICE_UNIT_HOUR, "0.000084365429", "", "0.0572", "GB-month", "", "global"},
		{"hetzner:sin:volume:on_demand:storage_gib", model.Component_COMPONENT_STORAGE_GIB, model.PriceUnit_PRICE_UNIT_HOUR, "0.000084365429", "", "0.0572", "GB-month", "", ""},
		// 1.00 per TB is 0.001073741824 per GiB, exactly; Singapore charges 7.40.
		{"hetzner:fsn1:traffic:on_demand:egress_gib", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, "0.001073741824", "", "1.00", "TB", "at least 20 TB per server", "global"},
		{"hetzner:ash:traffic:on_demand:egress_gib", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, "0.001073741824", "", "1.00", "TB", "at least 1 TB per server", "global"},
		{"hetzner:sin:traffic:on_demand:egress_gib", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, "0.0079456894976", "", "7.40", "TB", "at least 0.5 TB per server", ""},
		// Priced per hour, used as stated, capped at 0.50 a month.
		{"hetzner:hel1:primary-ipv4:on_demand:ipv4", model.Component_COMPONENT_IPV4, model.PriceUnit_PRICE_UNIT_HOUR, "0.0008", "0.5", "", "", "", "global"},
	}

	for _, c := range components {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, a := o.GetPrice(), o.GetAttrs()

		if o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.part || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || p.GetUnit() != c.unit || p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || p.GetCurrency() != "EUR" || a["stated_price"] != c.stated || a["stated_unit"] != c.statedUnit || a["free_allowance"] != c.allowance || a[collector.AttrPriceScope] != c.scope {
			t.Errorf("%s: got %v", c.id, o)
		}

		if c.part == model.Component_COMPONENT_STORAGE_GIB && a["storage_type"] != "block" {
			t.Errorf("%s: storage_type %q", c.id, a["storage_type"])
		}
	}

	// The price list prices these types in locations their category pages do not sell them in.
	for _, id := range []string{"hetzner:fsn1:ccx13:on_demand", "hetzner:ash:cpx22:on_demand", "hetzner:fsn1:cx23:on_demand"} {
		if byID[id] != nil {
			t.Errorf("unsold location emitted: %s", id)
		}
	}
}

// TestHTTPErrorClass fails with a publishable class when a page is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
