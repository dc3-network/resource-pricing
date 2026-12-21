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

package netshop

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/netshop"

// TestCollectFixtures parses the recorded pages in testdata/netshop without touching the network.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	regionCounts := map[string]int{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o
		regionCounts[o.GetRegion()]++

		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			continue
		}

		if r := o.GetResources(); r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0 || o.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE {
			t.Fatalf("%s: resources %v kind %v", o.GetId(), r, o.GetKind())
		}
	}

	// Today: 11 VPS plans in each of 5 data centres, 22 AMD EPYC dedicated servers in LCA1 and an IPv4 address in each.
	if len(byID) < minOffers || len(byID) > 300 {
		t.Fatalf("%d offers", len(byID))
	}

	// The DC3 Latency Atlas lists exactly these NetShop regions.
	if got := slices.Sorted(maps.Keys(regionCounts)); !slices.Equal(got, []string{"cy-larnaca-lca1-netshop", "cy-nicosia-nic1", "cy-paphos-paf1", "cy-strovolos-nic2", "cy-strovolos-nic3"}) {
		t.Fatalf("regions %v", got)
	}

	cases := []struct {
		id, amount, stated, scope, diskType, cpu, cores string
		class                                           model.ResourceClass
		vcpu, memory, storage                           float64
	}{
		// 8 a month over 728 hours; 0.512 GB of RAM (the page's "512 MB") is 0.476837158203125 GiB.
		{"netshop:cy-paphos-paf1:CY-SPLASH-VPS:on_demand", "0.010989010989", "8", "global", "SSD", "", "", model.ResourceClass_RESOURCE_CLASS_VM, 1, 0.476837158203125, 20},
		{"netshop:cy-larnaca-lca1-netshop:CY-OCTA+-PRO-VPS:on_demand", "0.174450549451", "127", "global", "NVMe", "", "", model.ResourceClass_RESOURCE_CLASS_VM, 8, 14.901161193847656, 300},
		{"netshop:cy-strovolos-nic3:CY-TITAN-PRO-VPS:on_demand", "0.320054945055", "233", "global", "NVMe", "", "", model.ResourceClass_RESOURCE_CLASS_VM, 16, 29.802322387695312, 1000},
		// An EPYC with 8 cores has 16 threads; the plan states LCA1 and no disk size.
		{"netshop:cy-larnaca-lca1-netshop:SA-7261-H:on_demand", "0.593063186813", "431.75", "", "Hybrid", "AMD EPYC 7261", "8", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 16, 59.604644775390625, 0},
		{"netshop:cy-larnaca-lca1-netshop:SA-9575F-N:on_demand", "2.59739010989", "1890.9", "", "NVMe", "AMD EPYC 9575F", "64", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 128, 59.604644775390625, 0},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r, a := o.GetPrice(), o.GetResources(), o.GetAttrs()

		if p.GetAmount() != c.amount || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || p.GetMonthlyCap() != "" || o.GetClass() != c.class || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage || a["stated_price"] != c.stated || a["stated_unit"] != "month" || a[collector.AttrPriceScope] != c.scope || a["disk_type"] != c.diskType || a["cpu_model"] != c.cpu || a["cpu_cores"] != c.cores || a["tax_included"] != "" {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	// 5 per month over 728 hours, in each data centre.
	for r := range regionCounts {
		o := byID["netshop:"+r+":additional-ipv4:on_demand:ipv4"]

		if p, a := o.GetPrice(), o.GetAttrs(); o.GetComponent() != model.Component_COMPONENT_IPV4 || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || p.GetAmount() != "0.006868131868" || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || a["stated_price"] != "5" || a["stated_unit"] != "month" || a[collector.AttrPriceScope] != collector.Global {
			t.Errorf("%s: ipv4 %v", r, o)
		}
	}

	// EPYC plans state LCA1 only; Intel plans, whose threads the page does not state, are left out.
	for _, id := range []string{"netshop:cy-nicosia-nic1:SA-7261-H:on_demand", "netshop:cy-larnaca-lca1-netshop:SX-2637v4-S1:on_demand", "netshop:cy-larnaca-lca1-netshop:DX-2650v4:on_demand"} {
		if byID[id] != nil {
			t.Errorf("unexpected %s", id)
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
