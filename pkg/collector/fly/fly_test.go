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

package fly

import (
	"context"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// TestCollectFixtures parses the recorded pricing page and region list in testdata/fly without touching the network.
func TestCollectFixtures(t *testing.T) {
	client := collector.NewReplayClient("../../../testdata/fly")
	res, cErr := New(client).Collect(context.Background())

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

		if o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE && (o.GetResources().GetVcpu() <= 0 || o.GetResources().GetMemoryGib() <= 0) {
			t.Errorf("%s: no resources", o.GetId())
		}
	}

	// Today: 14 presets and additional RAM in 17 regions.
	if len(byID) < 200 || len(byID) > 1000 || len(regions) < minRegions {
		t.Fatalf("%d offers in %d regions", len(byID), len(regions))
	}

	cases := []struct {
		id, amount, multiplier string
		kind                   model.OfferKind
		unit                   model.PriceUnit
		vcpu, memory           float64
	}{
		// the base region prices at the page's preset price; memory is the label's MB or GB taken literally
		{"fly:iad:shared-cpu-1x-256mb:on_demand", "0.003", "1", model.OfferKind_OFFER_KIND_INSTANCE, model.PriceUnit_PRICE_UNIT_HOUR, 1, 0.2384185791015625},
		{"fly:ord:shared-cpu-6x-1536mb:on_demand", "0.022875", "1.25", model.OfferKind_OFFER_KIND_INSTANCE, model.PriceUnit_PRICE_UNIT_HOUR, 6, 1.3969838619232178},
		{"fly:ams:performance-1x-2048mb:on_demand", "0.0475404", "1.038", model.OfferKind_OFFER_KIND_INSTANCE, model.PriceUnit_PRICE_UNIT_HOUR, 1, 1.862645149230957},
		// additional RAM per GB-hour: the docs' rate per second times 3600, times the multiplier
		{"fly:iad:additional-ram:on_demand", "0.0083376", "1", model.OfferKind_OFFER_KIND_COMPONENT, model.PriceUnit_PRICE_UNIT_HOUR, 0, 0},
		{"fly:gru:additional-ram:on_demand", "0.013465224", "1.615", model.OfferKind_OFFER_KIND_COMPONENT, model.PriceUnit_PRICE_UNIT_HOUR, 0, 0},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || p.GetUnit() != c.unit || p.GetCurrency() != "USD" || p.GetMonthlyCap() != "" || o.GetKind() != c.kind || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || o.GetAttrs()["region_multiplier"] != c.multiplier || o.GetResources().GetVcpu() != c.vcpu || o.GetResources().GetMemoryGib() != c.memory {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	if o := byID["fly:iad:additional-ram:on_demand"]; o.GetComponent() != model.Component_COMPONENT_MEMORY_GIB {
		t.Errorf("component: got %v", o)
	}

	if kind := byID["fly:sjc:performance-16x-32768mb:on_demand"].GetAttrs()["cpu_kind"]; kind != "performance" {
		t.Errorf("cpu_kind: got %q", kind)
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
