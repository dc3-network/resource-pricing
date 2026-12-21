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

package hqserv

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/hqserv"

// TestCollectFixtures parses the recorded pages in testdata/hqserv without touching the network.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o

		if o.GetRegion() != "cy-nicosia-hqserv" {
			t.Fatalf("%s: region %s", o.GetId(), o.GetRegion())
		}
	}

	// Today: 4 plans in one region.
	if len(byID) < minPlans || len(byID) > 20 {
		t.Fatalf("%d offers", len(byID))
	}

	cases := []struct {
		id, amount, stated, cpu, threads string
		vcpu, memory, storage            float64
	}{
		// 150 / 728 = 0.206043956043956..., rounded half up to 12 places. 32 GB is 29.802322387695312 GiB.
		{"hqserv:cy-nicosia-hqserv:Intel-Xeon-E5-2637-v3:on_demand", "0.206043956044", "150", "Intel Xeon E5-2637 v3", "", 4, 29.802322387695312, 500},
		// "28 cores" in total for the two processors; storage "1 TB".
		{"hqserv:cy-nicosia-hqserv:2x-Intel-Xeon-E5-2690-v4:on_demand", "0.28021978022", "204", "2× Intel Xeon E5-2690 v4", "", 28, 119.20928955078125, 1000},
		// The only plan that states threads; storage "2× 800 GB".
		{"hqserv:cy-nicosia-hqserv:2x-Intel-Xeon-Gold-5120:on_demand", "0.467032967033", "340", "2× Intel Xeon Gold 5120", "56", 28, 119.20928955078125, 1600},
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

		want := map[string]string{"stated_price": c.stated, "stated_unit": "month", "tax_included": "true", "cpu": c.cpu, "disk_type": "SSD", collector.AttrPriceScope: collector.Global}

		if c.threads != "" {
			want["cpu_threads"] = c.threads
		}

		if !maps.Equal(a, want) {
			t.Errorf("%s: attrs %v", c.id, a)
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
