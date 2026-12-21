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

package bmit

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/bmit"

// TestCollectFixtures parses the recorded page in testdata/bmit without touching the network.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	regions := map[string]bool{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o
		regions[o.GetRegion()] = true
	}

	// Today: 2 servers in 3 regions.
	if len(byID) < minServers*3 || len(byID) > 30 {
		t.Fatalf("%d offers", len(byID))
	}

	if got := slices.Sorted(maps.Keys(regions)); !slices.Equal(got, []string{"mt-handaq", "mt-smartcity", "mt-zejtun"}) {
		t.Fatalf("regions %v", got)
	}

	cases := []struct {
		id, amount, stated, cpu string
		vcpu, memory, storage   float64
	}{
		// 835 / 728 = 1.146978021978021978..., rounded half up to 12 places. 32 GB is 29.802322387695312 GiB; two 240 GB SSDs.
		{"bmit:mt-handaq:Standard-Server:on_demand", "1.146978021978", "835", "Intel Xeon 6515P 2.3GHz 16-core 150W Processor", 16, 29.802322387695312, 480},
		// Two 16-core processors.
		{"bmit:mt-zejtun:Advanced-Server:on_demand", "1.353021978022", "985", "2x Intel Xeon 6515P 2.3GHz 16-core 150W Processor", 32, 119.20928955078125, 480},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r, a := o.GetPrice(), o.GetResources(), o.GetAttrs()

		if o.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || p.GetAmount() != c.amount || p.GetMonthlyCap() != "" || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage {
			t.Errorf("%s: got %v", c.id, o)
		}

		want := map[string]string{"stated_price": c.stated, "stated_unit": "month", "min_commitment_months": "12", "cpu": c.cpu, "tax_included": "unknown", collector.AttrPriceScope: collector.Global}

		if !maps.Equal(a, want) {
			t.Errorf("%s: attrs %v", c.id, a)
		}
	}
}

// TestHTTPErrorClass fails with a publishable class when the page is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
