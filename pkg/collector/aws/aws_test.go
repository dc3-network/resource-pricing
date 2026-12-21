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

package aws

import (
	"context"
	"maps"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const fixtures = "../../../testdata/aws"

func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	regions := map[string]bool{}
	components := map[model.Component]int{}

	for _, o := range res.Offers {
		byID[o.GetId()] = o
		regions[o.GetRegion()] = true
		components[o.GetComponent()]++
	}

	// Replay reads the first five locations by code: 2,363 rows, all of which become offers, and 54 component records (four
	// regions with seven volume types, four egress tiers and an IPv4 price; the Lagos Local Zone with gp2, the tiers and IPv4).
	if len(byID) != 2417 || len(res.Offers) != len(byID) {
		t.Fatalf("%d offers, %d distinct", len(res.Offers), len(byID))
	}

	if want := map[model.Component]int{model.Component_COMPONENT_UNSPECIFIED: 2363, model.Component_COMPONENT_STORAGE_GIB: 29, model.Component_COMPONENT_EGRESS_GIB: 20, model.Component_COMPONENT_IPV4: 5}; !maps.Equal(components, want) {
		t.Fatalf("components %v", components)
	}

	if want := map[string]bool{"af-south-1": true, "af-south-1-los-1": true, "ap-east-1": true, "ap-east-2": true, "ap-northeast-1": true}; !maps.Equal(regions, want) {
		t.Fatalf("regions %v", regions)
	}

	linux := func(family string) map[string]string {
		return map[string]string{"os": "linux", "tenancy": "shared", "instance_family": family}
	}
	inferentia := linux("Machine Learning ASIC Instances")
	inferentia["accelerator"], inferentia["accelerator_count"], inferentia["accelerator_memory_gib"] = "AWS Inferentia2 inference accelerator", "1", "32"
	localZone := linux("GPU instance")
	localZone["location_type"] = "local_zone"
	cases := []struct {
		id, amount string
		class      model.ResourceClass
		resources  *model.Resources
		attrs      map[string]string
	}{
		// a general-purpose type priced differently in two regions
		{"aws:ap-northeast-1:m5.large:on_demand:linux", "0.124", model.ResourceClass_RESOURCE_CLASS_VM, &model.Resources{Vcpu: 2, MemoryGib: 8}, linux("General purpose")},
		{"aws:ap-east-1:m5.large:on_demand:linux", "0.132", model.ResourceClass_RESOURCE_CLASS_VM, &model.Resources{Vcpu: 2, MemoryGib: 8}, linux("General purpose")},
		{"aws:ap-northeast-1:p5.48xlarge:on_demand:linux", "68.8", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 192, MemoryGib: 2048, StorageGb: 30720, Gpu: &model.Gpu{Model: "H100", Count: 8, VramGb: gib(80)}}, linux("GPU instance")},
		// a partition of a GPU
		{"aws:ap-northeast-1:g6f.large:on_demand:linux", "0.29296", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 2, MemoryGib: 8, StorageGb: 100, Gpu: &model.Gpu{Model: "L4", Fraction: 0.125, VramGb: gib(2.79)}}, linux("GPU instance")},
		{"aws:ap-northeast-1:m5.metal:on_demand:linux", "5.952", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, &model.Resources{Vcpu: 96, MemoryGib: 384}, linux("General purpose")},
		// a metal GPU instance is a GPU offer
		{"aws:af-south-1:g4dn.metal:on_demand:linux", "10.381", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 96, MemoryGib: 384, StorageGb: 1800, Gpu: &model.Gpu{Model: "T4", Count: 8, VramGb: gib(16)}}, linux("GPU instance")},
		// a Local Zone (Lagos) under its zone group code
		{"aws:af-south-1-los-1:g4dn.2xlarge:on_demand:linux", "1.247", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 8, MemoryGib: 32, StorageGb: 225, Gpu: &model.Gpu{Model: "T4", Count: 1, VramGb: gib(16)}}, localZone},
		// an accelerator that is not a GPU
		{"aws:ap-northeast-1:inf2.xlarge:on_demand:linux", "1.1373", model.ResourceClass_RESOURCE_CLASS_VM, &model.Resources{Vcpu: 4, MemoryGib: 16}, inferentia},
		{"aws:ap-northeast-1:t3.micro:on_demand:linux", "0.0136", model.ResourceClass_RESOURCE_CLASS_VM, &model.Resources{Vcpu: 2, MemoryGib: 1}, linux("General purpose")},
		// local instance storage, disk count times disk size ("2 x 300 NVMe SSD")
		{"aws:ap-northeast-1:m5d.4xlarge:on_demand:linux", "1.168", model.ResourceClass_RESOURCE_CLASS_VM, &model.Resources{Vcpu: 16, MemoryGib: 64, StorageGb: 600}, linux("General purpose")},
		// a GPU instance only the Batch and Deep Learning AMI guides describe
		{"aws:ap-northeast-1:p3.2xlarge:on_demand:linux", "4.194", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 8, MemoryGib: 61, Gpu: &model.Gpu{Model: "V100", Count: 1, VramGb: gib(16)}}, linux("GPU instance")},
		// GPU instances only the Batch table and AWS's product pages describe
		{"aws:ap-northeast-1:p2.xlarge:on_demand:linux", "1.542", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 4, MemoryGib: 61, Gpu: &model.Gpu{Model: "K80", Count: 1, VramGb: gib(12)}}, linux("GPU instance")},
		{"aws:ap-northeast-1:g3s.xlarge:on_demand:linux", "1.04", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 4, MemoryGib: 30.5, Gpu: &model.Gpu{Model: "M60", Count: 1, VramGb: gib(8)}}, linux("GPU instance")},
	}

	for _, c := range cases {
		o := byID[c.id]

		if c.amount == "" {
			if o != nil {
				t.Errorf("emitted: %s", c.id)
			}

			continue
		}

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || o.GetClass() != c.class || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" || !proto.Equal(o.GetResources(), c.resources) || !maps.Equal(o.GetAttrs(), c.attrs) {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	free := "100 GB per month, aggregated across all AWS services and Regions"
	parts := []struct {
		id     string
		part   model.Component
		unit   model.PriceUnit
		amount string
		attrs  map[string]string
	}{
		// 0.096 per GB-month is 0.096 × 1.073741824 / 728 per GiB-hour, rounded once to 12 places
		{"aws:ap-northeast-1:gp3:on_demand:storage_gib", model.Component_COMPONENT_STORAGE_GIB, model.PriceUnit_PRICE_UNIT_HOUR, "0.000141592328", map[string]string{"storage_type": "block", "stated_price": "0.096", "stated_unit": "GB-month"}},
		{"aws:af-south-1-los-1:gp2:on_demand:storage_gib", model.Component_COMPONENT_STORAGE_GIB, model.PriceUnit_PRICE_UNIT_HOUR, "0.000290559257", map[string]string{"storage_type": "block", "stated_price": "0.197", "stated_unit": "GB-month", "location_type": "local_zone"}},
		// a middle tier: 0.147 per GB is 0.157840048128 per GiB, from 10,240 to 51,200 GB a month
		{"aws:af-south-1:internet:on_demand:egress_gib.from-10240gb", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, "0.157840048128", map[string]string{"stated_price": "0.147", "stated_unit": "GB", "tier_from_gib": "9536.7431640625", "tier_to_gib": "47683.7158203125", "free_allowance": free}},
		// the last tier is open-ended
		{"aws:ap-northeast-1:internet:on_demand:egress_gib.from-153600gb", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, "0.090194313216", map[string]string{"stated_price": "0.084", "stated_unit": "GB", "tier_from_gib": "143051.1474609375", "free_allowance": free}},
		{"aws:af-south-1-los-1:public-ipv4:on_demand:ipv4", model.Component_COMPONENT_IPV4, model.PriceUnit_PRICE_UNIT_HOUR, "0.005", map[string]string{"location_type": "local_zone"}},
		// io2 is keyed "GB month", not "GB Mo"
		{"aws:af-south-1:io2:on_demand:storage_gib", model.Component_COMPONENT_STORAGE_GIB, model.PriceUnit_PRICE_UNIT_HOUR, "0.000242181878", map[string]string{"storage_type": "block", "stated_price": "0.1642", "stated_unit": "GB-month"}},
	}

	for _, c := range parts {
		o := byID[c.id]
		p := o.GetPrice()

		if o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.part || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || p.GetUnit() != c.unit || p.GetAmount() != c.amount || p.GetCurrency() != "USD" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || !maps.Equal(o.GetAttrs(), c.attrs) || o.GetSource() != ID || o.GetResources() != nil {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	for _, o := range res.Offers {
		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			continue
		}

		r := o.GetResources()

		if r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0 || o.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || o.GetSource() != ID || o.GetProvider() != provider {
			t.Fatalf("incomplete offer: %v", o)
		}

		if (o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU) != (r.GetGpu().GetCount() > 0 || r.GetGpu().GetFraction() > 0) {
			t.Fatalf("GPU class and GPU disagree: %v", o)
		}
	}
}

func TestHTTPErrorClass(t *testing.T) {
	_, cErr := New(collector.NewReplayClient(t.TempDir())).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
