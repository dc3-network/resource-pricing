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

package vultr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	fixtures  = "../../../testdata/vultr"
	plansURL  = baseURL + "/plans?per_page=500"
	metalURL  = baseURL + "/plans-metal?per_page=500"
	metalFile = fixtures + "/api.vultr.com_v2_plans-metal__per_page=500.json"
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

// soldGPUs returns the recorded bare metal listing with two GPU plans, unavailable everywhere today, listed in ewr.
func soldGPUs(t *testing.T) string {
	t.Helper()

	b, rErr := os.ReadFile(metalFile)

	if rErr != nil {
		t.Fatal(rErr)
	}

	var doc map[string]any

	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}

	for _, p := range doc["plans_metal"].([]any) {
		m := p.(map[string]any)

		if m["id"] == "vbm-72c-480gb-gh200-gpu" || m["id"] == "vbm-112c-2048gb-8-h100-gpu" {
			m["locations"] = []any{"ewr"}
		}
	}

	out, mErr := json.Marshal(doc)

	if mErr != nil {
		t.Fatal(mErr)
	}

	return string(out)
}

// TestCollectFixtures parses the recorded API responses in testdata/vultr without touching the network. No GPU plan with
// a stated GPU count is sold anywhere today, so two recorded bare metal GPU plans are given a location.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(override(t, map[string]string{metalURL: soldGPUs(t)})).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o

		// Components have no resources; TestReservedIPFixtures checks them.
		if r := o.GetResources(); (o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE && (r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0)) || o.GetRegion() == collector.Global {
			t.Fatalf("%s: resources %v region %s", o.GetId(), r, o.GetRegion())
		}
	}

	if len(byID) < minOffers || len(byID) > 10000 {
		t.Fatalf("%d offers", len(byID))
	}

	cases := []struct {
		id, amount, monthlyCap string
		class                  model.ResourceClass
		vcpu, memory, storage  float64
	}{
		// base price; ram 1024 is in MB as the API states it: 0.95367431640625 GiB
		{"vultr:ewr:vc2-1c-1gb:on_demand", "0.007", "5", model.ResourceClass_RESOURCE_CLASS_VM, 1, 0.95367431640625, 25},
		// location_cost override
		{"vultr:sao:vc2-1c-1gb:on_demand", "0.01", "", model.ResourceClass_RESOURCE_CLASS_VM, 1, 0.95367431640625, 25},
		// block storage only: no local storage
		{"vultr:ewr:vx1-c-2c-4g:on_demand", "0.04", "29.2", model.ResourceClass_RESOURCE_CLASS_VM, 2, 3.814697265625, 0},
		// bare metal: vCPUs are threads, storage is disk x disk_count
		{"vultr:ewr:vbm-4c-32gb:on_demand", "0.164", "120", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 8, 30.517578125, 480},
		{"vultr:ewr:vbm-72c-480gb-gh200-gpu:on_demand", "1.99", "", model.ResourceClass_RESOURCE_CLASS_GPU, 72, 457.763671875, 960},
		// ram 2063722 MB
		{"vultr:ewr:vbm-112c-2048gb-8-h100-gpu:on_demand", "35.6", "25276", model.ResourceClass_RESOURCE_CLASS_GPU, 224, 1921.9908863306046, 1920},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r := o.GetPrice(), o.GetResources()

		if p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || o.GetClass() != c.class || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	// type is the plan family on /plans and the disk type on /plans-metal.
	vc2, metal := byID["vultr:ewr:vc2-1c-1gb:on_demand"].GetAttrs(), byID["vultr:ewr:vbm-4c-32gb:on_demand"].GetAttrs()

	if _, has := vc2["disk_type"]; vc2["plan_type"] != "vc2" || has {
		t.Errorf("cloud plan attrs: %v", vc2)
	}

	if _, has := metal["plan_type"]; metal["disk_type"] != "SSD" || metal["bare_metal"] != "true" || has {
		t.Errorf("bare metal attrs: %v", metal)
	}

	// The vdm plans' GPUs come from pricingPageGPUs; the others from the API.
	gpus := map[string]*model.Gpu{"vbm-72c-480gb-gh200-gpu": {Model: "GH200", Count: 1, VramGb: 96}, "vbm-112c-2048gb-8-h100-gpu": {Model: "H100", Count: 8, VramGb: 80}, "vcg-a16-6c-60g-16vram": {Model: "A16", Count: 1, VramGb: 16}, "vcg-a100-12c-120g-80vram": {Model: "A100", Count: 1, VramGb: 80}}

	for sku, want := range gpus {
		o := byID["vultr:ewr:"+sku+":on_demand"]
		g := o.GetResources().GetGpu()

		if o.GetClass() != model.ResourceClass_RESOURCE_CLASS_GPU || g.GetModel() != want.GetModel() || g.GetCount() != want.GetCount() || g.GetVramGb() != want.GetVramGb() || g.GetFraction() != 0 {
			t.Errorf("%s gpu: got %v", sku, g)
		}
	}

	// The free plan and plans not deployed on demand produce no records.
	dropped := map[string]bool{"vc2-1c-0.5gb-free": true, "vbm-112c-2048gb-8-a100-gpu": true}

	for _, o := range byID {
		if dropped[o.GetSku()] {
			t.Errorf("dropped plan emitted: %s", o.GetId())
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
	empty := `{"plans": [], "plans_metal": [], "meta": {"total": 0, "links": {"next": "", "prev": ""}}}`
	// Fifty plans in 50 locations each resolve to enough records; only the plan count is implausible.
	few, mErr := json.Marshal(map[string]any{"plans": fakePlans(50, 0, 50)})

	if mErr != nil {
		t.Fatal(mErr)
	}

	cases := map[string]map[string]string{"plans empty": {plansURL: empty}, "too few plans": {plansURL: string(few)}, "bare metal plans empty": {metalURL: empty}}

	for name, bodies := range cases {
		_, cErr := New(override(t, bodies)).Collect(context.Background())

		if cErr == nil || cErr.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, cErr)
		}
	}
}

// TestCursorPagination follows meta.links.next until it is empty.
func TestCursorPagination(t *testing.T) {
	client := override(t, map[string]string{
		plansURL: `{"plans": [{"id": "a"}], "meta": {"links": {"next": "c2"}}}`,
		baseURL + "/plans?cursor=c2&per_page=500": `{"plans": [{"id": "b"}], "meta": {"links": {"next": ""}}}`,
	})
	got, fErr := fetchAll(context.Background(), client, "/plans", false)

	if fErr != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("got %v %v", got, fErr)
	}
}

// endless answers every request with one plan and a new next cursor.
type endless struct {
	calls int
}

func (e *endless) RoundTrip(req *http.Request) (*http.Response, error) {
	e.calls++
	body := `{"plans": [{"id": "p"}], "meta": {"links": {"next": "c` + strconv.Itoa(e.calls) + `"}}}`

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// TestCursorPaginationLimit stops a cursor that never ends after maxPages pages with parse_error.
func TestCursorPaginationLimit(t *testing.T) {
	rt := &endless{}
	client := collector.NewHTTPClient(collector.WithTransport(rt), collector.WithRateLimit(1e6))
	got, fErr := fetchAll(context.Background(), client, "/plans", false)

	if got != nil || fErr == nil || fErr.Error() != collector.ClassParse || rt.calls != maxPages {
		t.Fatalf("got %d plans, %v after %d requests", len(got), fErr, rt.calls)
	}
}
