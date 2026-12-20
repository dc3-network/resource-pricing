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
	"encoding/json"
	"strconv"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func TestToPrice(t *testing.T) {
	all := []pricing{{Unit: "Monthly", Price: "49.0", Currency: currency}, {Unit: "Spot hourly", Price: "0.0671", Currency: currency}, {Unit: hourly, Price: "0.0840", Currency: currency}}
	got, gotErr := toPrice(all)
	spot, spotErr := toPrice(all[:2])
	usd, usdErr := toPrice([]pricing{{Unit: hourly, Price: "0.0899", Currency: "USD"}})
	taxed, taxedErr := toPrice([]pricing{{Unit: hourly, Price: "0.1", Currency: currency, Taxed: true}})
	free, freeErr := toPrice([]pricing{{Unit: hourly, Price: "0", Currency: currency}})
	_, badErr := toPrice([]pricing{{Unit: hourly, Price: "1/2", Currency: currency}})

	switch {
	case gotErr != nil || got.GetAmount() != "0.084" || got.GetMonthlyCap() != "" || got.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || got.GetCurrency() != currency:
		t.Fatalf("hourly: %v %v", got, gotErr)
	case spot != nil || spotErr != nil:
		t.Fatalf("spot and monthly only: %v", spot)
	case usd != nil || usdErr != nil:
		t.Fatalf("USD: %v", usd)
	case taxed != nil || taxedErr != nil:
		t.Fatalf("taxed: %v", taxed)
	case free != nil || freeErr != nil:
		t.Fatalf("free: %v", free)
	case badErr == nil || badErr.Error() != collector.ClassParse:
		t.Fatalf("bad amount: %v", badErr)
	}
}

func TestResources(t *testing.T) {
	metal, metalClass := resources(plan{Type: baremetal, Specs: specs{CPUs: cpus{Cores: 4, Threads: 8}, Memory: size{Total: 16, Unit: "GB"}, Storage: []size{{Count: 2, Size: 250, Unit: "GB"}, {Count: 1, Size: 4, Unit: "TB"}}}})

	if metalClass != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || metal.GetVcpu() != 8 || metal.GetMemoryGib() != 14.901161193847656 || metal.GetStorageGb() != 4500 {
		t.Fatalf("metal: %v %v", metal, metalClass)
	}

	// No storage: storage_gb unset.
	vm, vmClass := resources(plan{Type: "premium-vds", Specs: specs{CPUs: cpus{Cores: 2, Threads: 4}, Memory: size{Total: 1, Unit: "GiB"}}})

	if vmClass != model.ResourceClass_RESOURCE_CLASS_VM || vm.GetVcpu() != 4 || vm.GetMemoryGib() != 1 || vm.GetStorageGb() != 0 {
		t.Fatalf("vm: %v %v", vm, vmClass)
	}

	ok := specs{CPUs: cpus{Threads: 4}, Memory: size{Total: 16, Unit: "GB"}}
	gpu := ok
	gpu.GPUs = json.RawMessage(`{"count": 1, "name": "A100"}`)
	noThreads, noMemory, badUnit, badDisk := ok, ok, ok, ok
	noThreads.CPUs.Threads = 0
	noMemory.Memory.Total = 0
	badUnit.Memory.Unit = "G"
	badDisk.Storage = []size{{Count: 1, Size: 1, Unit: "PB"}}

	cases := map[string]plan{"gpu": {Type: baremetal, Specs: gpu}, "unknown type": {Type: "gpu-cloud", Specs: ok}, "no threads": {Type: "vps", Specs: noThreads}, "no memory": {Type: "vps", Specs: noMemory}, "memory unit": {Type: "vps", Specs: badUnit}, "disk unit": {Type: "vps", Specs: badDisk}}

	for name, p := range cases {
		if r, _ := resources(p); r != nil {
			t.Errorf("%s: %v", name, r)
		}
	}

	for _, raw := range []string{"", "null", "{}", "[]", " null "} {
		if hasGPU(json.RawMessage(raw)) {
			t.Errorf("gpus %q counted as a GPU", raw)
		}
	}
}

func TestResourceClass(t *testing.T) {
	cases := map[string]model.ResourceClass{"baremetal": model.ResourceClass_RESOURCE_CLASS_BAREMETAL, "vps": model.ResourceClass_RESOURCE_CLASS_VM, "storage-vps": model.ResourceClass_RESOURCE_CLASS_VM, "vds": model.ResourceClass_RESOURCE_CLASS_VM, "arm-vds": model.ResourceClass_RESOURCE_CLASS_VM, "performance-vds": model.ResourceClass_RESOURCE_CLASS_VM}

	for in, want := range cases {
		if got, ok := resourceClass(in); !ok || got != want {
			t.Errorf("%s: got %v %v", in, got, ok)
		}
	}

	if _, ok := resourceClass("virtual"); ok {
		t.Error("unknown type accepted")
	}
}

// fakePlans returns metal bare metal and virtual virtual plans, each sold in sold regions, and bad plans without an hourly
// price.
func fakePlans(metal, virtual, bad, sold int) []plan {
	regions := make([]region, sold)

	for i := range regions {
		regions[i] = region{Slug: "XX-R" + strconv.Itoa(i)}
	}

	out := make([]plan, 0, metal+virtual+bad)

	for i := range metal + virtual + bad {
		p := plan{Slug: "p" + strconv.Itoa(i), Type: "vps", Specs: specs{CPUs: cpus{Threads: 1}, Memory: size{Total: 1, Unit: "GB"}}, Pricing: []pricing{{Unit: hourly, Price: "0.015", Currency: currency}}, Regions: regions}

		if i < metal {
			p.Type = baremetal
		}

		if i >= metal+virtual {
			p.Pricing = nil
		}

		out = append(out, p)
	}

	return out
}

// TestOffersFormatChecks fails with format_changed when too few plans, regions, records or resolved plans remain.
func TestOffersFormatChecks(t *testing.T) {
	ok, okErr := offers(fakePlans(30, 30, 5, 5))

	if okErr != nil || len(ok.Offers) != 300 || ok.Offers[0].GetRegion() != "xx-r0" || ok.Offers[0].GetId() != "cherry:xx-r0:p0:on_demand" {
		t.Fatalf("baseline: %v", okErr)
	}

	cases := map[string][]plan{
		"too few plans":      fakePlans(25, 20, 0, 5),
		"too few bare metal": fakePlans(20, 40, 0, 5),
		"too few virtual":    fakePlans(40, 15, 0, 5),
		"too few regions":    fakePlans(40, 40, 0, 4),
		"coverage under 90%": fakePlans(30, 30, 10, 5),
	}

	// Enough plans and regions, but few of them sold anywhere: too few offers.
	sparse := fakePlans(40, 40, 0, 5)

	for i := 5; i < len(sparse); i++ {
		sparse[i].Regions = sparse[i].Regions[:1]
	}

	cases["sparse offers"] = sparse

	for name, ps := range cases {
		if _, err := offers(ps); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, err := offers(append(fakePlans(30, 30, 0, 5), plan{Type: "vps", Pricing: []pricing{{Unit: hourly, Price: "x", Currency: currency}}})); err == nil || err.Error() != collector.ClassParse {
		t.Errorf("bad price: %v", err)
	}
}
