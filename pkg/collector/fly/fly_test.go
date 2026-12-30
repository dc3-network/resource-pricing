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
	"maps"
	"slices"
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

	// Today: 14 presets, additional RAM, a Volume, three egress destination groups and a dedicated IPv4 address in 6 regions.
	if len(byID) < 100 || len(byID) > 1000 || len(regions) < minRegions {
		t.Fatalf("%d offers in %d regions", len(byID), len(regions))
	}

	// The 11 regions the region list schedules to close are retained, not priced.
	if want := []string{"ams", "arn", "cdg", "dfw", "ewr", "gru", "jnb", "lax", "ord", "syd", "yyz"}; !slices.Equal(res.Retain, want) || slices.ContainsFunc(want, func(r string) bool { return regions[r] }) {
		t.Fatalf("retain %v", res.Retain)
	}

	components := []struct {
		id, amount string
		part       model.Component
		unit       model.PriceUnit
		attrs      map[string]string
	}{
		// $0.15 per GB-month is 0.1610612736 per GiB-month, over 728 hours, rounded once to 12 places; no region multiplier
		{"fly:nrt:volume:on_demand:storage_gib", "0.000221238013", model.Component_COMPONENT_STORAGE_GIB, model.PriceUnit_PRICE_UNIT_HOUR, map[string]string{"storage_type": "local", "stated_price": "0.15", "stated_unit": "GB-month", "price_scope": "global"}},
		// $2.00 per month over 728 hours
		{"fly:iad:dedicated-ipv4:on_demand:ipv4", "0.002747252747", model.Component_COMPONENT_IPV4, model.PriceUnit_PRICE_UNIT_HOUR, map[string]string{"stated_price": "2.00", "stated_unit": "month", "price_scope": "global"}},
		// per GB to per GiB, exactly, never per hour
		{"fly:sin:internet-north-america-europe:on_demand:egress_gib", "0.02147483648", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, map[string]string{"destination": "North America and Europe", "stated_price": "0.02", "stated_unit": "GB", "price_scope": "global"}},
		{"fly:iad:internet-asia-pacific-oceania-south-america:on_demand:egress_gib", "0.04294967296", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, map[string]string{"destination": "Asia Pacific, Oceania and South America", "stated_price": "0.04", "stated_unit": "GB", "price_scope": "global"}},
		{"fly:lhr:internet-africa-india:on_demand:egress_gib", "0.12884901888", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, map[string]string{"destination": "Africa and India", "stated_price": "0.12", "stated_unit": "GB", "price_scope": "global"}},
	}

	for _, c := range components {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || p.GetUnit() != c.unit || p.GetCurrency() != "USD" || o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.part || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || !maps.Equal(o.GetAttrs(), c.attrs) {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	cases := []struct {
		id, amount, multiplier string
		kind                   model.OfferKind
		unit                   model.PriceUnit
		vcpu, memory           float64
	}{
		// the base region prices at the page's preset price; memory is the label's MB or GB taken literally
		{"fly:iad:shared-cpu-1x-256mb:on_demand", "0.003", "1", model.OfferKind_OFFER_KIND_INSTANCE, model.PriceUnit_PRICE_UNIT_HOUR, 1, 0.2384185791015625},
		{"fly:lhr:shared-cpu-6x-1536mb:on_demand", "0.0207705", "1.135", model.OfferKind_OFFER_KIND_INSTANCE, model.PriceUnit_PRICE_UNIT_HOUR, 6, 1.3969838619232178},
		{"fly:fra:performance-1x-2048mb:on_demand", "0.0528532", "1.154", model.OfferKind_OFFER_KIND_INSTANCE, model.PriceUnit_PRICE_UNIT_HOUR, 1, 1.862645149230957},
		// additional RAM per GB-hour: the docs' rate per second times 3600, times the multiplier
		{"fly:iad:additional-ram:on_demand", "0.0083376", "1", model.OfferKind_OFFER_KIND_COMPONENT, model.PriceUnit_PRICE_UNIT_HOUR, 0, 0},
		{"fly:nrt:additional-ram:on_demand", "0.0109055808", "1.308", model.OfferKind_OFFER_KIND_COMPONENT, model.PriceUnit_PRICE_UNIT_HOUR, 0, 0},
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
