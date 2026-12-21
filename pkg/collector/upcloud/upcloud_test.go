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

package upcloud

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/upcloud"

// TestCollectFixtures parses the recorded calculator page and GPU documentation in testdata/upcloud without touching the
// network.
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
		r := o.GetResources()

		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			parts[o.GetComponent()]++

			continue
		}

		if r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0 || o.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || strings.Contains(o.GetSku(), "SPOT") {
			t.Fatalf("%s: %v", o.GetId(), o)
		}

		if o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU && (r.GetGpu().GetCount() <= 0 || r.GetGpu().GetVramGb() <= 0) {
			t.Fatalf("%s: gpu %v", o.GetId(), r.GetGpu())
		}
	}

	// Today: 152 on-demand plans in 16 zones, less the 16 Developer and Starter plans se-pit1 does not offer, and in each zone
	// 3 storage tiers and an IPv4 address.
	if len(byID) < minOffers || len(byID) > 5000 || len(regions) < minZones {
		t.Fatalf("%d offers in %d regions", len(byID), len(regions))
	}

	if parts[model.Component_COMPONENT_STORAGE_GIB] != 3*len(regions) || parts[model.Component_COMPONENT_IPV4] != len(regions) || len(parts) != 2 {
		t.Fatalf("components: %v", parts)
	}

	cases := []struct {
		id, amount, monthlyCap string
		class                  model.ResourceClass
		vcpu, memory           float64
		gpu                    string
		gpus                   int32
		vram                   float64
		category, storage      string
	}{
		// 0.4464 cents an hour, 3 EUR over 672 hours
		{"upcloud:de-fra1:DEV-1xCPU-1GB-10GB:on_demand", "0.004464", "3", model.ResourceClass_RESOURCE_CLASS_VM, 1, 1, "", 0, 0, "developer", "10"},
		// Helsinki prices differ from Frankfurt's: 1.2053 cents, 8.0996 over 672 hours, 8.10 a month
		{"upcloud:fi-hel1:1xCPU-1GB:on_demand", "0.012053", "8.1", model.ResourceClass_RESOURCE_CLASS_VM, 1, 1, "", 0, 0, "general", "25"},
		{"upcloud:de-fra1:1xCPU-1GB:on_demand", "0.012351", "8.3", model.ResourceClass_RESOURCE_CLASS_VM, 1, 1, "", 0, 0, "general", "25"},
		// Cloud Native plans bundle no storage
		{"upcloud:uk-lon1:CLOUDNATIVE-1xCPU-4GB:on_demand", "0.017857", "12", model.ResourceClass_RESOURCE_CLASS_VM, 1, 4, "", 0, 0, "cloudNative", ""},
		{"upcloud:se-pit1:PREMIUM-80xCPU-512GB:on_demand", "3.797619", "2552", model.ResourceClass_RESOURCE_CLASS_VM, 80, 512, "", 0, 0, "general", "500"},
		{"upcloud:us-nyc1:HIMEM-24xCPU-512GB:on_demand", "3.748511", "2519", model.ResourceClass_RESOURCE_CLASS_VM, 24, 512, "", 0, 0, "highMemory", "700"},
		// GPU plans have no cap; VRAM is the docs' GB
		{"upcloud:de-fra1:GPU-8xCPU-64GB-1xL4:on_demand", "0.580357", "", model.ResourceClass_RESOURCE_CLASS_GPU, 8, 64, "L4", 1, 24, "gpu", ""},
		{"upcloud:fi-hel2:GPU-224xCPU-1920GB-8xB300:on_demand", "55.6", "", model.ResourceClass_RESOURCE_CLASS_GPU, 224, 1920, "B300", 8, 288, "gpu", ""},
		{"upcloud:nl-ams1:GPU-16xCPU-80GB-1xRTXPRO6000:on_demand", "1.650297", "", model.ResourceClass_RESOURCE_CLASS_GPU, 16, 80, "RTX PRO 6000", 1, 96, "gpu", ""},
		{"upcloud:sg-sin1:GPU-96xCPU-1920GB-8xH100:on_demand", "17.36", "", model.ResourceClass_RESOURCE_CLASS_GPU, 96, 1920, "H100", 8, 80, "gpu", ""},
		{"upcloud:es-mad1:GPU-96xCPU-960GB-4xB200:on_demand", "21.04", "", model.ResourceClass_RESOURCE_CLASS_GPU, 96, 960, "B200", 4, 180, "gpu", ""},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r, g := o.GetPrice(), o.GetResources(), o.GetResources().GetGpu()

		if p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || o.GetClass() != c.class || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != 0 || g.GetModel() != c.gpu || g.GetCount() != c.gpus || g.GetVramGb() != c.vram || o.GetAttrs()["plan_category"] != c.category || o.GetAttrs()["plan_storage_gib"] != c.storage {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	// se-pit1 offers no Developer or Starter plans.
	if byID["upcloud:se-pit1:DEV-1xCPU-1GB-10GB:on_demand"] != nil || byID["upcloud:se-pit1:STARTER-1xCPU-1GB:on_demand"] != nil {
		t.Error("se-pit1 has Developer or Starter plans")
	}

	if tier := byID["upcloud:de-fra1:DEV-1xCPU-1GB-10GB:on_demand"].GetAttrs()["storage_tier"]; tier != "standard" {
		t.Errorf("storage_tier: got %q", tier)
	}
}

// TestCollectComponents publishes the recorded Block Storage tiers and IPv4 address price as the price list states them, in
// EUR per GiB, or per address, per hour.
func TestCollectComponents(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}

	for _, o := range res.Offers {
		byID[o.GetId()] = o

		if o.GetComponent() == model.Component_COMPONENT_EGRESS_GIB {
			t.Errorf("egress: %s", o.GetId())
		}
	}

	storage, ipv4 := model.Component_COMPONENT_STORAGE_GIB, model.Component_COMPONENT_IPV4
	cases := []struct {
		id, amount  string
		component   model.Component
		storageType string
	}{
		// 0.031 cents per GiB per hour
		{"upcloud:de-fra1:maxiops:on_demand:storage_gib", "0.00031", storage, "block"},
		{"upcloud:se-pit1:standard:on_demand:storage_gib", "0.000159", storage, "block"},
		// Archive, which the API calls hdd
		{"upcloud:us-nyc1:hdd:on_demand:storage_gib", "0.000139", storage, "block"},
		// 0.4812 cents per address per hour
		{"upcloud:sg-sin1:ipv4_address:on_demand:ipv4", "0.004812", ipv4, ""},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || p.GetMonthlyCap() != "" || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.component || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || o.GetResources() != nil || o.GetAttrs()["storage_type"] != c.storageType {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	// Backups and templates are not block storage.
	for _, id := range []string{"upcloud:de-fra1:backup:on_demand:storage_gib", "upcloud:de-fra1:template:on_demand:storage_gib"} {
		if byID[id] != nil {
			t.Errorf("emitted %s", id)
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
