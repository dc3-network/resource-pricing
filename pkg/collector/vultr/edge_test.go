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

func TestToPrice(t *testing.T) {
	capped, _ := toPrice(price{Hourly: num("0.0070"), Monthly: num("5")})
	monthlyOnly, monthlyErr := toPrice(price{Hourly: num("0"), Monthly: num("20.0")})
	free, freeErr := toPrice(price{Hourly: num("0"), Monthly: num("0")})
	none, noneErr := toPrice(price{})
	_, badErr := toPrice(price{Hourly: num("1/2")})

	switch {
	case capped.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || capped.GetAmount() != "0.007" || capped.GetMonthlyCap() != "5":
		t.Fatalf("capped: %v", capped)
	case monthlyOnly != nil || monthlyErr != nil:
		t.Fatalf("monthly only: %v", monthlyOnly)
	case free != nil || freeErr != nil:
		t.Fatalf("free: %v %v", free, freeErr)
	case none != nil || noneErr != nil:
		t.Fatalf("no price: %v %v", none, noneErr)
	case badErr == nil || badErr.Error() != collector.ClassParse:
		t.Fatalf("bad amount: %v", badErr)
	}
}

func TestResources(t *testing.T) {
	count, gpuType, vram := int32(2), "NVIDIA_L40S", float64(96)
	gpu, gpuClass := resources(plan{VCPUCount: 32, RAM: 384000, Disk: 2200, StorageType: "local_storage", GPUBrand: "NVIDIA", GPUCount: &count, GPUType: &gpuType, GPUVRAMGB: &vram})

	// ram is in MB and disk and gpu_vram_gb in GB, as the API reference states: 384,000 MB is 357.62786865234375 GiB.
	if g := gpu.GetGpu(); gpuClass != model.ResourceClass_RESOURCE_CLASS_GPU || g.GetModel() != "L40S" || g.GetCount() != 2 || g.GetVramGb() != 48 || gpu.GetMemoryGib() != 357.62786865234375 || gpu.GetStorageGb() != 2200 {
		t.Fatalf("gpu: %v %v", gpu, gpuClass)
	}

	// A vdm GPU plan states its brand but leaves gpu_count, gpu_type and gpu_vram_gb null.
	if r, _ := resources(plan{VCPUCount: 6, RAM: 61440, GPUBrand: "NVIDIA"}); r != nil {
		t.Fatalf("GPU plan without a count: %v", r)
	}

	// pricingPageGPUs fills a vdm plan while its vCPU count matches the pricing page, and only then.
	a16, a16Class := resources(plan{ID: "vcg-a16-12c-120g-32vram", VCPUCount: 12, RAM: 122880, GPUBrand: "NVIDIA"})

	if g := a16.GetGpu(); a16Class != model.ResourceClass_RESOURCE_CLASS_GPU || g.GetModel() != "A16" || g.GetCount() != 2 || g.GetVramGb() != 16 {
		t.Fatalf("a16: %v %v", a16, a16Class)
	}

	if r, _ := resources(plan{ID: "vcg-a16-12c-120g-32vram", VCPUCount: 16, RAM: 122880, GPUBrand: "NVIDIA"}); r != nil {
		t.Fatalf("vdm plan whose vCPUs changed: %v", r)
	}

	if r, _ := resources(plan{VCPUCount: 6, RAM: 61440, GPUBrand: "NVIDIA", GPUCount: &count}); r != nil {
		t.Fatalf("GPU plan without a type: %v", r)
	}

	vm, vmClass := resources(plan{VCPUCount: 2, RAM: 4096, Disk: 1, StorageType: blockStorage, GPUBrand: "none"})

	if vmClass != model.ResourceClass_RESOURCE_CLASS_VM || vm.GetStorageGb() != 0 || vm.GetGpu() != nil {
		t.Fatalf("vm: %v %v", vm, vmClass)
	}

	metal, metalClass := resources(plan{CPUThreads: 16, CPUCores: 8, RAM: 131072, Disk: 1920, DiskCount: 2, GPUBrand: "none", metal: true})

	if metalClass != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || metal.GetVcpu() != 16 || metal.GetStorageGb() != 3840 {
		t.Fatalf("metal: %v %v", metal, metalClass)
	}

	if r, _ := resources(plan{RAM: 1024}); r != nil {
		t.Fatalf("plan without vCPUs: %v", r)
	}
}

func TestGPUModel(t *testing.T) {
	cases := map[[2]string]string{{"NVIDIA", "NVIDIA_A100_SXM"}: "A100", {"AMD", "AMD_MI300X"}: "MI300X", {"NVIDIA", "GH200"}: "GH200", {"NVIDIA", "NVIDIA"}: ""}

	for in, want := range cases {
		if got := gpuModel(in[0], in[1]); got != want {
			t.Errorf("%v: got %q", in, got)
		}
	}
}

func TestOfferLocationCost(t *testing.T) {
	p := plan{ID: "vc2-1c-1gb", price: price{Hourly: num("0.007"), Monthly: num("5")}, LocationCost: map[string]price{"sao": {Hourly: num("0.01"), Monthly: num("7.5")}}, Type: "vc2", VCPUCount: 1, RAM: 1024, GPUBrand: "none"}
	base, _ := offer(p, "ewr")
	over, _ := offer(p, "sao")

	// 7.5 is 750 hours of 0.01, more than a month has, so it caps nothing.
	if base.GetPrice().GetAmount() != "0.007" || over.GetPrice().GetAmount() != "0.01" || over.GetPrice().GetMonthlyCap() != "" || base.GetPrice().GetMonthlyCap() != "5" || over.GetId() != "vultr:sao:vc2-1c-1gb:on_demand" {
		t.Fatalf("override: %v / %v", base, over)
	}

	if _, oErr := offer(plan{ID: "x", price: price{Hourly: num("x")}}, "ewr"); oErr == nil || oErr.Error() != collector.ClassParse {
		t.Fatalf("bad price: %v", oErr)
	}
}

// fakePlans returns n plans sold in sold locations each and bad GPU plans that do not resolve.
func fakePlans(n, bad, sold int) []plan {
	locations := make([]string, sold)

	for i := range locations {
		locations[i] = "r" + strconv.Itoa(i)
	}

	out := make([]plan, 0, n+bad)

	for i := range n + bad {
		p := plan{ID: "p" + strconv.Itoa(i), price: price{Hourly: num("0.007"), Monthly: num("5")}, Locations: locations, DeployOnDemand: true, VCPUCount: 1, RAM: 1024, GPUBrand: "none"}

		if i >= n {
			p.GPUBrand = "NVIDIA"
		}

		out = append(out, p)
	}

	return out
}

// TestOffersFormatChecks fails with format_changed when too few records or too few sold plans resolve.
func TestOffersFormatChecks(t *testing.T) {
	ok, okErr := offers(fakePlans(100, 5, 25))

	if okErr != nil || len(ok.Offers) != 2500 {
		t.Fatalf("baseline: %v", okErr)
	}

	// Plans not deployed on demand do not count as sold.
	hidden := fakePlans(100, 20, 25)

	for i := 100; i < len(hidden); i++ {
		hidden[i].DeployOnDemand = false
	}

	if _, hErr := offers(hidden); hErr != nil {
		t.Fatalf("not on demand: %v", hErr)
	}

	cases := map[string][]plan{"too few offers": fakePlans(70, 0, 25), "coverage under 90%": fakePlans(100, 20, 25)}

	for name, ps := range cases {
		if _, err := offers(ps); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}
