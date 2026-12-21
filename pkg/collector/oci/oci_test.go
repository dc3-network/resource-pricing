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

package oci

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/oci"

// override writes fixtures for the given URLs into a directory that replay reads before the recorded ones.
func override(t *testing.T, bodies map[string]string) *collector.HTTPClient {
	t.Helper()

	dir := t.TempDir()

	for u, body := range bodies {
		req, _ := http.NewRequest(http.MethodGet, u, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return collector.NewReplayClient(dir, fixtures)
}

// TestCollectFixtures parses the recorded responses in testdata/oci without touching the network.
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
		r, p := o.GetResources(), o.GetPrice()

		// Egress is priced per region group, per GiB; everything else once for every region, per hour.
		transfer := o.GetComponent() == model.Component_COMPONENT_EGRESS_GIB
		unit := map[bool]model.PriceUnit{false: model.PriceUnit_PRICE_UNIT_HOUR, true: model.PriceUnit_PRICE_UNIT_GIB}[transfer]

		if o.GetRegion() == collector.Global || (o.GetAttrs()[collector.AttrPriceScope] == collector.Global) == transfer || p.GetUnit() != unit || p.GetCurrency() != "USD" {
			t.Fatalf("%s: region %s price %v", o.GetId(), o.GetRegion(), p)
		}

		if o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE && (r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0) {
			t.Fatalf("%s: resources %v", o.GetId(), r)
		}

		if o.GetComponent() == model.Component_COMPONENT_IPV4 {
			t.Fatalf("%s: OCI prices no public IP", o.GetId())
		}

		if o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU && r.GetGpu().GetCount() <= 0 {
			t.Fatalf("%s: gpu %v", o.GetId(), r.GetGpu())
		}
	}

	// 45 regions times 33 components of 15 series, 23 shapes of the 8 series priced per OCPU alone, 21 GPU shapes, 14 shapes
	// composed from components, the block volume and egress.
	if len(regions) != 45 || len(byID) != 45*(33+23+21+14+1+1) {
		t.Fatalf("%d offers in %d regions", len(byID), len(regions))
	}

	components := []struct {
		id, amount string
		component  model.Component
		attrs      map[string]string
	}{
		// 0.025 per OCPU over 2 vCPUs; 0.0015 per GB times 1.073741824 GB per GiB
		{"oci:us-ashburn-1:Standard.E4:on_demand:vcpu", "0.0125", model.Component_COMPONENT_VCPU, map[string]string{"ocpu_price": "0.025", "vcpus_per_ocpu": "2", "part_number": "B93113", "shapes": "BM.Standard.E4.128,VM.Standard.E4.Flex"}},
		{"oci:us-ashburn-1:Standard.E4:on_demand:memory_gib", "0.001610612736", model.Component_COMPONENT_MEMORY_GIB, map[string]string{"gb_price": "0.0015", "part_number": "B93114"}},
		// Ampere A1: an OCPU is one vCPU, priced beyond the free tier
		{"oci:eu-frankfurt-1:Standard.A1:on_demand:vcpu", "0.01", model.Component_COMPONENT_VCPU, map[string]string{"ocpu_price": "0.01", "vcpus_per_ocpu": "1"}},
		// X9-based Standard3; A2 has no bare metal shape
		{"oci:us-ashburn-1:Standard3:on_demand:vcpu", "0.02", model.Component_COMPONENT_VCPU, map[string]string{"shapes": "BM.Standard3.64,VM.Standard3.Flex"}},
		{"oci:us-ashburn-1:Standard.A2:on_demand:vcpu", "0.007", model.Component_COMPONENT_VCPU, map[string]string{"shapes": "VM.Standard.A2.Flex"}},
		// 0.0612 per TB times 0.001073741824 TB per GiB
		{"oci:ap-tokyo-1:DenseIO.E5:on_demand:storage_gib", "0.0000657129996288", model.Component_COMPONENT_STORAGE_GIB, map[string]string{"tb_price": "0.0612", "part_number": "B98204", "storage_type": "local"}},
		// 0.0255 per GB-month times 1.073741824 GB per GiB over 728 hours, 0.00003761046215..., rounded to 12 places
		{"oci:us-ashburn-1:block-volume:on_demand:storage_gib", "0.000037610462", model.Component_COMPONENT_STORAGE_GIB, map[string]string{"stated_price": "0.0255", "stated_unit": "GB-month", "storage_type": "block", "part_number": "B91961", "price_scope": "global"}},
		// beyond 10240 GB a month free: 0.0085 per GB (Ashburn), 0.025 (Tokyo, Sao Paulo), 0.05 (Jerusalem) times 1.073741824
		{"oci:us-ashburn-1:internet:on_demand:egress_gib", "0.009126805504", model.Component_COMPONENT_EGRESS_GIB, map[string]string{"stated_price": "0.0085", "stated_unit": "GB", "tier_from_gib": "9536.7431640625", "free_allowance": "10240 GB per month", "origin": "North America, Europe, and UK", "part_number": "B88327"}},
		{"oci:ap-tokyo-1:internet:on_demand:egress_gib", "0.0268435456", model.Component_COMPONENT_EGRESS_GIB, map[string]string{"stated_price": "0.025", "origin": "APAC, Japan, and South America"}},
		{"oci:sa-saopaulo-1:internet:on_demand:egress_gib", "0.0268435456", model.Component_COMPONENT_EGRESS_GIB, map[string]string{"part_number": "B93455"}},
		{"oci:il-jerusalem-1:internet:on_demand:egress_gib", "0.0536870912", model.Component_COMPONENT_EGRESS_GIB, map[string]string{"stated_price": "0.05", "origin": "Middle East and Africa"}},
	}

	for _, c := range components {
		o := byID[c.id]

		if o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.component || o.GetPrice().GetAmount() != c.amount || o.GetResources() != nil || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM {
			t.Errorf("%s: got %v", c.id, o)

			continue
		}

		for k, v := range c.attrs {
			if o.GetAttrs()[k] != v {
				t.Errorf("%s: attr %s %q", c.id, k, o.GetAttrs()[k])
			}
		}
	}

	instances := []struct {
		id, amount string
		class      model.ResourceClass
		res        *model.Resources
	}{
		// 8 GPUs at 10; 112 OCPUs of Intel hosts are 224 vCPUs; 2048 GB and 16 x 3.84 TB as the docs state them
		{"oci:us-ashburn-1:BM.GPU.H100.8:on_demand", "80", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 224, MemoryGib: 1907.3486328125, StorageGb: 61440, Gpu: &model.Gpu{Model: "H100", Count: 8, VramGb: 80}}},
		// Grace hosts: an OCPU is a core; the price list states 189GB per GPU
		{"oci:us-ashburn-1:BM.GPU.GB200.4:on_demand", "64", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 144, MemoryGib: 894.0696716308594, StorageGb: 30720, Gpu: &model.Gpu{Model: "B200", Count: 4, VramGb: 189}}},
		// "8x AMD MI355X 288GB Matrix Core"
		{"oci:us-ashburn-1:BM.GPU.MI355X.8:on_demand", "68.8", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 256, MemoryGib: 2861.02294921875, StorageGb: 61440, Gpu: &model.Gpu{Model: "MI355X", Count: 8, VramGb: 288}}},
		// the price list states no memory for the A10: the docs' 48 GB of GPU memory over 2 GPUs
		{"oci:us-ashburn-1:VM.GPU.A10.2:on_demand", "4", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 60, MemoryGib: 447.0348358154297, Gpu: &model.Gpu{Model: "A10", Count: 2, VramGb: 24}}},
		// priced per OCPU alone: 4 OCPUs at 0.0638; 60 GB
		{"oci:us-ashburn-1:VM.Standard2.4:on_demand", "0.2552", model.ResourceClass_RESOURCE_CLASS_VM, &model.Resources{Vcpu: 8, MemoryGib: 55.87935447692871}},
		{"oci:us-ashburn-1:BM.HPC.E5.144:on_demand", "6.336", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, &model.Resources{Vcpu: 288, MemoryGib: 715.2557373046875, StorageGb: 3840}},
		{"oci:us-ashburn-1:VM.DenseIO2.8:on_demand", "1.02", model.ResourceClass_RESOURCE_CLASS_VM, &model.Resources{Vcpu: 16, MemoryGib: 111.75870895385742, StorageGb: 6400}},
		// composed: 128 OCPUs at 0.025 and 2048 GB at 0.0015
		{"oci:us-ashburn-1:BM.Standard.E4.128:on_demand", "6.272", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, &model.Resources{Vcpu: 256, MemoryGib: 1907.3486328125}},
		// and 81.6 TB of NVMe at 0.0612: 128 x 0.03 + 1536 x 0.002 + 81.6 x 0.0612
		{"oci:eu-frankfurt-1:BM.DenseIO.E5.128:on_demand", "11.90592", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, &model.Resources{Vcpu: 256, MemoryGib: 1430.511474609375, StorageGb: 81600}},
		// Ampere A1 beyond the free tier, one vCPU an OCPU: 160 x 0.01 + 1024 x 0.0015
		{"oci:us-ashburn-1:BM.Standard.A1.160:on_demand", "3.136", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, &model.Resources{Vcpu: 160, MemoryGib: 953.67431640625}},
	}

	for _, c := range instances {
		o := byID[c.id]
		r, g := o.GetResources(), o.GetResources().GetGpu()

		if o.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || o.GetClass() != c.class || o.GetPrice().GetAmount() != c.amount || r.GetVcpu() != c.res.GetVcpu() || r.GetMemoryGib() != c.res.GetMemoryGib() || r.GetStorageGb() != c.res.GetStorageGb() || g.GetModel() != c.res.GetGpu().GetModel() || g.GetCount() != c.res.GetGpu().GetCount() || g.GetVramGb() != c.res.GetGpu().GetVramGb() {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	composed := byID["oci:ap-tokyo-1:BM.DenseIO.E5.128:on_demand"].GetAttrs()

	if composed["composed"] != "true" || composed["composed_from"] != "oci:ap-tokyo-1:DenseIO.E5:on_demand:vcpu,oci:ap-tokyo-1:DenseIO.E5:on_demand:memory_gib,oci:ap-tokyo-1:DenseIO.E5:on_demand:storage_gib" || composed["ocpus"] != "128" {
		t.Errorf("composed attrs: %v", composed)
	}

	// Shapes the price list or docs do not price whole are not instances: flexible shapes, the free micro shape and X5
	// shapes, whose part names no documented shape. OCI prices no public IP address.
	for _, sku := range []string{"VM.Standard.E4.Flex", "VM.DenseIO.E5.Flex", "VM.Standard.E2.1.Micro", "VM.Standard1.1", "BM.HPC2.36"} {
		if o := byID["oci:us-ashburn-1:"+sku+":on_demand"]; o != nil {
			t.Errorf("emitted %s", o.GetId())
		}
	}
}

// TestHTTPErrorClass fails with a publishable class when an endpoint is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}

// TestFormatChecks fails the source with format_changed when a source comes back implausibly small.
func TestFormatChecks(t *testing.T) {
	page := `<html><body><table><tr><th>Shape</th><th>OCPU</th><th>Memory (GB)</th></tr><tr><td>BM.Standard.E4.128</td><td>128</td><td>2048</td></tr></table></body></html>`
	cases := map[string]map[string]string{
		"few products":      {productsURL: `{"items": [{"partNumber": "B93113"}]}`},
		"no GPU table":      {priceListURL: page},
		"few shapes":        {shapesURL: page},
		"few regions":       {regionsURL: `<table><tr><th>Region Identifier</th></tr><tr><td>us-ashburn-1</td></tr></table>`},
		"no products array": {productsURL: `{"products": []}`},
	}

	for name, bodies := range cases {
		_, cErr := New(override(t, bodies)).Collect(context.Background())

		if cErr == nil || cErr.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, cErr)
		}
	}

	// A renamed column hides every region.
	renamed, rErr := os.ReadFile(filepath.Join(fixtures, "docs.oracle.com_en-us_iaas_Content_General_Concepts_regions.htm.json"))

	if rErr != nil {
		t.Fatal(rErr)
	}

	body := strings.ReplaceAll(string(renamed), "Region Identifier", "Region ID")

	if _, cErr := New(override(t, map[string]string{regionsURL: body})).Collect(context.Background()); cErr == nil || cErr.Error() != collector.ClassFormat {
		t.Errorf("renamed region column: %v", cErr)
	}
}

// TestProductsFloor fails with format_changed when the products API lists too few parts, even when every part the
// collector reads is among them.
func TestProductsFloor(t *testing.T) {
	b, rErr := os.ReadFile(filepath.Join(fixtures, "apexapps.oracle.com_pls_apex_cetools_api_v1_products___currencyCode=USD.json"))

	if rErr != nil {
		t.Fatal(rErr)
	}

	var doc struct {
		Items []map[string]any `json:"items"`
	}

	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}

	read := map[string]bool{}

	for _, s := range allSeries {
		read[s.ocpu], read[s.memory], read[s.nvme] = true, true, true
	}

	read[blockPart] = true

	for _, g := range egressGroups {
		read[g.part] = true
	}

	var kept []map[string]any

	for _, it := range doc.Items {
		if read[it["partNumber"].(string)] || it["metricName"] == "GPU Per Hour" {
			kept = append(kept, it)
		}
	}

	if len(kept) >= minProducts {
		t.Fatalf("%d parts kept", len(kept))
	}

	body, mErr := json.Marshal(map[string]any{"items": kept})

	if mErr != nil {
		t.Fatal(mErr)
	}

	if _, cErr := New(override(t, map[string]string{productsURL: string(body)})).Collect(context.Background()); cErr == nil || cErr.Error() != collector.ClassFormat {
		t.Fatalf("got %v", cErr)
	}
}
