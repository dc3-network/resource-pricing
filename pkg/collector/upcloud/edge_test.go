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

package upcloud

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// gpuTable is the GPU table of the configurations page as recorded, without the columns the collector does not read.
const gpuTable = `| GPU          | Type | VRAM          |
| ------------ | ---- | ------------- |
| L4           | PCIe | 24 GB GDDR6   |
| L40S         | PCIe | 48 GB GDDR6   |
| RTX Pro 6000 | PCIe | 96 GB GDDR7   |
| H100         | SXM  | 80 GB HBM3    |
`

func wantClass(t *testing.T, name string, err error, class string) {
	t.Helper()

	if err == nil || err.Error() != class {
		t.Errorf("%s: got %v, want %s", name, err, class)
	}
}

// page renders a calculator page whose payload is rows, split over two chunks so that a prop spans them.
func page(rows string) []byte {
	half := len(rows) / 2
	a, _ := json.Marshal([]any{rscChunk, rows[:half]})
	b, _ := json.Marshal([]any{rscChunk, rows[half:]})
	boot, _ := json.Marshal([]any{0})

	return []byte("<html><body><script>self.__next_f.push(" + string(boot) + ")</script><script>self.__next_f.push(" + string(a) + ")</script><script>self.__next_f.push(" + string(b) + ")</script></body></html>")
}

// fakePlan is a plan of the given cores with 2 GiB per core.
func fakePlan(name string, cores int) plan {
	return plan{Name: name, CoreNumber: float64(cores), MemoryAmount: float64(cores * 2 * 1024), Category: "general", GPUAmount: "$undefined", GPUModel: "$undefined"}
}

// fakeParts are the component entries of a fake zone's price list (partEntries of them components), with a backup price.
var fakeParts = map[string]json.RawMessage{"storage_maxiops": json.RawMessage(`{"amount":1,"price":0.031}`), "storage_standard": json.RawMessage(`{"amount":1,"price":0.0159}`), "storage_hdd": json.RawMessage(`{"amount":1,"price":0.0139}`), "ipv4_address": json.RawMessage(`{"amount":1,"price":0.4812}`), "storage_backup": json.RawMessage(`{"amount":1,"price":0.0078}`)}

const partEntries = 4

// fakeCalculator returns zones public zones pricing plans plans each, and the components, and the plan list. Plan i is
// (i+1)xCPU-(2i+2)GB.
func fakeCalculator(zones int, plans int) (*prices, []plan) {
	pr := &prices{Currencies: []rate{{Code: "EUR", Rate: "0.01"}}}
	var list []plan

	for i := range plans {
		list = append(list, fakePlan(strconv.Itoa(i+1)+"xCPU-"+strconv.Itoa(2*i+2)+"GB", i+1))
	}

	for z := range zones {
		region := "xx-zon" + strconv.Itoa(z+1)
		entries := map[string]json.RawMessage{"name": json.RawMessage(`"` + region + `"`), "server_core": json.RawMessage(`{"amount":1,"price":1.12}`)}

		for _, p := range list {
			entries[planKey+p.Name] = json.RawMessage(`{"amount":1,"price":1.7857}`)
		}

		maps.Copy(entries, fakeParts)

		pr.EURPrices = append(pr.EURPrices, entries)
		pr.Zones = append(pr.Zones, zone{ID: region, Public: "yes"})
	}

	return pr, list
}

func rows(pr *prices, plans []plan) string {
	a, _ := json.Marshal(pr)
	b, _ := json.Marshal(map[string]any{"plans": plans})

	return "4:[\"$\",\"$Lf\",null," + string(a) + "]\n2b:[\"$\",\"$L45\",null," + string(b) + "]\n"
}

func TestParseCalculator(t *testing.T) {
	pr, plans := fakeCalculator(minZones, minPlans)
	got, gotPlans, gErr := parseCalculator(page(rows(pr, plans)))

	if gErr != nil || len(got.EURPrices) != minZones || len(gotPlans) != minPlans || gotPlans[0].Name != "1xCPU-2GB" {
		t.Fatalf("baseline: %v %v", gErr, gotPlans)
	}

	fewZones, _ := fakeCalculator(minZones-1, minPlans)
	_, fewPlans := fakeCalculator(minZones, minPlans-1)
	dollars, _ := fakeCalculator(minZones, minPlans)
	dollars.Currencies = []rate{{Code: "EUR", Rate: "1"}}
	noEUR, _ := fakeCalculator(minZones, minPlans)
	noEUR.Currencies = []rate{{Code: "USD", Rate: "0.0111083955"}}
	cases := map[string]string{
		"too few zones":       rows(fewZones, plans),
		"too few plans":       rows(pr, fewPlans),
		"EUR not in cents":    rows(dollars, plans),
		"no EUR rate":         rows(noEUR, plans),
		"no price list":       strings.Replace(rows(pr, plans), `{"eurPrices"`, `{"usdPrices"`, 1),
		"no plan list":        strings.Replace(rows(pr, plans), `{"plans"`, `{"shapes"`, 1),
		"price list mistyped": strings.Replace(rows(pr, plans), `"zones":[`, `"zones":"$4:zones","x":[`, 1),
	}

	for name, r := range cases {
		_, _, err := parseCalculator(page(r))
		wantClass(t, name, err, collector.ClassFormat)
	}

	_, _, dErr := parseCalculator([]byte(`<script>self.__next_f.push([1,x])</script>`))
	wantClass(t, "bad chunk", dErr, collector.ClassDecode)
}

func TestParseVRAM(t *testing.T) {
	vram, vErr := parseVRAM("# GPUs\n\n" + gpuTable + "\n| CPU cores | RAM | GPU |\n| - | - | - |\n| 8 cores | 64 GiB | 1 x NVIDIA L4 |\n")

	if vErr != nil || len(vram) != 4 || vram["l4"] != 24 || vram["rtx pro 6000"] != 96 {
		t.Fatalf("baseline: %v %v", vram, vErr)
	}

	cases := map[string]string{
		"no table":        "no tables here",
		"too few GPUs":    strings.Join(strings.Split(gpuTable, "\n")[:4], "\n"),
		"GPU listed once": gpuTable + "| L4 | PCIe | 24 GB GDDR6 |\n",
		"VRAM unstated":   gpuTable + "| B200 | SXM | - |\n",
		"VRAM unit":       gpuTable + "| B200 | SXM | 180 GT HBM3e |\n",
		"GPU unnamed":     gpuTable + "| NVIDIA | SXM | 180 GB HBM3e |\n",
	}

	for name, md := range cases {
		_, err := parseVRAM(md)
		wantClass(t, name, err, collector.ClassFormat)
	}

	// A GiB figure is converted: 80 GiB is 85.89934592 GB.
	if v, _ := parseVRAM(strings.Replace(gpuTable, "80 GB", "80 GiB", 1)); v["h100"] != 85.89934592 {
		t.Fatalf("GiB: %v", v)
	}
}

func TestBuildOffers(t *testing.T) {
	plans := minOffers/minZones + 1
	pr, list := fakeCalculator(minZones, plans)
	ok, okErr := buildOffers(pr, list, nil)

	if okErr != nil || len(ok) != minZones*(plans+partEntries) {
		t.Fatalf("baseline: %d %v", len(ok), okErr)
	}

	// Spot plans, other resources, non-public, unlisted and repeated zones are left out.
	extra, extraList := fakeCalculator(minZones+1, plans)
	extra.EURPrices[0][planKey+"GPU-SPOT-8xCPU-64GB-1xL4"] = json.RawMessage(`{"amount":1,"price":30}`)
	extra.Zones[1].Public = "no"
	extra.EURPrices = append(extra.EURPrices, extra.EURPrices[2], map[string]json.RawMessage{"name": json.RawMessage(`"zz-unl1"`), planKey + "1xCPU-2GB": json.RawMessage(`{"amount":1,"price":1}`)})
	extra.Zones = append(extra.Zones, zone{ID: "zz-new1", Public: "yes"})

	if got, err := buildOffers(extra, extraList, nil); err != nil || len(got) != minZones*(plans+partEntries) {
		t.Fatalf("left out: %d %v", len(got), err)
	}

	fewZones, fewZonesList := fakeCalculator(minZones, plans)
	fewZones.Zones[0].Public = "no"
	fewOffers, fewOffersList := fakeCalculator(minZones, minOffers/minZones-1)
	// Too many priced plans without specs: 20 unknown plans on top of the resolved ones.
	unresolved, unresolvedList := fakeCalculator(minZones, plans)

	for i := range 20 {
		unresolved.EURPrices[0][planKey+"X-"+strconv.Itoa(i)] = json.RawMessage(`{"amount":1,"price":1}`)
	}

	// The floors are exactly met by minZones zones: one zone short of a tier, or of an address, falls below them.
	fewVolumes, fewVolumesList := fakeCalculator(minZones, plans)
	delete(fewVolumes.EURPrices[0], "storage_hdd")
	fewAddresses, fewAddressesList := fakeCalculator(minZones, plans)
	delete(fewAddresses.EURPrices[0], ipv4Key)

	cases := map[string]struct {
		pr    *prices
		plans []plan
	}{
		"too few zones":      {fewZones, fewZonesList},
		"too few offers":     {fewOffers, fewOffersList},
		"coverage under 95%": {unresolved, unresolvedList},
		"too few volumes":    {fewVolumes, fewVolumesList},
		"too few addresses":  {fewAddresses, fewAddressesList},
	}

	for name, c := range cases {
		_, err := buildOffers(c.pr, c.plans, nil)
		wantClass(t, name, err, collector.ClassFormat)
	}

	perTwo, perTwoList := fakeCalculator(minZones, plans)
	perTwo.EURPrices[0][planKey+"1xCPU-2GB"] = json.RawMessage(`{"amount":2,"price":1}`)
	_, aErr := buildOffers(perTwo, perTwoList, nil)
	wantClass(t, "priced per two", aErr, collector.ClassFormat)

	badZone, badZoneList := fakeCalculator(minZones, plans)
	badZone.EURPrices[0]["name"] = json.RawMessage(`"Frankfurt"`)
	_, zErr := buildOffers(badZone, badZoneList, nil)
	wantClass(t, "zone name", zErr, collector.ClassParse)
}

func TestResources(t *testing.T) {
	vram := map[string]float64{"l40s": 48}
	gpu := plan{Name: "GPU-32xCPU-384GB-2xL40S", CoreNumber: 32, MemoryAmount: 393216, Category: gpuCategory, GPUAmount: float64(2), GPUModel: "NVIDIA L40S"}
	r, class := resources(gpu, vram)

	if g := r.GetGpu(); class != model.ResourceClass_RESOURCE_CLASS_GPU || g.GetModel() != "L40S" || g.GetCount() != 2 || g.GetVramGb() != 48 || r.GetMemoryGib() != 384 || r.GetVcpu() != 32 {
		t.Fatalf("gpu: %v %v", r, class)
	}

	// A GPU the table does not list has no VRAM.
	if r, _ := resources(plan{Name: "GPU-8xCPU-64GB-1xA2", CoreNumber: 8, MemoryAmount: 65536, Category: gpuCategory, GPUAmount: float64(1), GPUModel: "NVIDIA A2"}, vram); r.GetGpu().GetModel() != "A2" || r.GetGpu().GetVramGb() != 0 {
		t.Fatalf("unlisted GPU: %v", r)
	}

	vm, vmClass := resources(fakePlan("PREMIUM-2xCPU-4GB", 2), vram)

	if vmClass != model.ResourceClass_RESOURCE_CLASS_VM || vm.GetGpu() != nil || vm.GetMemoryGib() != 4 {
		t.Fatalf("vm: %v %v", vm, vmClass)
	}

	noCount, noModel, partial, reference := gpu, gpu, gpu, gpu
	noCount.GPUAmount = "$undefined"
	noModel.GPUModel = nil
	partial.GPUAmount = 0.5
	reference.GPUModel = "$4b"
	decimalMemory := fakePlan("PREMIUM-2xCPU-4GB", 2)
	decimalMemory.MemoryAmount = 4000
	otherCores := fakePlan("PREMIUM-2xCPU-4GB", 2)
	otherCores.CoreNumber = 4
	cases := map[string]plan{
		"GPU without a count":      noCount,
		"GPU without a model":      noModel,
		"GPU partition":            partial,
		"GPU model a reference":    reference,
		"memory not in MiB":        decimalMemory,
		"cores unlike the name":    otherCores,
		"name without cores":       {Name: "CUSTOM", CoreNumber: 1, MemoryAmount: 1024},
		"no cores":                 {Name: "0xCPU-1GB", MemoryAmount: 1024},
		"GPU category, no details": {Name: "GPU-8xCPU-64GB-1xL4", CoreNumber: 8, MemoryAmount: 65536, Category: gpuCategory},
	}

	for name, p := range cases {
		if r, _ := resources(p, vram); r != nil {
			t.Errorf("%s: %v", name, r)
		}
	}
}

func TestHourly(t *testing.T) {
	capped, _ := hourly("0.4464", true)
	uncapped, _ := hourly("1736", false)
	exact, _ := hourly("379.7619", true)

	switch {
	case capped.GetAmount() != "0.004464" || capped.GetMonthlyCap() != "3" || capped.GetCurrency() != "EUR" || capped.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR:
		t.Fatalf("capped: %v", capped)
	case uncapped.GetAmount() != "17.36" || uncapped.GetMonthlyCap() != "":
		t.Fatalf("uncapped: %v", uncapped)
	case exact.GetAmount() != "3.797619" || exact.GetMonthlyCap() != "2552":
		t.Fatalf("exact: %v", exact)
	}

	for _, bad := range []string{"0", "-1", "x", ""} {
		_, err := hourly(bad, true)
		wantClass(t, "price "+bad, err, collector.ClassParse)
	}
}

func TestTrimFixture(t *testing.T) {
	c := &Collector{}
	calc, _ := http.NewRequest(http.MethodGet, calculatorURL, nil)
	docs, _ := http.NewRequest(http.MethodGet, gpuDocsURL, nil)
	recorded, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(calc)))

	if rErr != nil {
		t.Fatal(rErr)
	}

	// Trimming a recorded page again changes nothing.
	if again, err := c.TrimFixture(calc, recorded); err != nil || string(again) != string(recorded) {
		t.Fatalf("trimmed again: %v", err)
	}

	// Other resources of the price list are dropped; plan prices, zones, currencies and plans are kept.
	pr, plans := fakeCalculator(minZones, minPlans)
	trimmed, tErr := c.TrimFixture(calc, page(rows(pr, plans)))
	got, gotPlans, gErr := parseCalculator(trimmed)

	if tErr != nil || gErr != nil || strings.Contains(string(trimmed), "server_core") || strings.Contains(string(trimmed), "storage_backup") || len(got.EURPrices[0]) != minPlans+partEntries+1 || len(got.Zones) != minZones || len(gotPlans) != minPlans || !inCents(got.Currencies) {
		t.Fatalf("trimmed: %v %v", tErr, gErr)
	}

	if _, err := c.TrimFixture(calc, []byte("<html></html>")); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("page without props: %v", err)
	}

	if kept, err := c.TrimFixture(docs, []byte(gpuTable)); err != nil || string(kept) != gpuTable {
		t.Fatalf("docs: %v", err)
	}
}

// TestComponent prices an entry per unit per hour in EUR, leaves out a missing or free entry, and fails on an entry priced
// per more than one unit or without a positive decimal price.
func TestComponent(t *testing.T) {
	storage := model.Component_COMPONENT_STORAGE_GIB
	o, oErr := component("de-fra1", "maxiops", "storage_gib", storage, json.RawMessage(`{"amount":1,"price":0.031}`))

	if oErr != nil || o.GetId() != "upcloud:de-fra1:maxiops:on_demand:storage_gib" || o.GetPrice().GetAmount() != "0.00031" || o.GetPrice().GetMonthlyCap() != "" || o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != storage {
		t.Fatalf("baseline: %v %v", o, oErr)
	}

	for name, raw := range map[string]json.RawMessage{"missing": nil, "free": json.RawMessage(`{"amount":1,"price":0}`)} {
		if o, err := component("de-fra1", "maxiops", "storage_gib", storage, raw); o != nil || err != nil {
			t.Errorf("%s: %v %v", name, o, err)
		}
	}

	_, aErr := component("de-fra1", "maxiops", "storage_gib", storage, json.RawMessage(`{"amount":1024,"price":31}`))
	wantClass(t, "priced per 1024", aErr, collector.ClassFormat)

	_, nErr := component("de-fra1", "maxiops", "storage_gib", storage, json.RawMessage(`{"amount":1,"price":-0.031}`))
	wantClass(t, "negative price", nErr, collector.ClassParse)

	_, sErr := component("de-fra1", "maxiops", "storage_gib", storage, json.RawMessage(`{"amount":1,"price":"x"}`))
	wantClass(t, "price not a number", sErr, collector.ClassFormat)
}

// TestComponents emits the three storage tiers as block storage and the address, and nothing for other entries.
func TestComponents(t *testing.T) {
	got, gErr := components("de-fra1", fakeParts)

	if gErr != nil || len(got) != partEntries {
		t.Fatalf("got %d %v", len(got), gErr)
	}

	for _, o := range got {
		block := o.GetComponent() == model.Component_COMPONENT_STORAGE_GIB

		if block != (o.GetAttrs()[attrStorageType] == blockStorage) || (!block && o.GetSku() != ipv4Key) {
			t.Errorf("%s: %v", o.GetId(), o)
		}
	}

	for key, want := range map[string]bool{"storage_maxiops": true, "storage_hdd": true, ipv4Key: true, "storage_backup": false, "storage_template": false, "public_ipv4_bandwidth_out": false} {
		if isPartKey(key) != want {
			t.Errorf("%s: got %v", key, !want)
		}
	}
}
