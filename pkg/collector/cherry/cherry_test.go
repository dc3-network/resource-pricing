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

package cherry

import (
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/cherry"

// override writes a fixture for the plans URL into a directory that replay reads before the recorded ones.
func override(t *testing.T, body string) *collector.HTTPClient {
	t.Helper()

	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, plansURL, nil)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	return collector.NewReplayClient(dir, fixtures)
}

// TestCollectFixtures parses the recorded API response in testdata/cherry without touching the network.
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

		if o.GetRegion() == collector.Global {
			t.Fatalf("%s: region %s", o.GetId(), o.GetRegion())
		}

		if p := o.GetPrice(); p.GetCurrency() != currency || p.GetMonthlyCap() != "" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND {
			t.Fatalf("%s: price %v", o.GetId(), p)
		}

		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			continue
		}

		if r := o.GetResources(); r.GetVcpu() <= 0 || r.GetMemoryGib() <= 0 || o.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR {
			t.Fatalf("%s: resources %v price %v", o.GetId(), r, o.GetPrice())
		}
	}

	// Today: 288 instances, Elastic Block Storage in one region, and egress and a floating IP in each of 7.
	if len(byID) < minOffers+10 || len(byID) > 1000 {
		t.Fatalf("%d offers", len(byID))
	}

	components := []struct {
		id, amount string
		part       model.Component
		class      model.ResourceClass
		unit       model.PriceUnit
		attrs      map[string]string
	}{
		// €0.066 per GB-month is 0.070866960384 per GiB-month, over 728 hours, rounded once to 12 places
		{"cherry:lt-siauliai:elastic-block-storage:on_demand:storage_gib", "0.000097344726", model.Component_COMPONENT_STORAGE_GIB, model.ResourceClass_RESOURCE_CLASS_BAREMETAL, model.PriceUnit_PRICE_UNIT_HOUR, map[string]string{"storage_type": "block", "stated_price": "0.066", "stated_unit": "GB-month"}},
		// €0.50 per TB, per GiB exactly; Singapore and Tokyo at the Asia-Pacific €1.69 per TB
		{"cherry:de-frankfurt:internet:on_demand:egress_gib", "0.000536870912", model.Component_COMPONENT_EGRESS_GIB, model.ResourceClass_RESOURCE_CLASS_VM, model.PriceUnit_PRICE_UNIT_GIB, map[string]string{"stated_price": "0.50", "stated_unit": "TB", "free_allowance": "included with each plan"}},
		{"cherry:sg-singapore:internet:on_demand:egress_gib", "0.00181462368256", model.Component_COMPONENT_EGRESS_GIB, model.ResourceClass_RESOURCE_CLASS_VM, model.PriceUnit_PRICE_UNIT_GIB, map[string]string{"stated_price": "1.69", "stated_unit": "TB", "free_allowance": "included with each plan"}},
		{"cherry:jp-tokyo:internet:on_demand:egress_gib", "0.00181462368256", model.Component_COMPONENT_EGRESS_GIB, model.ResourceClass_RESOURCE_CLASS_VM, model.PriceUnit_PRICE_UNIT_GIB, map[string]string{"stated_price": "1.69", "stated_unit": "TB", "free_allowance": "included with each plan"}},
		// stated per hour, published as stated
		{"cherry:se-stockholm:floating-ip:on_demand:ipv4", "0.003", model.Component_COMPONENT_IPV4, model.ResourceClass_RESOURCE_CLASS_VM, model.PriceUnit_PRICE_UNIT_HOUR, map[string]string{}},
	}

	for _, c := range components {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || p.GetUnit() != c.unit || o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.part || o.GetClass() != c.class || o.GetResources() != nil || !maps.Equal(o.GetAttrs(), c.attrs) {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	// Elastic Block Storage is sold in Lithuania only.
	if byID["cherry:nl-amsterdam:elastic-block-storage:on_demand:storage_gib"] != nil {
		t.Error("elastic block storage outside lt-siauliai")
	}

	for _, code := range []string{"de-frankfurt", "jp-tokyo", "lt-siauliai", "nl-amsterdam", "se-stockholm", "sg-singapore", "us-chicago"} {
		if !regions[code] {
			t.Errorf("missing region %s", code)
		}
	}

	cases := []struct {
		id, amount            string
		class                 model.ResourceClass
		vcpu, memory, storage float64
	}{
		// memory "total": 1, "unit": "GB": 0.931322574615478515625 GiB
		{"cherry:lt-siauliai:B2-1-1gb-20s-shared:on_demand", "0.015", model.ResourceClass_RESOURCE_CLASS_VM, 1, 0.9313225746154785, 20},
		// vCPUs are threads: 2 cores, 4 threads ("4 vCores")
		{"cherry:lt-siauliai:B1-4-4gb-80s-shared:on_demand", "0.05", model.ResourceClass_RESOURCE_CLASS_VM, 4, 3.725290298461914, 80},
		{"cherry:us-chicago:G1-4-16gb-100nv-ded:on_demand", "0.084", model.ResourceClass_RESOURCE_CLASS_VM, 4, 14.901161193847656, 100},
		// a disk in TB
		{"cherry:lt-siauliai:S1-1-4gb-1000hdd-shared:on_demand", "0.05", model.ResourceClass_RESOURCE_CLASS_VM, 1, 3.725290298461914, 1000},
		{"cherry:lt-siauliai:G1-1-6gb-25nv-arm64-ded:on_demand", "0.033", model.ResourceClass_RESOURCE_CLASS_VM, 1, 5.587935447692871, 25},
		// bare metal: 128 cores, 256 threads; 2 x 4 TB
		{"cherry:us-chicago:amd-epyc-9754:on_demand", "1.882", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 256, 1072.8836059570312, 8000},
		// two disk groups: 2 x 500 GB NVMe and 1 x 2 TB SSD
		{"cherry:nl-amsterdam:2x-amd-epyc-7443:on_demand", "0.632", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 96, 238.4185791015625, 3000},
		// the slug as Cherry Servers spells it, with an upper case letter
		{"cherry:de-frankfurt:amd-epyc-9474F:on_demand", "1.539", model.ResourceClass_RESOURCE_CLASS_BAREMETAL, 96, 357.62786865234375, 2000},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r := o.GetPrice(), o.GetResources()

		if p.GetAmount() != c.amount || o.GetClass() != c.class || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage || r.GetGpu() != nil {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	vps, metal := byID["cherry:lt-siauliai:B2-1-1gb-20s-shared:on_demand"].GetAttrs(), byID["cherry:us-chicago:amd-epyc-9754:on_demand"].GetAttrs()

	if _, has := vps["cpu_model"]; vps["plan_type"] != "vps" || vps["category"] != "Shared resources" || has {
		t.Errorf("vps attrs: %v", vps)
	}

	if metal["plan_type"] != "baremetal" || metal["cpu_model"] != "AMD EPYC 9754P" || metal["cpu_cores"] != "128" {
		t.Errorf("bare metal attrs: %v", metal)
	}

	// A plan is published only in the regions it lists.
	if byID["cherry:us-chicago:amd-epyc-9274f:on_demand"] != nil || byID["cherry:de-frankfurt:amd-epyc-9274f:on_demand"] == nil {
		t.Error("amd-epyc-9274f is listed in de-frankfurt only")
	}
}

// TestHTTPErrorClass fails with a publishable class when the endpoint is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}

// TestFormatChecks fails the source with format_changed when the listing comes back empty, and with decode_error when it
// is not a list of plans.
func TestFormatChecks(t *testing.T) {
	if _, cErr := New(override(t, `[]`)).Collect(context.Background()); cErr == nil || cErr.Error() != collector.ClassFormat {
		t.Errorf("empty: %v", cErr)
	}

	if _, cErr := New(override(t, `{"plans": []}`)).Collect(context.Background()); cErr == nil || cErr.Error() != collector.ClassDecode {
		t.Errorf("object: %v", cErr)
	}
}
