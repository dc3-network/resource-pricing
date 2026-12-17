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
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

// rscPage builds a pricing page whose payload passes data to a component, after a bootstrap push and a split chunk.
func rscPage(data any) []byte {
	props, _ := json.Marshal(map[string]any{"data": data})
	row := `18:["$","$L2b",null,` + string(props) + "]\n"
	half := len(row) / 2
	first, _ := json.Marshal([]any{1, row[:half]})
	second, _ := json.Marshal([]any{1, row[half:]})

	return []byte(`<html><body><script>self.__next_f.push([0])</script><script>self.__next_f.push(` + string(first) + `)</script><p>x</p><script>self.__next_f.push(` + string(second) + ")</script></body></html>")
}

// recordedData returns the data prop of a recorded pricing page.
func recordedData(t *testing.T, rawURL string, key string) map[string]json.RawMessage {
	t.Helper()

	p, pErr := payload(readFixture(t, rawURL))

	if pErr != nil {
		t.Fatal(pErr)
	}

	data, dErr := pageData(p, key)

	if dErr != nil {
		t.Fatal(dErr)
	}

	return data
}

func TestPayload(t *testing.T) {
	p, pErr := payload(rscPage(map[string]any{"plans": []any{}}))

	if pErr != nil || p != `18:["$","$L2b",null,{"data":{"plans":[]}}]`+"\n" {
		t.Fatalf("got %q %v", p, pErr)
	}

	if _, err := payload([]byte(`<script>self.__next_f.push([1,"x"y])</script>`)); err == nil || err.Error() != collector.ClassDecode {
		t.Fatalf("bad chunk: %v", err)
	}

	if p, _ := payload([]byte("<html>no payload</html>")); p != "" {
		t.Fatalf("got %q", p)
	}
}

func TestPageData(t *testing.T) {
	p := `0:{"data":"not an object"}` + "\n" + `1:{"data":{"other":1}}` + "\n" + `2:["$","x",null,{"data":{"plans":[],"spot":[]}}]`
	data, dErr := pageData(p, "plans", "spot")

	if dErr != nil || len(data) != 2 {
		t.Fatalf("got %v %v", data, dErr)
	}

	for _, keys := range [][]string{{"plans", "missing"}, {}} {
		if _, err := pageData(p, keys...); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%v: %v", keys, err)
		}
	}
}

func TestToPrice(t *testing.T) {
	cases := []struct {
		hourly, monthly, amount, monthlyCap string
	}{
		// classic droplets: 672 hours, a cap
		{"0.00893", "6", "0.00893", "6"},
		// v5 and GPU droplets: 744 hours, not a cap
		{"0.07628", "56.75", "0.07628", ""},
		{"4.41", "3281.04", "4.41", ""},
		{"1.5E-2", "", "0.015", ""},
		{"0.1", "0", "0.1", ""},
	}

	for _, c := range cases {
		p, pErr := toPrice(pagePrice{Hourly: json.Number(c.hourly), Monthly: json.Number(c.monthly)})

		if pErr != nil || p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" {
			t.Errorf("%v: got %v %v", c, p, pErr)
		}
	}

	if p, pErr := toPrice(pagePrice{Hourly: "0", Monthly: "6"}); p != nil || pErr != nil {
		t.Errorf("zero hourly: %v %v", p, pErr)
	}

	for _, bad := range []pagePrice{{Hourly: "x"}, {Hourly: "1", Monthly: "1/2"}} {
		if _, err := toPrice(bad); err == nil || err.Error() != collector.ClassParse {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

func basicPlan() plan {
	return plan{size: size{Slug: "s-1vcpu-1gb", Memory: "1", CPUs: "1", Disk: disk{Boot: "25"}, Price: pagePrice{Hourly: "0.00893", Monthly: "6", TransferQuota: "1000"}}, category: "basic", cpuOption: regular}
}

func gpuPlan() plan {
	return plan{size: size{Slug: "gpu-h100x8-640gb", Memory: "1920", CPUs: "160", Disk: disk{Boot: "2046"}, GPU: &gpuSpec{Variant: "8", Memory: "640"}, Description: "NVIDIA HGX H100×8", Price: pagePrice{Hourly: "35.28", Monthly: "26248.32"}}, category: gpuClass}
}

func TestPageOfferDropsIncompleteSizes(t *testing.T) {
	edit := func(p plan, f func(*plan)) plan {
		f(&p)

		return p
	}
	dropped := map[string]plan{
		"no slug":           edit(basicPlan(), func(p *plan) { p.Slug = "" }),
		"slug with a colon": edit(basicPlan(), func(p *plan) { p.Slug = "s:1" }),
		"slug with a space": edit(basicPlan(), func(p *plan) { p.Slug = "s 1" }),
		"no vcpu":           edit(basicPlan(), func(p *plan) { p.CPUs = "" }),
		"zero memory":       edit(basicPlan(), func(p *plan) { p.Memory = "0" }),
		"no hourly price":   edit(basicPlan(), func(p *plan) { p.Price.Hourly = "" }),
		"zero hourly price": edit(basicPlan(), func(p *plan) { p.Price.Hourly = "0" }),
		"gpu without gpu":   edit(gpuPlan(), func(p *plan) { p.GPU = nil }),
		"gpu without model": edit(gpuPlan(), func(p *plan) { p.Description = "NVIDIA" }),
		"gpu partial count": edit(gpuPlan(), func(p *plan) { p.GPU.Variant = "0.5" }),
		"gpu zero count":    edit(gpuPlan(), func(p *plan) { p.GPU.Variant = "0" }),
	}

	for name, p := range dropped {
		if o, oErr := pageOffer(p); o != nil || oErr != nil {
			t.Errorf("%s: kept (%v, %v)", name, o, oErr)
		}
	}
}

func TestPageOfferGPU(t *testing.T) {
	one := gpuPlan()
	one.GPU = &gpuSpec{Memory: "80"}
	o, oErr := pageOffer(one)

	if oErr != nil || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_GPU || !proto.Equal(o.GetResources().GetGpu(), &model.Gpu{Model: "H100", Count: 1, VramGib: 80}) || o.GetPrice().GetMonthlyCap() != "" || o.GetAttrs()[attrPriceSource] != fromPage {
		t.Fatalf("got %v %v", o, oErr)
	}

	api := basicPlan()
	api.API = true
	o, _ = pageOffer(api)

	if o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || o.GetAttrs()["api_only"] != "true" || o.GetResources().GetGpu() != nil {
		t.Fatalf("got %v", o)
	}
}

func TestDropletPlansReadsEveryCategory(t *testing.T) {
	plans, pErr := dropletPlans(readFixture(t, dropletsURL))

	if pErr != nil || len(plans) != 292 {
		t.Fatalf("%d plans, %v", len(plans), pErr)
	}

	seen := map[string]bool{}

	for _, p := range plans {
		seen[p.category+"/"+p.cpuOption] = true
	}

	for _, key := range []string{"basic/regular", "basic/premiumIntel", "basic/premiumAMD", "generalPurpose/regular", "generalPurpose/premiumIntel", "cpuOptimized/premiumIntel", "memoryOptimized/regular", "storageOptimized/premiumIntel", "v5/"} {
		if !seen[key] {
			t.Errorf("no %s plans", key)
		}
	}
}

// TestPageFormatChecks fails with format_changed when a pricing page's payload no longer has the shape it has today.
func TestPageFormatChecks(t *testing.T) {
	droplets, gpus := recordedData(t, dropletsURL, "basic"), recordedData(t, gpuDropletsURL, gpuPlans)
	without := func(data map[string]json.RawMessage, key string, value string) map[string]json.RawMessage {
		c := map[string]json.RawMessage{}

		for k, v := range data {
			c[k] = v
		}

		if value == "" {
			delete(c, key)
		} else {
			c[key] = json.RawMessage(value)
		}

		return c
	}
	pages := map[string]struct {
		parse func([]byte) ([]plan, error)
		page  []byte
	}{
		"droplets page without a category": {dropletPlans, rscPage(without(droplets, "storageOptimized", ""))},
		"category of another shape":        {dropletPlans, rscPage(without(droplets, "v5", `{"shared": {"cpu": 1}}`))},
		"droplets page without data":       {dropletPlans, []byte("<html></html>")},
		"gpu page without plans":           {gpuDropletPlans, rscPage(without(gpus, gpuPlans, ""))},
		"gpu plans of another shape":       {gpuDropletPlans, rscPage(without(gpus, gpuPlans, `{"h100": {}}`))},
	}

	for name, c := range pages {
		if _, err := c.parse(c.page); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestTrimPricingPage keeps only a pricing page's payload scripts, which parse to the same plans.
func TestTrimPricingPage(t *testing.T) {
	c := &Collector{}
	req, _ := http.NewRequest(http.MethodGet, gpuDropletsURL, nil)
	page := rscPage(map[string]any{"plans": []any{map[string]any{"slug": "gpu-x", "cpus": 1}}})
	raw := append([]byte(`<html><head><style>.a{}</style></head><body><div class="pricing">table</div>`), page...)
	trimmed, tErr := c.TrimFixture(req, raw)

	if tErr != nil || strings.Contains(string(trimmed), "pricing") || strings.Contains(string(trimmed), "<style>") {
		t.Fatalf("pricing page: %s %v", trimmed, tErr)
	}

	before, _ := gpuDropletPlans(raw)
	after, _ := gpuDropletPlans(trimmed)

	if len(before) != 1 || !slices.EqualFunc(before, after, func(a plan, b plan) bool { return a.Slug == b.Slug && a.CPUs == b.CPUs }) {
		t.Fatalf("pricing page plans: %v, %v", before, after)
	}

	for _, u := range []string{dropletsURL, gpuDropletsURL} {
		r, _ := http.NewRequest(http.MethodGet, u, nil)
		recorded := readFixture(t, u)

		if again, err := c.TrimFixture(r, recorded); err != nil || string(again) != string(recorded) {
			t.Errorf("%s: trimmed again: %v", u, err)
		}
	}
}
