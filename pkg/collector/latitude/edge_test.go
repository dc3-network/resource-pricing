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
	"encoding/json"
	"strconv"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func num(s string) *json.Number {
	n := json.Number(s)

	return &n
}

func float(f float64) *float64 {
	return &f
}

// metal is a single-CPU AMD plan's specs without GPUs.
func metal() specs {
	return specs{CPU: cpu{Type: "AMD 4244P", Cores: 6, Count: 1}, Memory: memory{Total: 48}, Drives: []drive{{Count: 2, Size: "960GB", Type: "NVME"}}}
}

// fakePlans returns n plans and bad plans that do not resolve (no memory), each offered in sites locations of one region.
func fakePlans(n, bad, sites int) []plan {
	locations := make([]string, sites)

	for i := range locations {
		locations[i] = "S" + strconv.Itoa(i)
	}

	out := make([]plan, 0, n+bad)

	for i := range n + bad {
		r := region{Name: "United States", Pricing: map[string]price{currency: {Hour: num("0.81"), Month: num("296")}}}
		r.Locations.Available = locations
		p := plan{ID: "plan_" + strconv.Itoa(i), Attributes: attributes{Slug: "p" + strconv.Itoa(i), Name: "p." + strconv.Itoa(i), Specs: metal(), Regions: []region{r}}}

		if i >= n {
			p.Attributes.Specs.Memory.Total = 0
		}

		out = append(out, p)
	}

	return out
}

func TestPayload(t *testing.T) {
	p, pErr := payload(rscPage(map[string]any{"plansData": map[string]any{"servers": []any{}}}))

	if pErr != nil || p != `1a:["$","$L2b",null,{"plansData":{"servers":[]}}]`+"\n" {
		t.Fatalf("got %q %v", p, pErr)
	}

	if _, err := payload([]byte(`<script>self.__next_f.push([1,"x"y])</script>`)); err == nil || err.Error() != collector.ClassDecode {
		t.Fatalf("bad chunk: %v", err)
	}
}

func TestToPrice(t *testing.T) {
	// The monthly price is a commitment at half the hourly price, never a cap.
	p, pErr := toPrice(price{Hour: num("0.81"), Month: num("296")})

	if pErr != nil || p.GetAmount() != "0.81" || p.GetMonthlyCap() != "" || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" {
		t.Fatalf("got %v %v", p, pErr)
	}

	if p, pErr := toPrice(price{Month: num("296")}); p != nil || pErr != nil {
		t.Fatalf("null hourly: %v %v", p, pErr)
	}

	if _, err := toPrice(price{Hour: num("x")}); err == nil || err.Error() != collector.ClassParse {
		t.Fatalf("bad amount: %v", err)
	}
}

func TestDriveGB(t *testing.T) {
	cases := map[string]float64{"960GB": 960, "3.8TB": 3800, "1.9 TB": 1900, "480": 480, "2TiB": 2199.023255552, " 500 GiB ": 536.870912}

	for in, want := range cases {
		if got, gErr := driveGB(in); gErr != nil || got != want {
			t.Errorf("%q: got %v %v", in, got, gErr)
		}
	}

	for _, in := range []string{"", "3.8 PB", "large", "1.2.3TB"} {
		if _, err := driveGB(in); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%q: %v", in, err)
		}
	}
}

// TestCores corrects a CPU type's total cores to its cores per processor, and only while the stated figures match.
func TestCores(t *testing.T) {
	cases := []struct {
		in   cpu
		want float64
	}{
		{cpu{Type: "AMD 9355", Cores: 64, Count: 2}, 32},
		{cpu{Type: "AMD 9355", Cores: 32, Count: 2}, 32},
		{cpu{Type: "AMD 9355", Cores: 32, Count: 1}, 32},
		{cpu{Type: "AMD Epyc 9555", Cores: 64, Count: 2}, 64},
	}

	for _, c := range cases {
		if got := cores(c.in); got != c.want {
			t.Errorf("%v: got %v, want %v", c.in, got, c.want)
		}
	}
}

func TestResources(t *testing.T) {
	// Six cores at two threads each; memory and drives in GB.
	r, class, rErr := resources(metal())

	if rErr != nil || class != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || r.GetVcpu() != 12 || r.GetMemoryGib() != 44.70348358154297 || r.GetStorageGb() != 1920 || r.GetGpu() != nil {
		t.Fatalf("metal: %v %v %v", r, class, rErr)
	}

	gpuSpecs := metal()
	gpuSpecs.CPU.Count = 2
	gpuSpecs.GPU = gpu{Count: 8, Type: "NVIDIA HGX B300", VRAMPerGPU: float(288)}
	g, gClass, _ := resources(gpuSpecs)

	if gClass != model.ResourceClass_RESOURCE_CLASS_GPU || g.GetVcpu() != 24 || g.GetGpu().GetModel() != "B300" || g.GetGpu().GetCount() != 8 || g.GetGpu().GetVramGb() != 288 {
		t.Fatalf("gpu: %v %v", g, gClass)
	}

	// Without vramPerGpu the GPU is published without memory.
	gpuSpecs.GPU.VRAMPerGPU = nil

	if g, _, _ := resources(gpuSpecs); g.GetGpu().GetVramGb() != 0 || g.GetGpu().GetCount() != 8 {
		t.Fatalf("gpu without memory: %v", g)
	}

	dropped := map[string]func(s *specs){
		"intel cpu":        func(s *specs) { s.CPU.Type = "Xeon E-2276G" },
		"no cores":         func(s *specs) { s.CPU.Cores = 0 },
		"no memory":        func(s *specs) { s.Memory.Total = 0 },
		"unknown gpu":      func(s *specs) { s.GPU = gpu{Count: 1, Type: "NVIDIA"} },
		"partial gpu":      func(s *specs) { s.GPU = gpu{Count: 0.5, Type: "NVIDIA H100"} },
		"gpu without type": func(s *specs) { s.GPU = gpu{Count: 2} },
	}

	for name, change := range dropped {
		s := metal()
		change(&s)

		if r, _, rErr := resources(s); r != nil || rErr != nil {
			t.Errorf("%s: %v %v", name, r, rErr)
		}
	}

	bad := metal()
	bad.Drives = append(bad.Drives, drive{Count: 1, Size: "4 PB"})

	if _, _, err := resources(bad); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("bad drive: %v", err)
	}
}

// TestOffers emits one record per available location of each priced region, lowercased, and skips unpriced regions.
func TestOffers(t *testing.T) {
	ps := fakePlans(20, 0, 30)
	unpriced := region{Name: "United Kingdom", Pricing: map[string]price{currency: {}, "BRL": {Hour: num("5")}}}
	unpriced.Locations.Available = []string{"LON"}
	ps[0].Attributes.Regions = append(ps[0].Attributes.Regions, unpriced)
	res, oErr := offers(ps)

	if oErr != nil || len(res.Offers) != 600 {
		t.Fatalf("got %v", oErr)
	}

	o := res.Offers[0]

	if o.GetId() != "latitude:s0:p0:on_demand" || o.GetRegion() != "s0" || o.GetSku() != "p0" || o.GetAttrs()["country"] != "United States" || o.GetAttrs()["cpu_cores"] != "6" {
		t.Fatalf("got %v", o)
	}
}

// TestOffersFormatChecks fails with format_changed when too few records, locations or plans resolve, or a location slug is
// malformed or listed twice.
func TestOffersFormatChecks(t *testing.T) {
	badSite := fakePlans(20, 0, 30)
	badSite[3].Attributes.Regions[0].Locations.Available = []string{"ash-2"}
	twice := fakePlans(20, 0, 30)
	twice[3].Attributes.Regions = append(twice[3].Attributes.Regions, twice[3].Attributes.Regions[0])

	cases := map[string][]plan{
		"too few offers":     fakePlans(8, 0, 16),
		"too few sites":      fakePlans(20, 0, 10),
		"coverage under 90%": fakePlans(20, 3, 30),
		"malformed site":     badSite,
		"site listed twice":  twice,
	}

	if _, err := offers(fakePlans(20, 2, 30)); err != nil {
		t.Fatalf("baseline: %v", err)
	}

	for name, ps := range cases {
		if _, err := offers(ps); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}
