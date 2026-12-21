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

package scaleway

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	fixtures      = "../../../testdata/scaleway"
	catalogPage1  = catalogURL + "?page=1&page_size=500&product_types=instance&product_types=elastic_metal"
	allPage1      = catalogURL + "?page=1&page_size=10000"
	serversFrPar2 = serversURL + "fr-par-2/products/servers?page=1&per_page=100"
)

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

// TestCollectFixtures parses the recorded API responses in testdata/scaleway without touching the network.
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
		r, p := o.GetResources(), o.GetPrice()

		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			parts[o.GetComponent()]++

			continue
		}

		if r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0 || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" {
			t.Fatalf("%s: resources %v price %v", o.GetId(), r, p)
		}

		if o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU && (r.GetGpu().GetCount() <= 0 || r.GetGpu().GetModel() == "") {
			t.Fatalf("%s: gpu %v", o.GetId(), r.GetGpu())
		}
	}

	if len(byID) < 900 || len(byID) > 5000 || len(regions) != 12 {
		t.Fatalf("%d offers in %d regions", len(byID), len(regions))
	}

	// Today: 33 volume records (3 types) and 19 address records (2 products).
	if parts[model.Component_COMPONENT_STORAGE_GIB] < minVolumes || parts[model.Component_COMPONENT_STORAGE_GIB] > 100 || parts[model.Component_COMPONENT_IPV4] < 2*minAddresses || parts[model.Component_COMPONENT_IPV4] > 60 || len(parts) != 2 {
		t.Fatalf("components %v", parts)
	}

	components := []struct {
		id, amount, stated string
		part               model.Component
		class              model.ResourceClass
	}{
		// 0.000129999 per GB-hour is 0.000129999 * 1.073741824 per GiB-hour, exactly.
		{"scaleway:fr-par-1:volume-low-latency-5k:on_demand:storage_gib", "0.000139585363378176", "0.000129999", model.Component_COMPONENT_STORAGE_GIB, model.ResourceClass_RESOURCE_CLASS_VM},
		{"scaleway:it-mil-2:volume-low-latency-15k:on_demand:storage_gib", "0.000190052302848", "0.000177", model.Component_COMPONENT_STORAGE_GIB, model.ResourceClass_RESOURCE_CLASS_VM},
		// Sold at end_of_growth, still sold.
		{"scaleway:pl-waw-3:volume-ssd:on_demand:storage_gib", "0.000139585363378176", "0.000129999", model.Component_COMPONENT_STORAGE_GIB, model.ResourceClass_RESOURCE_CLASS_VM},
		// Per address per hour, as stated.
		{"scaleway:nl-ams-2:zonal-flexible-ipv4:on_demand:ipv4", "0.005", "", model.Component_COMPONENT_IPV4, model.ResourceClass_RESOURCE_CLASS_VM},
		{"scaleway:fr-par-2:bare-metal-flexible-ipv4:on_demand:ipv4", "0.005", "", model.Component_COMPONENT_IPV4, model.ResourceClass_RESOURCE_CLASS_BAREMETAL},
	}

	for _, c := range components {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, a := o.GetPrice(), o.GetAttrs()
		storage := c.part == model.Component_COMPONENT_STORAGE_GIB

		if o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.part || o.GetClass() != c.class || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetAmount() != c.amount || p.GetCurrency() != "EUR" || a["stated_price"] != c.stated || (a["stated_unit"] == "GB-hour") != storage || (a["storage_type"] == "block") != storage {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	// Snapshots, local and scratch volumes, retired volume types, the free IPv6 addresses and the Regional Flexible IPv4
	// produce no records.
	for _, id := range []string{"scaleway:fr-par-1:snapshot:on_demand:storage_gib", "scaleway:fr-par-1:performance-block-storage---ssd:on_demand:storage_gib", "scaleway:fr-par-1:zonal-flexible-ipv6:on_demand:ipv4"} {
		if byID[id] != nil {
			t.Errorf("dropped product emitted: %s", id)
		}
	}

	cases := []struct {
		id, amount, billing   string
		class                 model.ResourceClass
		vcpu, memory, storage float64
		gpuModel              string
		gpuCount              int32
		vram                  float64
	}{
		// per hour; ram.size 8589934592 bytes
		{"scaleway:fr-par-2:POP2-2C-8G:on_demand", "0.0735", "hour", model.ResourceClass_RESOURCE_CLASS_VM, 2, 8, 0, "", 0, 0},
		{"scaleway:nl-ams-1:STARDUST1-S:on_demand", "0.0006", "hour", model.ResourceClass_RESOURCE_CLASS_VM, 1, 1, 0, "", 0, 0},
		// per minute 0.013125, times 60; gpu_memory 25769803776 bytes (24 GiB) is 25.769803776 GB
		{"scaleway:fr-par-2:L4-1-24G:on_demand", "0.7875", "minute", model.ResourceClass_RESOURCE_CLASS_GPU, 8, 48, 0, "L4", 1, 25.769803776},
		// per minute 0.42218; H100-SXM is H100
		{"scaleway:fr-par-2:H100-SXM-8-80G:on_demand", "25.3308", "minute", model.ResourceClass_RESOURCE_CLASS_GPU, 128, 960, 0, "H100", 8, 85.89934592},
		// RTX6000-Blackwell is RTX PRO 6000
		{"scaleway:fr-par-2:RTX6000B-1-96G:on_demand", "2.88", "minute", model.ResourceClass_RESOURCE_CLASS_GPU, 28, 240, 0, "RTX PRO 6000", 1, 103.079215104},
		{"scaleway:fr-par-1:RENDER-S:on_demand", "1.221", "hour", model.ResourceClass_RESOURCE_CLASS_GPU, 10, 42, 0, "P100", 1, 17.179869184},
		// Elastic Metal: vCPUs are threads; storage.total 2048419086336 bytes ("2 x 1.02 TB SSD")
		{"scaleway:fr-par-2:EM-A116X-SSD:on_demand", "0.077", "hour", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 4, 32, 2048.419086336, "", 0, 0},
		// Elastic Metal GPU server: "RTX PRO 6000 Blackwell SE" is RTX PRO 6000, memory unknown
		{"scaleway:fr-par-2:EM-T430E-6000:on_demand", "10.137", "hour", model.ResourceClass_RESOURCE_CLASS_GPU, 64, 576, 30720, "RTX PRO 6000", 2, 0},
		{"scaleway:fr-par-2:EM-T830E-MI325X:on_demand", "36", "hour", model.ResourceClass_RESOURCE_CLASS_GPU, 256, 3072, 94080, "MI325X", 8, 0},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r, g := o.GetPrice(), o.GetResources(), o.GetResources().GetGpu()

		if p.GetAmount() != c.amount || p.GetMonthlyCap() != "" || o.GetAttrs()["billing_unit"] != c.billing || o.GetClass() != c.class || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage || g.GetModel() != c.gpuModel || g.GetCount() != c.gpuCount || g.GetVramGb() != c.vram {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	metal, vm := byID["scaleway:fr-par-2:EM-A116X-SSD:on_demand"].GetAttrs(), byID["scaleway:fr-par-2:POP2-2C-8G:on_demand"].GetAttrs()

	if metal["bare_metal"] != "true" || metal["range"] != "Aluminium" || metal["offer_id"] == "" || vm["range"] != "General Purpose" || vm["shared_cpu"] != "false" {
		t.Errorf("attrs: %v / %v", metal, vm)
	}

	// Windows types, retired and end-of-sale products produce no records.
	for _, id := range []string{"scaleway:fr-par-1:POP2-2C-8G-WIN:on_demand", "scaleway:fr-par-1:VC1-S:on_demand", "scaleway:nl-ams-1:EM-A115X-SSD:on_demand"} {
		if byID[id] != nil {
			t.Errorf("dropped product emitted: %s", id)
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

// TestFormatChecks fails the source with format_changed when a listing comes back implausibly small.
func TestFormatChecks(t *testing.T) {
	cases := map[string]map[string]string{
		"catalog empty":         {catalogPage1: `{"products": [], "total_count": 0}`},
		"catalog without total": {catalogPage1: `{"products": []}`},
		// The listing of every type no longer holds the volume types and address products.
		"components gone":      {allPage1: `{"products": [], "total_count": 0}`},
		"server types too few": {serversFrPar2: `{"servers": {"L4-1-24G": {"gpu": 1, "gpu_info": {"gpu_memory": 25769803776}}}}`},
	}

	for name, bodies := range cases {
		_, cErr := New(override(t, bodies)).Collect(context.Background())

		if cErr == nil || cErr.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, cErr)
		}
	}
}

// catalogOf returns a one-page catalog of products that resolve to enough records, padded with retired products to n.
func catalogOf(t *testing.T, n int) string {
	t.Helper()

	ps := fakeProducts(500, 80, 0, 0, 8)

	// GPU types whose memory the recorded server types state.
	for _, zone := range []string{"fr-par-1", "fr-par-2", "pl-waw-2"} {
		for _, sku := range []string{"L4-1-24G", "L4-2-24G", "L4-4-24G", "L4-8-24G"} {
			ps = append(ps, gpuInst(sku, zone))
		}
	}

	for i := len(ps); i < n; i++ {
		p := inst("R-"+strconv.Itoa(i), "fr-par-1")
		p.Status = "retired"
		ps = append(ps, p)
	}

	b, mErr := json.Marshal(map[string]any{"products": ps, "total_count": len(ps)})

	if mErr != nil {
		t.Fatal(mErr)
	}

	return string(b)
}

// TestProductFloor fails with format_changed when the catalog lists fewer than minProducts products, even if they resolve.
func TestProductFloor(t *testing.T) {
	res, cErr := New(override(t, map[string]string{catalogPage1: catalogOf(t, minProducts)})).Collect(context.Background())

	if cErr != nil || len(res.Offers) != 644 {
		t.Fatalf("at the floor: %v", cErr)
	}

	if _, err := New(override(t, map[string]string{catalogPage1: catalogOf(t, minProducts-1)})).Collect(context.Background()); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("under the floor: %v", err)
	}
}
