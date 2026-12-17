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

package digitalocean

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const fixtures = "../../../testdata/digitalocean"

// recordedRegions are the regions of the recorded availability page.
var recordedRegions = []string{"ams3", "atl1", "blr1", "fra1", "lon1", "mem1", "mkc1", "nyc1", "nyc2", "nyc3", "ric1", "sfo2", "sfo3", "sgp1", "syd1", "tor1"}

// want builds an expected record. attrs are added to the attributes every record has. A record with a catalog_sku comes
// from the catalog, a CPU size priced per second; any other record, from a pricing page or a GPU size, is priced per hour.
func want(region string, sku string, class model.ResourceClass, amount string, monthlyCap string, resources *model.Resources, attrs map[string]string) *model.CloudOffer {
	a := map[string]string{collector.AttrPriceScope: collector.Global, attrPriceSource: fromPage}
	unit := model.PriceUnit_PRICE_UNIT_HOUR

	if attrs["catalog_sku"] != "" {
		a[attrPriceSource] = fromCatalog
	}

	if attrs["catalog_sku"] != "" && class == model.ResourceClass_RESOURCE_CLASS_VM {
		unit = model.PriceUnit_PRICE_UNIT_SECOND
	}

	maps.Copy(a, attrs)

	return &model.CloudOffer{
		Id:        "digitalocean:" + region + ":" + sku + ":on_demand",
		Provider:  "digitalocean",
		Region:    region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     class,
		Resources: resources,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: unit, Currency: "USD", Amount: amount, MonthlyCap: monthlyCap}},
		Attrs:     a,
		Source:    ID,
	}
}

// TestCollectFixtures parses the recorded catalog, pricing and availability pages in testdata/digitalocean without
// touching the network.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	inRegion := map[string]bool{}
	origins := map[string]map[string]bool{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o
		inRegion[o.GetRegion()] = true
		r := o.GetResources()

		if r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0 || r.GetStorageGib() <= 0 || (o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU) != (r.GetGpu().GetCount() > 0) {
			t.Fatalf("offer without resources: %v", o)
		}

		// Catalog CPU sizes are priced per second with their 672-hour cap; every other record per hour. GPU and v5 sizes,
		// billed every hour, have no cap.
		gpu, fromCatalogSKU := o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU, o.GetAttrs()["catalog_sku"] != ""
		bySecond := o.GetPrice().GetUnit() == model.PriceUnit_PRICE_UNIT_SECOND

		if (o.GetAttrs()[attrPriceSource] == fromCatalog) != fromCatalogSKU || bySecond != (fromCatalogSKU && !gpu) || (bySecond && o.GetPrice().GetMonthlyCap() == "") || ((gpu || o.GetAttrs()["plan_category"] == v5) && o.GetPrice().GetMonthlyCap() != "") {
			t.Fatalf("price: %v", o)
		}

		// cpu_type is shared or dedicated on every CPU size, absent on GPU sizes.
		if cpuType := o.GetAttrs()["cpu_type"]; gpu != (cpuType == "") || (cpuType != "" && cpuType != shared && cpuType != dedicated) {
			t.Fatalf("cpu_type: %v", o)
		}

		if origins[o.GetSku()] == nil {
			origins[o.GetSku()] = map[string]bool{}
		}

		origins[o.GetSku()][o.GetAttrs()[attrPriceSource]] = true
	}

	// A size comes from one source: the catalog's 138 droplet and 11 GPU sizes (1,850 records), then the pages' 129 v5 and 25
	// other sizes the catalog lacks (1,146 records), each in the regions its plan type and CPU option are offered in.
	if len(res.Offers) != 2996 {
		t.Fatalf("%d offers", len(res.Offers))
	}

	if got := slices.Sorted(maps.Keys(inRegion)); !slices.Equal(got, recordedRegions) {
		t.Fatalf("regions %v", got)
	}

	bySource := map[string]int{}

	for slug, from := range origins {
		if len(from) != 1 {
			t.Errorf("%s from %v", slug, from)
		}

		for source := range from {
			bySource[source]++
		}
	}

	if bySource[fromCatalog] != 149 || bySource[fromPage] != 154 {
		t.Errorf("sizes by source %v", bySource)
	}

	vm, accel := model.ResourceClass_RESOURCE_CLASS_VM, model.ResourceClass_RESOURCE_CLASS_GPU
	cases := []*model.CloudOffer{
		// the list rate unrounded, and the 672-hour cap: 6 / 672 / 3600
		want("nyc1", "s-1vcpu-1gb", vm, "0.0000024801587302", "6", &model.Resources{Vcpu: 1, MemoryGib: 1, StorageGib: 25}, map[string]string{"plan_category": "basic", "cpu_option": "regular", "cpu_type": "shared", "transfer_gib": "1000", "catalog_sku": "1-DR-DROPL-00105"}),
		// premium CPUs; ATL1 offers only those
		want("atl1", "s-1vcpu-1gb-amd", vm, "0.0000028935185185", "7", &model.Resources{Vcpu: 1, MemoryGib: 1, StorageGib: 25}, map[string]string{"plan_category": "basic", "cpu_option": "premiumAMD", "cpu_type": "shared", "transfer_gib": "1000", "catalog_sku": "1-DR-DROPL-00191"}),
		// sold through the API only, as the droplets page says
		want("nyc1", "s-1vcpu-1gb-intel", vm, "0.0000028935185185", "7", &model.Resources{Vcpu: 1, MemoryGib: 1, StorageGib: 25}, map[string]string{"plan_category": "basic", "cpu_option": "premiumIntel", "cpu_type": "shared", "api_only": "true", "transfer_gib": "1000", "catalog_sku": "1-DR-DROPL-00185"}),
		// dedicated CPUs; RIC1 offers only premium Intel
		want("ric1", "c-4-intel", vm, "0.0000450562169312", "109", &model.Resources{Vcpu: 4, MemoryGib: 8, StorageGib: 50}, map[string]string{"plan_category": "cpuOptimized", "cpu_option": "premiumIntel", "cpu_type": "dedicated", "transfer_gib": "5000", "catalog_sku": "1-DR-DROPL-00214"}),
		want("lon1", "m-2vcpu-16gb", vm, "0.0000347222222222", "84", &model.Resources{Vcpu: 2, MemoryGib: 16, StorageGib: 50}, map[string]string{"plan_category": "memoryOptimized", "cpu_option": "regular", "cpu_type": "dedicated", "transfer_gib": "4000", "catalog_sku": "1-DR-DROPL-00138"}),
		// GPU sizes: per hour, monthly_cap / 744 (the catalog's rate per second is rounded), with no cap, and GPU memory per GPU
		want("nyc2", "gpu-h100x1-80gb", accel, "4.41", "", &model.Resources{Vcpu: 20, MemoryGib: 240, StorageGib: 720, Gpu: &model.Gpu{Model: "H100", Count: 1, VramGib: 80}}, map[string]string{"plan_category": "gpu", "transfer_gib": "15000", "catalog_sku": "1-DR-DROPL-00288"}),
		want("nyc2", "gpu-h100x8-640gb", accel, "35.28", "", &model.Resources{Vcpu: 160, MemoryGib: 1920, StorageGib: 2046, Gpu: &model.Gpu{Model: "H100", Count: 8, VramGib: 80}}, map[string]string{"plan_category": "gpu", "transfer_gib": "60000", "catalog_sku": "1-DR-DROPL-00289"}),
		want("nyc2", "gpu-h200x8-1128gb", accel, "35.76", "", &model.Resources{Vcpu: 192, MemoryGib: 1920, StorageGib: 2046, Gpu: &model.Gpu{Model: "H200", Count: 8, VramGib: 141}}, map[string]string{"plan_category": "gpu", "transfer_gib": "60000", "catalog_sku": "1-DR-DROPL-00338"}),
		want("tor1", "gpu-4000adax1-20gb", accel, "0.76", "", &model.Resources{Vcpu: 8, MemoryGib: 32, StorageGib: 500, Gpu: &model.Gpu{Model: "RTX 4000 Ada", Count: 1, VramGib: 20}}, map[string]string{"plan_category": "gpu", "transfer_gib": "10000", "catalog_sku": "1-DR-DROPL-00308"}),
		// from the pricing pages, sizes the catalog lacks: v5 configurations (MEM1 offers only v5), general purpose (g5-) and
		// shared (s5-), and premium Intel memory-optimized
		want("mem1", "g5-2vcpu-4gb-30gb", vm, "0.07628", "", &model.Resources{Vcpu: 2, MemoryGib: 4, StorageGib: 30}, map[string]string{"plan_category": "v5", "cpu_type": "dedicated", "transfer_gib": "4000"}),
		want("mem1", "s5-2vcpu-4gb-30gb", vm, "0.05192", "", &model.Resources{Vcpu: 2, MemoryGib: 4, StorageGib: 30}, map[string]string{"plan_category": "v5", "cpu_type": "shared", "transfer_gib": "4000"}),
		want("lon1", "m-2vcpu-16gb-intel", vm, "0.14732", "99", &model.Resources{Vcpu: 2, MemoryGib: 16, StorageGib: 50}, map[string]string{"plan_category": "memoryOptimized", "cpu_option": "premiumIntel", "cpu_type": "dedicated", "transfer_gib": "4000"}),
		want("atl1", "gpu-mi300x8-1536gb", accel, "20.72", "", &model.Resources{Vcpu: 160, MemoryGib: 1920, StorageGib: 2046, Gpu: &model.Gpu{Model: "MI300X", Count: 8, VramGib: 192}}, map[string]string{"plan_category": "gpu", "transfer_gib": "60000", "catalog_sku": "1-DR-DROPL-00324"}),
	}

	for _, c := range cases {
		if o := byID[c.GetId()]; !proto.Equal(o, c) {
			t.Errorf("%s: got %v", c.GetId(), o)
		}
	}

	absent := []string{
		// regular CPUs are not offered in ATL1, nor premium AMD in SFO2
		"digitalocean:atl1:s-1vcpu-1gb:on_demand",
		"digitalocean:sfo2:s-1vcpu-1gb-amd:on_demand",
		// GPUs are offered only where the on-demand table lists their model
		"digitalocean:nyc1:gpu-h100x8-640gb:on_demand",
		// v5 is not offered in NYC1
		"digitalocean:nyc1:g5-2vcpu-4gb-30gb:on_demand",
		// the pages' slugs of GPU sizes the catalog lists under another slug
		"digitalocean:tor1:gpu-rtx4000x1-20gb:on_demand",
		"digitalocean:tor1:gpu-rtx6000x1-48gb:on_demand",
		"digitalocean:nyc2:gpu-h200x8-1920gb:on_demand",
	}

	for _, id := range absent {
		if byID[id] != nil {
			t.Errorf("emitted: %s", id)
		}
	}

	// Spot sizes are in another catalog group, and the pages' spot lists are not read.
	for id := range byID {
		if strings.Contains(id, "spot") {
			t.Errorf("emitted: %s", id)
		}
	}
}

// TestHTTPErrorClass fails with a publishable class when a response is missing.
func TestHTTPErrorClass(t *testing.T) {
	_, cErr := New(collector.NewReplayClient(t.TempDir())).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
