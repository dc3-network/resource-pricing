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

package cl8

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/cl8"

// TestCollectFixtures parses the recorded page in testdata/cl8 without touching the network.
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

		if o.GetRegion() != "cy-limassol-cl8" {
			t.Fatalf("%s: region %s", o.GetId(), o.GetRegion())
		}
	}

	// Today: 12 packages in one region.
	if len(byID) < minPlans || len(byID) > 40 {
		t.Fatalf("%d offers", len(byID))
	}

	cases := []struct {
		id, amount, stated    string
		vcpu, memory, storage float64
	}{
		// 9.50 / 728 = 0.0130494505494505..., rounded half up to 12 places. 1GB is 0.9313225746154785 GiB.
		{"cl8:cy-limassol-cl8:VPS-1:on_demand", "0.013049450549", "9.50", 1, 0.9313225746154785, 20},
		{"cl8:cy-limassol-cl8:VPS-4:on_demand", "0.032967032967", "24", 2, 3.725290298461914, 80},
		{"cl8:cy-limassol-cl8:VPS-10:on_demand", "0.148351648352", "108.00", 8, 14.901161193847656, 250},
		{"cl8:cy-limassol-cl8:VPS-12:on_demand", "0.212912087912", "155", 8, 29.802322387695312, 350},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r, a := o.GetPrice(), o.GetResources(), o.GetAttrs()

		if o.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || p.GetAmount() != c.amount || p.GetMonthlyCap() != "" || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage {
			t.Errorf("%s: got %v", c.id, o)
		}

		want := map[string]string{"stated_price": c.stated, "stated_unit": "month", "tax_included": "true", collector.AttrPriceScope: collector.Global}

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
