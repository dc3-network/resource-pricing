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

package ovh

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/ovh"

var (
	fr = subsidiaries[0]
	us = subsidiaries[1]
)

// fixture reads the recorded response of rawURL.
func fixture(t *testing.T, rawURL string) []byte {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	b, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

	if rErr != nil {
		t.Fatal(rErr)
	}

	return b
}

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

// TestCollectFixtures parses the recorded catalogs and pricing pages in testdata/ovh without touching the network.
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
		r, p := o.GetResources(), o.GetPrice()

		if r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0 || o.GetRegion() != strings.ToLower(o.GetRegion()) || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND {
			t.Fatalf("%s: %v", o.GetId(), o)
		}

		if o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU && r.GetGpu().GetCount() <= 0 {
			t.Fatalf("%s: gpu %v", o.GetId(), r.GetGpu())
		}

		// The US regions are sold by OVH US in USD, every other region by OVH SAS in EUR.
		want := map[bool]string{true: "USD", false: "EUR"}[strings.HasPrefix(o.GetRegion(), "us-")]

		if p.GetCurrency() != want || o.GetAttrs()[attrSubsidiary] != map[string]string{"USD": "US", "EUR": "FR"}[want] {
			t.Fatalf("%s: %s from %s", o.GetId(), p.GetCurrency(), o.GetAttrs()[attrSubsidiary])
		}
	}

	if len(byID) < minOffers || len(byID) > 3000 {
		t.Fatalf("%d offers", len(byID))
	}

	vm, gpu, metal := model.ResourceClass_RESOURCE_CLASS_VM, model.ResourceClass_RESOURCE_CLASS_GPU, model.ResourceClass_RESOURCE_CLASS_BAREMETAL
	cases := []struct {
		id, amount, currency, category string
		class                          model.ResourceClass
		vcpu, memory, storage          float64
		gpu                            *model.Gpu
	}{
		// 5120000 micro-cents; memory 8 "Gb", read as GB: 7.450580596923828 GiB
		{"ovh:gra11:b3-8:on_demand", "0.0512", "EUR", "general-purpose", vm, 2, 7.450580596923828, 50, nil},
		// a Local Zone price group, priced from the catalog's matching pricing
		{"ovh:eu-west-lz-bru-a:b3-8:on_demand", "0.0512", "EUR", "general-purpose", vm, 2, 7.450580596923828, 50, nil},
		{"ovh:eu-west-par:c3-8:on_demand", "0.0913", "EUR", "cpu", vm, 4, 7.450580596923828, 100, nil},
		{"ovh:us-east-va-1:b3-8:on_demand", "0.0605", "USD", "general-purpose", vm, 2, 7.450580596923828, 50, nil},
		{"ovh:us-east-lz-dal-a:b3-8:on_demand", "0.0605", "USD", "general-purpose", vm, 2, 7.450580596923828, 50, nil},
		// local NVMe plus the NVMe disks of an IOPS flavor: 50 + 1900 GB
		{"ovh:gra11:i1-45:on_demand", "0.439", "EUR", "iops", vm, 8, 41.90951585769653, 1950, nil},
		// 200 GB NVMe plus a 3840 GB passthrough disk
		{"ovh:gra11:h100-380:on_demand", "2.8", "EUR", "cloud-gpu", gpu, 30, 353.90257835388184, 4040, &model.Gpu{Model: "H100", Count: 1, VramGb: 80}},
		{"ovh:gra9:rtx5000-28:on_demand", "0.36", "EUR", "cloud-gpu", gpu, 4, 26.0770320892334, 400, &model.Gpu{Model: "Quadro RTX 5000", Count: 1, VramGb: 16}},
		{"ovh:us-east-va-1:l4-90:on_demand", "1", "USD", "cloud-gpu", gpu, 22, 83.81903171539307, 400, &model.Gpu{Model: "L4", Count: 1, VramGb: 24}},
		// metal: vCPUs are hardware threads (4 cores, 8 threads), memory 32 GiB as its sizeUnit states, 2 x 960 GB
		{"ovh:gra11:bm-s1:on_demand", "0.5", "EUR", "metal", metal, 8, 32, 1920, nil},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r := o.GetPrice(), o.GetResources()
		g := r.GetGpu()

		if p.GetAmount() != c.amount || p.GetCurrency() != c.currency || p.GetMonthlyCap() != "" || o.GetClass() != c.class || o.GetAttrs()[attrCategory] != c.category || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage {
			t.Errorf("%s: got %v", c.id, o)
		}

		if c.gpu != nil && (g.GetModel() != c.gpu.GetModel() || g.GetCount() != c.gpu.GetCount() || g.GetVramGb() != c.gpu.GetVramGb()) {
			t.Errorf("%s gpu: got %v", c.id, g)
		}
	}

	// Rubin, announced without a catalog price or regions, and the private image catalog produce no records.
	for _, o := range byID {
		if o.GetSku() == "rubin-nvl8" || o.GetSku() == "image" {
			t.Errorf("non-instance emitted: %s", o.GetId())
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
