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

package gcp

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const fixtures = "../../../testdata/gcp"

var (
	idPattern = regexp.MustCompile(`^([a-z0-9-]+):([a-z0-9-]+):([^:\s]+):(on_demand|spot|reserved|market)(:[a-z0-9_.-]+)?$`)
	aSeries   = regexp.MustCompile(`^a[0-9]+-`)
)

func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	regions := map[string]bool{}

	for _, o := range res.Offers {
		byID[o.GetId()] = o
		regions[o.GetRegion()] = true
	}

	// The fixtures keep us-central1 and europe-west1 of every table, and every region of each page's first machine type table;
	// of the disk and network pages, every region: 533 block storage, 913 egress and 46 IPv4 records.
	if len(byID) != 3566 || len(res.Offers) != len(byID) || len(regions) != 46 {
		t.Fatalf("%d offers, %d distinct, %d regions", len(res.Offers), len(byID), len(regions))
	}

	vm, gpu, metal := model.ResourceClass_RESOURCE_CLASS_VM, model.ResourceClass_RESOURCE_CLASS_GPU, model.ResourceClass_RESOURCE_CLASS_BAREMETAL
	cases := []struct {
		id, amount string
		class      model.ResourceClass
		resources  *model.Resources
	}{
		// a general-purpose type in two regions
		{"gcp:us-central1:e2-standard-2:on_demand", "0.06701142", vm, &model.Resources{Vcpu: 2, MemoryGib: 8}},
		{"gcp:europe-west1:e2-standard-2:on_demand", "0.07371546", vm, &model.Resources{Vcpu: 2, MemoryGib: 8}},
		// shared-core types: the table gives e2-micro 2 vCPUs, f1-micro a fraction of one
		{"gcp:us-central1:e2-micro:on_demand", "0.008376428", vm, &model.Resources{Vcpu: 2, MemoryGib: 1}},
		{"gcp:us-central1:f1-micro:on_demand", "0.0076", vm, &model.Resources{Vcpu: 0.2, MemoryGib: 0.6}},
		// from the first table of its page, kept for every region
		{"gcp:asia-northeast2:c4-standard-2:on_demand", "0.12439532", vm, &model.Resources{Vcpu: 2, MemoryGib: 7}},
		// a bare metal machine type
		{"gcp:us-central1:c3-standard-192-metal:on_demand", "9.677184", metal, &model.Resources{Vcpu: 192, MemoryGib: 768}},
		{"gcp:us-central1:m3-ultramem-32:on_demand", "6.0912", vm, &model.Resources{Vcpu: 32, MemoryGib: 976}},
		{"gcp:us-central1:z3-highmem-14-standardlssd:on_demand", "1.769304123", vm, &model.Resources{Vcpu: 14, MemoryGib: 112, StorageGb: 3221.225472}},
		// memory in the unit stated: c4n's bare "90" under "Memory" in GB as Google's machine type documentation gives it, m4n's
		// bare "62" under "Memory (GiB)" in GiB; components state "Memory: 170GB" (a2-ultragpu-1g) and "Memory: 1,871GB" (a3-highgpu-8g)
		{"gcp:us-central1:c4n-standard-24:on_demand", "1.89765", vm, &model.Resources{Vcpu: 24, MemoryGib: 83.81903171539307}},
		{"gcp:us-central1:m4n-hypermem-4:on_demand", "0.6416164", vm, &model.Resources{Vcpu: 4, MemoryGib: 62}},
		// GPU memory per machine type from the GPU documentation, in GB as Google states it: A100 40 GB (a2-highgpu) and 80 GB (a2-ultragpu)
		{"gcp:us-central1:a2-highgpu-1g:on_demand", "3.673385", gpu, &model.Resources{Vcpu: 12, MemoryGib: 85, Gpu: &model.Gpu{Model: "A100", Count: 1, VramGb: 40}}},
		{"gcp:us-central1:a2-ultragpu-1g:on_demand", "5.06879789", gpu, &model.Resources{Vcpu: 12, MemoryGib: 158.32483768463135, StorageGb: 295.2790016, Gpu: &model.Gpu{Model: "A100", Count: 1, VramGb: 80}}},
		{"gcp:us-central1:a3-highgpu-8g:on_demand", "88.490000119", gpu, &model.Resources{Vcpu: 208, MemoryGib: 1742.5045371055603, StorageGb: 6442.450944, Gpu: &model.Gpu{Model: "H100", Count: 8, VramGb: 80}}},
		{"gcp:us-central1:a3-ultragpu-8g:on_demand", "84.806908493", gpu, &model.Resources{Vcpu: 224, MemoryGib: 2749.2642402648926, StorageGb: 12884.901888, Gpu: &model.Gpu{Model: "H200", Count: 8, VramGb: 141}}},
		// the A series table prices us-central1 alone (see page.go)
		{"gcp:europe-west4:a2-highgpu-1g:on_demand", "", gpu, nil},
		{"gcp:us-central1:g4-standard-6:on_demand", "0.64688", gpu, &model.Resources{Vcpu: 6, MemoryGib: 22, Gpu: &model.Gpu{Model: "RTX PRO 6000", Fraction: 0.125, VramGb: 12}}},
		{"gcp:us-central1:g2-standard-4:on_demand", "0.706832276", gpu, &model.Resources{Vcpu: 4, MemoryGib: 16, Gpu: &model.Gpu{Model: "L4", Count: 1, VramGb: 24}}},
		// not sold on demand ("N/A")
		{"gcp:us-central1:a4-highgpu-8g:on_demand", "", gpu, nil},
		// sole-tenant nodes are not machine types
		{"gcp:us-central1:c3-node-176-352:on_demand", "", vm, nil},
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

		if p.GetAmount() != c.amount || o.GetClass() != c.class || o.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || !proto.Equal(o.GetResources(), c.resources) {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	components := map[string]string{"gcp:us-central1:n2-custom:on_demand:vcpu": "0.03319155", "gcp:us-central1:n2-custom:on_demand:memory_gib": "0.00444885", "gcp:europe-west1:e2-custom:on_demand:vcpu": "0.02519304"}

	for id, amount := range components {
		o := byID[id]

		if o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetPrice().GetAmount() != amount || o.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || o.GetResources() != nil {
			t.Errorf("%s: got %v", id, o)
		}
	}

	parts := []struct {
		id, amount string
		component  model.Component
		attrs      map[string]string
	}{
		// per GiB per hour as stated; Standard PD's free tier is its allowance
		{"gcp:us-central1:pd-balanced:on_demand:storage_gib", "0.000136986", model.Component_COMPONENT_STORAGE_GIB, map[string]string{"storage_type": "block"}},
		{"gcp:us-central1:pd-standard:on_demand:storage_gib", "0.000054795", model.Component_COMPONENT_STORAGE_GIB, map[string]string{"storage_type": "block", "free_allowance": "0 gibibyte month to 30 gibibyte month, per 1 month / account"}},
		{"gcp:europe-west1:hyperdisk-balanced:on_demand:storage_gib", "0.000120548", model.Component_COMPONENT_STORAGE_GIB, map[string]string{"storage_type": "block"}},
		// a Premium Tier tier per destination, a Standard Tier tier
		{"gcp:us-central1:internet-premium-north-america:on_demand:egress_gib.from-1gib", "0.12", model.Component_COMPONENT_EGRESS_GIB, map[string]string{"network_tier": "premium", "destination": "North America", "free_allowance": "0 gibibyte to 1 gibibyte, per 1 month / account", "tier_from_gib": "1", "tier_to_gib": "1024"}},
		{"gcp:us-central1:internet-premium-china-destinations-excluding-hong-kong:on_demand:egress_gib.from-10240gib", "0.2", model.Component_COMPONENT_EGRESS_GIB, map[string]string{"network_tier": "premium", "destination": "China destinations (excluding Hong Kong)", "tier_from_gib": "10240"}},
		{"gcp:europe-west1:internet-standard:on_demand:egress_gib.from-200gib", "0.085", model.Component_COMPONENT_EGRESS_GIB, map[string]string{"network_tier": "standard", "free_allowance": "First 200 GiB per month free (per account, across all regions)", "tier_from_gib": "200", "tier_to_gib": "10240"}},
		// one global price, in every region
		{"gcp:asia-northeast2:external-ip:on_demand:ipv4", "0.005", model.Component_COMPONENT_IPV4, map[string]string{"price_scope": "global", "free_allowance": "Both static and ephemeral IP addresses assigned to standard VM instances are offered with a free tier. This free usage is limited to one hour per month per account."}},
		// regions without machine types are left out, and europe-west5 has no egress price
		{"gcp:asia-southeast4:pd-ssd:on_demand:storage_gib", "", 0, nil},
		{"gcp:asia-southeast4:internet-standard:on_demand:egress_gib.from-200gib", "", 0, nil},
		{"gcp:europe-west5:internet-standard:on_demand:egress_gib.from-200gib", "", 0, nil},
	}

	for _, c := range parts {
		o := byID[c.id]

		if c.amount == "" {
			if o != nil {
				t.Errorf("emitted: %s", c.id)
			}

			continue
		}

		unit := model.PriceUnit_PRICE_UNIT_HOUR

		if c.component == model.Component_COMPONENT_EGRESS_GIB {
			unit = model.PriceUnit_PRICE_UNIT_GIB
		}

		if p := o.GetPrice(); o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.component || o.GetClass() != vm || p.GetAmount() != c.amount || p.GetUnit() != unit || p.GetCurrency() != "USD" || !maps.Equal(o.GetAttrs(), c.attrs) {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	for _, o := range res.Offers {
		m := idPattern.FindStringSubmatch(o.GetId())

		switch {
		case m == nil || m[1] != provider || m[2] != o.GetRegion() || m[3] != o.GetSku() || o.GetRegion() == collector.Global:
			t.Fatalf("bad id: %v", o)
		case o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE && (o.GetResources().GetVcpu() <= 0 || o.GetResources().GetMemoryGib() <= 0):
			t.Fatalf("offer without resources: %v", o)
		case (o.GetClass() == gpu) != (o.GetResources().GetGpu() != nil):
			t.Fatalf("GPU class without a GPU: %v", o)
		case o.GetClass() == gpu && o.GetResources().GetGpu().GetVramGb() <= 0:
			t.Fatalf("GPU without memory: %v", o)
		case aSeries.MatchString(o.GetSku()) && o.GetRegion() != "us-central1":
			t.Fatalf("A series outside us-central1: %v", o)
		}
	}
}

func TestHTTPErrorClass(t *testing.T) {
	_, cErr := New(collector.NewReplayClient(t.TempDir())).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}

// TestTrimFixture re-trims recorded fixtures: trimming keeps what the collector reads, so a trimmed page trims to itself.
func TestTrimFixture(t *testing.T) {
	trimmer, ok := New(nil).(collector.Trimmer)

	if !ok {
		t.Fatal("not a Trimmer")
	}

	for _, rawURL := range []string{overviewURL, overviewURL + "/general-purpose", overviewURL + "/accelerator-optimized", gpuDocsURL, diskURL, networkURL} {
		req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
		body, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

		if rErr != nil {
			t.Fatal(rErr)
		}

		trimmed, tErr := trimmer.TrimFixture(req, body)

		if tErr != nil || !bytes.Equal(trimmed, body) {
			t.Errorf("%s: trimmed %d bytes of %d: %v", rawURL, len(trimmed), len(body), tErr)
		}
	}

	// a page without machine types, such as another page the overview links, trims to one
	req, _ := http.NewRequest(http.MethodGet, overviewURL+"/sole-tenant", nil)
	trimmed, tErr := trimmer.TrimFixture(req, []byte("<html></html>"))

	if tErr != nil {
		t.Fatal(tErr)
	}

	if p, pErr := parsePage(trimmed, nil); pErr != nil || len(p.instances) != 0 {
		t.Fatalf("got %v, %v", p, pErr)
	}
}

// BenchmarkParsePage parses and cross-checks the recorded general-purpose page.
func BenchmarkParsePage(b *testing.B) {
	req, _ := http.NewRequest(http.MethodGet, overviewURL+"/general-purpose", nil)
	body, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

	if rErr != nil {
		b.Fatal(rErr)
	}

	b.ReportAllocs()

	for b.Loop() {
		p, pErr := parsePage(body, nil)

		if pErr != nil {
			b.Fatal(pErr)
		}

		if err := p.crossCheck(); err != nil {
			b.Fatal(err)
		}
	}
}

// TestSizeGB checks Local SSD cells: GiB converted to GB, and a cell without a unit, which states no size, read as none.
func TestSizeGB(t *testing.T) {
	cases := map[string]float64{"375 GiB": 402.653184, "3,000 GiB": 3221.225472, "375 GB": 375, "375": 0, "-": 0, "": 0}

	for in, want := range cases {
		if got := sizeGB(quantitySize.FindStringSubmatch(in)); got != want {
			t.Errorf("sizeGB(%q) = %v; want %v", in, got, want)
		}
	}

	if got := sizeGB(componentSSD.FindStringSubmatch("GPUs: 8 vCPUs: 224 Memory: 2952GiB SSD: 12000 GiB")); got != 12884.901888 {
		t.Errorf("component SSD = %v", got)
	}
}
