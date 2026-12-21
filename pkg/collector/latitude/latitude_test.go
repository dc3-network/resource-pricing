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

package latitude

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	fixtures    = "../../../testdata/latitude"
	pricingFile = fixtures + "/www.latitude.sh_pricing.json"
)

// override writes a pricing page into a directory that replay reads before the recorded fixtures.
func override(t *testing.T, page []byte) *collector.HTTPClient {
	t.Helper()

	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, pricingURL, nil)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), page, 0o644); err != nil {
		t.Fatal(err)
	}

	return collector.NewReplayClient(dir, fixtures)
}

// rscPage builds a pricing page whose payload passes props to a component, after a bootstrap push and a split chunk.
func rscPage(props any) []byte {
	b, _ := json.Marshal(props)
	row := `1a:["$","$L2b",null,` + string(b) + "]\n"
	half := len(row) / 2
	first, _ := json.Marshal([]any{1, row[:half]})
	second, _ := json.Marshal([]any{1, row[half:]})

	return []byte(`<html><body><script>self.__next_f.push([0])</script><script>self.__next_f.push(` + string(first) + `)</script><p>x</p><script>self.__next_f.push(` + string(second) + ")</script></body></html>")
}

// TestCollectFixtures parses the recorded pricing page in testdata/latitude without touching the network.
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

		if o.GetRegion() == collector.Global || o.GetPrice().GetMonthlyCap() != "" {
			t.Fatalf("%s: region %s price %v", o.GetId(), o.GetRegion(), o.GetPrice())
		}

		if r := o.GetResources(); o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE && (r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0) {
			t.Fatalf("%s: resources %v", o.GetId(), r)
		}
	}

	// Today: 261 instances, block storage in 5 locations, and egress and two IPv4 products in 26 (Elastic IP in 25).
	if len(byID) < minOffers+50 || len(byID) > 1000 {
		t.Fatalf("%d offers", len(byID))
	}

	components := []struct {
		id, amount string
		part       model.Component
		unit       model.PriceUnit
		attrs      map[string]string
	}{
		// $0.08 per GB-month is 0.08589934592 per GiB-month, over 728 hours, rounded once to 12 places
		{"latitude:nyc:volume-high-performance:on_demand:storage_gib", "0.000117993607", model.Component_COMPONENT_STORAGE_GIB, model.PriceUnit_PRICE_UNIT_HOUR, map[string]string{"storage_type": "block", "stated_price": "0.08", "stated_unit": "GB-month", "country": "United States"}},
		{"latitude:tyo4:volume-high-performance:on_demand:storage_gib", "0.000117993607", model.Component_COMPONENT_STORAGE_GIB, model.PriceUnit_PRICE_UNIT_HOUR, map[string]string{"storage_type": "block", "stated_price": "0.08", "stated_unit": "GB-month", "country": "Japan"}},
		// the overage per GB, per GiB exactly, in every location
		{"latitude:sao:internet:on_demand:egress_gib", "0.01073741824", model.Component_COMPONENT_EGRESS_GIB, model.PriceUnit_PRICE_UNIT_GIB, map[string]string{"stated_price": "0.01", "stated_unit": "GB", "free_allowance": "20TB per server per month", "price_scope": "global"}},
		// $4 a month over 728 hours, rounded half up
		{"latitude:fra:additional-ip:on_demand:ipv4", "0.005494505495", model.Component_COMPONENT_IPV4, model.PriceUnit_PRICE_UNIT_HOUR, map[string]string{"stated_price": "4", "stated_unit": "month", "price_scope": "global"}},
		{"latitude:sao2:elastic-ip:on_demand:ipv4", "0.005494505495", model.Component_COMPONENT_IPV4, model.PriceUnit_PRICE_UNIT_HOUR, map[string]string{"stated_price": "4", "stated_unit": "month", "price_scope": "global"}},
	}

	for _, c := range components {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || p.GetUnit() != c.unit || p.GetCurrency() != "USD" || o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.part || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || o.GetResources() != nil || !maps.Equal(o.GetAttrs(), c.attrs) {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	// The Elastic IPs docs exclude São Paulo (SAO); block storage is sold only where a volume plan lists it.
	for _, id := range []string{"latitude:sao:elastic-ip:on_demand:ipv4", "latitude:ash:volume-high-performance:on_demand:storage_gib", "latitude:ams:management-ip:on_demand:ipv4"} {
		if byID[id] != nil {
			t.Errorf("unexpected %s", id)
		}
	}

	cases := []struct {
		id, amount            string
		class                 model.ResourceClass
		vcpu, memory, storage float64
	}{
		// 6 cores, 12 threads; memory 48 GB is 44.70348358154297 GiB; 2 x 960GB
		{"latitude:chi:m4-metal-small:on_demand", "0.81", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 12, 44.70348358154297, 1920},
		// the same plan in another country's region, at its price
		{"latitude:sgp:m4-metal-small:on_demand", "0.96", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 12, 44.70348358154297, 1920},
		// out of stock in every Canadian location, still listed: 2 x "480" (GB) + 2 x "1.9 TB"
		{"latitude:tor:f4-metal-medium:on_demand", "1.52", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 32, 119.20928955078125, 4760},
		// two CPUs of 64 cores; 1536 GB; 2 x 960GB + 4 x 7.6TB
		{"latitude:ash:g4-b300-large:on_demand", "128", model.ResourceClass_RESOURCE_CLASS_GPU, 256, 1430.511474609375, 32320},
		{"latitude:dal:g3-h100-small:on_demand", "3.37", model.ResourceClass_RESOURCE_CLASS_GPU, 32, 178.81393432617188, 7600},
		{"latitude:ams:g4-rtx6kpro-large:on_demand", "48", model.ResourceClass_RESOURCE_CLASS_GPU, 256, 1430.511474609375, 15200},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r := o.GetPrice(), o.GetResources()

		if p.GetAmount() != c.amount || o.GetClass() != c.class || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	gpus := map[string]*model.Gpu{"g4-b300-large": {Model: "B300", Count: 8, VramGb: 288}, "g3-h100-small": {Model: "H100", Count: 1, VramGb: 80}, "g4-rtx6kpro-large": {Model: "RTX PRO 6000", Count: 8, VramGb: 96}}

	for sku, want := range gpus {
		g := byID["latitude:ash:"+sku+":on_demand"].GetResources().GetGpu()

		if g.GetModel() != want.GetModel() || g.GetCount() != want.GetCount() || g.GetVramGb() != want.GetVramGb() {
			t.Errorf("%s gpu: got %v", sku, g)
		}
	}

	attrs := byID["latitude:ash:g4-b300-large:on_demand"].GetAttrs()

	if attrs["bare_metal"] != "true" || attrs["plan_name"] != "g4.b300.large" || attrs["country"] != "United States" || attrs["cpu_model"] != "AMD Epyc 9555" || attrs["cpu_count"] != "2" || attrs["cpu_cores"] != "128" {
		t.Errorf("attrs: %v", attrs)
	}

	// The United Kingdom has no price for the RTX PRO 6000 plan, and virtual machine plans list no locations.
	for _, o := range byID {
		if o.GetId() == "latitude:lon:g4-rtx6kpro-large:on_demand" || o.GetSku() == "vm-small" {
			t.Errorf("unpriced offer emitted: %s", o.GetId())
		}
	}
}

// TestHTTPErrorClass fails with a publishable class when the page is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}

// TestFormatChecks fails the source with format_changed when the page no longer carries plans in the expected shape.
func TestFormatChecks(t *testing.T) {
	cases := map[string][]byte{
		"no payload":       []byte("<html>no payload</html>"),
		"no plans prop":    rscPage(map[string]any{"pricing": map[string]any{"servers": fakePlans(20, 0, 30)}}),
		"plans not a list": rscPage(map[string]any{"plansData": map[string]any{"servers": "none"}}),
		"too few plans":    rscPage(map[string]any{"plansData": map[string]any{"servers": fakePlans(5, 0, 30)}}),
	}

	for name, page := range cases {
		_, cErr := New(override(t, page)).Collect(context.Background())

		if cErr == nil || cErr.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, cErr)
		}
	}

	// A page of plausible plans in the same shape collects.
	// The recorded component pages add block storage in 5 locations and egress and two IPv4 products in each of the 30.
	if res, cErr := New(override(t, rscPage(map[string]any{"plansData": map[string]any{"servers": fakePlans(20, 0, 30)}}))).Collect(context.Background()); cErr != nil || len(res.Offers) != 600+5+3*30 {
		t.Fatalf("baseline: %v", cErr)
	}
}

// TestTrimFixture keeps the payload scripts the collector reads, so the recorded page trims to itself, and leaves the other
// pages whole.
func TestTrimFixture(t *testing.T) {
	b, rErr := os.ReadFile(pricingFile)

	if rErr != nil {
		t.Fatal(rErr)
	}

	req, _ := http.NewRequest(http.MethodGet, pricingURL, nil)
	trimmed, tErr := (&Collector{}).TrimFixture(req, b)

	if tErr != nil || !bytes.Equal(trimmed, b) {
		t.Fatalf("trimmed fixture changed: %v", tErr)
	}

	storage, _ := http.NewRequest(http.MethodGet, storageURL, nil)

	if kept, kErr := (&Collector{}).TrimFixture(storage, []byte("<table></table>")); kErr != nil || string(kept) != "<table></table>" {
		t.Fatalf("storage page: %q %v", kept, kErr)
	}
}
