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

package oci

import (
	"encoding/json"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func num(s string) *json.Number {
	n := json.Number(s)

	return &n
}

// part is a product of one pay-as-you-go USD price.
func part(number, metric, value string) product {
	return product{PartNumber: number, MetricName: metric, Localizations: []localization{{CurrencyCode: currency, Prices: []tier{{Model: payAsYouGo, Value: json.Number(value)}}}}}
}

func TestRate(t *testing.T) {
	tiered := part("B93297", "OCPU Per Hour", "0")
	tiered.Localizations[0].Prices = []tier{{Model: payAsYouGo, Value: "0.01", RangeMin: num("3000")}, {Model: payAsYouGo, Value: "0", RangeMin: num("0")}}

	if r, rErr := rate(tiered, ocpuMetric); rErr != nil || r.Cmp(big.NewRat(1, 100)) != 0 {
		t.Fatalf("free tier then a price: %v %v", r, rErr)
	}

	if r, rErr := rate(part("B93114", "Gigabyte Per Hour", "0.0015"), memoryMetric); rErr != nil || r.Cmp(big.NewRat(15, 10000)) != 0 {
		t.Fatalf("one price: %v %v", r, rErr)
	}

	discount := part("x", "OCPU Per Hour", "0")
	discount.Localizations[0].Prices = []tier{{Model: payAsYouGo, Value: "0.02", RangeMin: num("0")}, {Model: payAsYouGo, Value: "0.01", RangeMin: num("3000")}}
	unbounded := part("x", "OCPU Per Hour", "0")
	unbounded.Localizations[0].Prices = []tier{{Model: payAsYouGo, Value: "0"}, {Model: payAsYouGo, Value: "0.01"}}
	other := part("x", "OCPU Per Hour", "0.01")
	other.Localizations[0].Prices[0].Model = "MONTHLY_COMMIT"
	euro := part("x", "OCPU Per Hour", "0.01")
	euro.Localizations[0].CurrencyCode = "EUR"

	cases := map[string]struct {
		p      product
		metric *regexp.Regexp
	}{
		"metric in another unit":   {part("x", "Gigabyte Storage Capacity Per Month", "0.01"), memoryMetric},
		"OCPU metric for memory":   {part("x", "OCPU Per Hour", "0.01"), memoryMetric},
		"free":                     {part("x", "OCPU Per Hour", "0"), ocpuMetric},
		"volume discount tiers":    {discount, ocpuMetric},
		"tiers without bounds":     {unbounded, ocpuMetric},
		"another price model":      {other, ocpuMetric},
		"no USD price":             {euro, ocpuMetric},
		"no price":                 {product{MetricName: "OCPU Per Hour"}, ocpuMetric},
		"GPU metric for an NVMe":   {part("x", "GPU Per Hour", "0.01"), nvmeMetric},
		"memory metric for a GPU":  {part("x", "Gigabytes Per Hour", "0.01"), gpuMetric},
		"NVMe metric for an OCPU":  {part("x", "NVMe Terabyte Per Hour", "0.01"), ocpuMetric},
		"memory per GiB, not GB":   {part("x", "Gibibyte Memory Per Hour", "0.01"), memoryMetric},
		"OCPU per month, not hour": {part("x", "OCPU Per Month", "0.01"), ocpuMetric},
	}

	for name, c := range cases {
		if _, err := rate(c.p, c.metric); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, rErr := rate(part("x", "OCPU Per Hour", "1/2"), ocpuMetric); rErr == nil || rErr.Error() != collector.ClassParse {
		t.Errorf("bad value: %v", rErr)
	}
}

func TestStorage(t *testing.T) {
	cases := map[string]float64{
		"Block storage only":                            0,
		"2 x 960 GB NVMe Block storage":                 1920,
		"1 x 3.84 TB NVMe Block Storage":                3840,
		"27.2 TB NVMe SSD (4 drives)":                   27200,
		"81.6 TB NVMe SSD Storage (12 x 6.8 TB drives)": 81600,
		"16 x 3.84 TB NVMe":                             61440,
		"3.2 TB NVMe SSD":                               3200,
	}

	for cell, want := range cases {
		if got, ok := storage(cell); !ok || got != want {
			t.Errorf("%q: %v %v", cell, got, ok)
		}
	}

	for _, cell := range []string{"", "NVMe SSD", "3.2 PB NVMe", "0 x 3.84 TB"} {
		if _, ok := storage(cell); ok {
			t.Errorf("%q parsed", cell)
		}
	}
}

func TestReadShape(t *testing.T) {
	fixed := readShape([]string{"BM.DenseIO.E5.128", "128", "1536", "81.6 TB NVMe SSD Storage (12 x 6.8 TB drives)"}, 0, 1, 2, 3, -1)

	if !fixed.fixed || fixed.ocpus != 128 || fixed.memoryGB != 1536 || fixed.storageGB != 81600 || !fixed.storageKnown {
		t.Fatalf("fixed: %+v", fixed)
	}

	// A flexible shape whose first configuration row states OCPUs is still flexible; so is one with a range of OCPUs.
	for _, cells := range [][]string{{"VM.DenseIO.E4.Flex See Flexible Shapes.", "8", "128", "6.8 TB NVMe SSD storage (1 drive)"}, {"VM.Standard.E4.Flex", "1 OCPU minimum, 64 OCPU maximum", "1 GB minimum, 1024 GB maximum", "Block storage only"}} {
		if s := readShape(cells, 0, 1, 2, 3, -1); s.fixed || s.name != firstWord(cells[0]) {
			t.Errorf("flexible: %+v", s)
		}
	}

	// A further configuration of the shape above, and a host that is not a VM or bare metal shape, have no name.
	for _, cells := range [][]string{{"16", "256", "13.6 TB NVMe SSD storage (2 drives)"}, {"DVH.Standard3.64", "64", "1024"}} {
		if s := readShape(cells, 0, 1, 2, -1, -1); s.name != "" {
			t.Errorf("not a shape: %+v", s)
		}
	}

	gpu := readShape([]string{"BM.GPU.A10.4 (GPU: 4xA10)", "64", "96", "1024", "7.68 TB NVMe SSD (2 drives)"}, 0, 1, 3, 4, 2)

	if gpu.name != "BM.GPU.A10.4" || gpu.gpuMemoryGB != 96 || gpu.memoryGB != 1024 || gpu.storageGB != 7680 {
		t.Fatalf("gpu: %+v", gpu)
	}
}

func TestTablesText(t *testing.T) {
	page := `<table><thead><tr><td><div>Shape</div></td><td>GPU price per hour<sup>*</sup></td></tr></thead>
<tbody><tr><th colspan="2">Section</th></tr><tr><td><div>BM.GPU.GB200.4<sup>1</sup></div></td><td><div data-partnumber="B110979" data-model="pay_as_you_go"><br/></div></td></tr></tbody></table>`
	all, tErr := tables([]byte(page))

	if tErr != nil || len(all) != 1 {
		t.Fatalf("%v %v", all, tErr)
	}

	tb := all[0]

	if tb.column(colShape) != 0 || tb.column(colGPUPrice) != 1 || len(tb.rows) != 2 || tb.rows[1].cells[0] != "BM.GPU.GB200.4" || single(tb.rows[1].parts) != "B110979" || single(tb.rows[0].parts) != "" {
		t.Fatalf("got %+v", tb)
	}

	if single([]string{"B1", "B2"}) != "" || single([]string{"B1", "B1"}) != "B1" {
		t.Fatal("single")
	}
}

func TestParseRegions(t *testing.T) {
	head := `<table><tr><th>Region Name</th><th>Region Identifier</th></tr>`
	var b strings.Builder

	for i := range minRegions {
		b.WriteString("<tr><td>X</td><td>US-Test-" + strconv.Itoa(i+1) + "</td></tr>")
	}

	got, pErr := parseRegions([]byte(head + b.String() + "</table>"))

	if pErr != nil || len(got) != minRegions || got[0] != "us-test-1" {
		t.Fatalf("got %v %v", got, pErr)
	}

	if _, bErr := parseRegions([]byte(head + b.String() + "<tr><td>X</td><td>Ashburn</td></tr></table>")); bErr == nil || bErr.Error() != collector.ClassParse {
		t.Fatalf("bad code: %v", bErr)
	}
}

// docShapes are documented shapes: E4's flexible and bare metal shapes, two E2 shapes and the micro shape, an E6 and an
// E6.Ax shape and GPU shapes.
func docShapes() map[string]shape {
	out := map[string]shape{}

	for _, s := range []shape{
		{name: "VM.Standard.E4.Flex"},
		{name: "BM.Standard.E4.128", fixed: true, ocpus: 128, memoryGB: 2048, storageKnown: true},
		{name: "VM.Standard.E2.1", fixed: true, ocpus: 1, memoryGB: 8, storageKnown: true},
		{name: "BM.Standard.E2.64", fixed: true, ocpus: 64, memoryGB: 512, storageKnown: true},
		{name: "VM.Standard.E2.1.Micro", fixed: true, ocpus: 1, memoryGB: 1, storageKnown: true},
		{name: "VM.Standard.E2.2", fixed: true, ocpus: 2, memoryGB: 16},
		{name: "BM.Standard.E6.256", fixed: true, ocpus: 256, memoryGB: 3072, storageGB: 1920, storageKnown: true},
		{name: "BM.Standard.E6.Ax.192", fixed: true, ocpus: 192, memoryGB: 1536, storageGB: 1920, storageKnown: true},
		{name: "BM.GPU.H100.8", fixed: true, ocpus: 112, memoryGB: 2048, gpuMemoryGB: 640, storageGB: 61440, storageKnown: true},
		{name: "BM.GPU.GB200.4", fixed: true, ocpus: 144, memoryGB: 960, gpuMemoryGB: 768, storageGB: 30720, storageKnown: true},
		{name: "VM.GPU.A10.1", fixed: true, ocpus: 15, memoryGB: 240, gpuMemoryGB: 24, storageKnown: true},
	} {
		out[strings.ToLower(s.name)] = s
	}

	return out
}

func TestSeriesShapes(t *testing.T) {
	names := func(s series) string {
		var out []string

		for _, sh := range s.shapes(docShapes()) {
			out = append(out, sh.name)
		}

		return strings.Join(out, ",")
	}

	cases := map[string]string{
		// the micro shape is not an E2 size
		"Standard.E2":    "BM.Standard.E2.64,VM.Standard.E2.1,VM.Standard.E2.2",
		"standard.e4":    "BM.Standard.E4.128,VM.Standard.E4.Flex",
		"Standard.E6":    "BM.Standard.E6.256",
		"Standard.E6.Ax": "BM.Standard.E6.Ax.192",
		"Standard.E5":    "",
	}

	for family, want := range cases {
		if got := names(series{family: family}); got != want {
			t.Errorf("%s: got %q", family, got)
		}
	}

	if got := names(series{family: "Standard.E2", kind: "VM"}); got != "VM.Standard.E2.1,VM.Standard.E2.2" {
		t.Errorf("VM only: %q", got)
	}
}

func TestSeriesOffers(t *testing.T) {
	parts := map[string]product{
		"O": part("O", "OCPU Per Hour", "0.025"),
		"M": part("M", "Gigabyte Per Hour", "0.0015"),
		"N": part("N", "NVMe Terabyte Per Hour", "0.0612"),
		"E": part("E", "OCPU Per Hour", "0.03"),
	}

	// OCPU-only series: an instance per fixed shape with a known disk, at OCPUs times the price.
	fixed, fErr := series{family: "Standard.E2", ocpu: "E", vcpus: 2}.offers(parts, docShapes())

	if fErr != nil || len(fixed) != 2 || fixed[0].GetSku() != "BM.Standard.E2.64" || fixed[0].GetPrice().GetAmount() != "1.92" || fixed[0].GetClass() != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || fixed[1].GetResources().GetVcpu() != 2 || fixed[1].GetResources().GetMemoryGib() != 7.450580596923828 {
		t.Fatalf("fixed: %v %v", fixed, fErr)
	}

	dense, dErr := series{family: "Standard.E4", ocpu: "O", memory: "M", nvme: "N", vcpus: 2}.offers(parts, docShapes())

	if dErr != nil || len(dense) != 3 || dense[2].GetComponent() != model.Component_COMPONENT_STORAGE_GIB || dense[2].GetPrice().GetAmount() != "0.0000657129996288" || dense[0].GetPrice().GetAmount() != "0.0125" {
		t.Fatalf("components: %v %v", dense, dErr)
	}

	// A missing part or an undocumented family resolves to nothing.
	for _, s := range []series{{family: "Standard.E4", ocpu: "O", memory: "X", vcpus: 2}, {family: "Standard.E4", ocpu: "O", memory: "M", nvme: "X", vcpus: 2}, {family: "Standard.E5", ocpu: "O", memory: "M", vcpus: 2}, {family: "Standard.E4", ocpu: "X", memory: "M", vcpus: 2}} {
		if o, oErr := s.offers(parts, docShapes()); o != nil || oErr != nil {
			t.Errorf("%+v: %v %v", s, o, oErr)
		}
	}

	// A memory part priced per OCPU is a format change.
	if _, mErr := (series{family: "Standard.E4", ocpu: "O", memory: "E", vcpus: 2}).offers(parts, docShapes()); mErr == nil || mErr.Error() != collector.ClassFormat {
		t.Errorf("memory metric: %v", mErr)
	}
}

func TestGPUShapes(t *testing.T) {
	parts := map[string]product{"H": part("H", "GPU Per Hour", "10"), "G": part("G", "GPU Per Hour", "16"), "A": part("A", "GPU Per Hour", "2")}
	rows := []gpuRow{{"BM.GPU.H100.8", "8x NVIDIA H100 80GB Tensor Core", "H"}, {"BM.GPU.GB200.4", "4x Nvidia B200 189GB (NVL72)", "G"}, {"VM.GPU.A10.1 (new)", "1x NVIDIA A10 Tensor Core", "A"}}
	rows[2].shape = firstWord(rows[2].shape)
	got, gErr := gpuShapes(rows, parts, docShapes())

	if gErr != nil || len(got) != 3 {
		t.Fatalf("%v %v", got, gErr)
	}

	h100, gb200, a10 := got[0].GetResources(), got[1].GetResources(), got[2].GetResources()

	if got[0].GetPrice().GetAmount() != "80" || h100.GetVcpu() != 224 || h100.GetGpu().GetVramGb() != 80 || got[0].GetAttrs()["gpu_price"] != "10" {
		t.Errorf("h100: %v", got[0])
	}

	if got[1].GetPrice().GetAmount() != "64" || gb200.GetVcpu() != 144 || gb200.GetGpu().GetModel() != "B200" || gb200.GetGpu().GetVramGb() != 189 {
		t.Errorf("gb200: %v", got[1])
	}

	// No memory in the cell: the docs' total over the count.
	if a10.GetGpu().GetVramGb() != 24 || a10.GetGpu().GetCount() != 1 || got[2].GetClass() != model.ResourceClass_RESOURCE_CLASS_GPU {
		t.Errorf("a10: %v", got[2])
	}

	// The same shape twice with the same part is listed once.
	if again, aErr := gpuShapes(append(rows, rows[0]), parts, docShapes()); aErr != nil || len(again) != 3 {
		t.Errorf("repeat: %v %v", again, aErr)
	}

	cases := map[string][]gpuRow{
		"same shape, another part": append(rows[:3:3], gpuRow{"BM.GPU.H100.8", "8x NVIDIA H100", "G"}),
		"count disagrees":          {{"BM.GPU.H100.8", "4x NVIDIA H100", "H"}},
		"no count":                 {{"BM.GPU.H100.8", "NVIDIA H100", "H"}},
		"no model":                 {{"BM.GPU.H100.8", "8x NVIDIA 80GB", "H"}},
		"coverage under 90%":       append(rows[:3:3], gpuRow{"BM.GPU.X.8", "8x X1", "H"}),
		"GPU part per OCPU":        {{"BM.GPU.H100.8", "8x NVIDIA H100", "O"}},
	}

	parts["O"] = part("O", "OCPU Per Hour", "1")

	for name, rs := range cases {
		if _, err := gpuShapes(rs, parts, docShapes()); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestBuildCoverage fails with format_changed when fewer than 90% of the series resolve.
func TestBuildCoverage(t *testing.T) {
	var items []product

	for _, s := range allSeries {
		items = append(items, part(s.ocpu, "OCPU Per Hour", "0.03"))

		if s.memory != "" {
			items = append(items, part(s.memory, "Gigabyte Per Hour", "0.002"))
		}

		if s.nvme != "" {
			items = append(items, part(s.nvme, "NVMe Terabyte Per Hour", "0.06"))
		}
	}

	items = append(items, part(blockPart, "Gigabyte Storage Capacity Per Month", "0.0255"))
	shapes := map[string]shape{}

	for _, s := range allSeries {
		name := s.kind

		if name == "" {
			name = "BM"
		}

		name += "." + s.family + ".8"
		shapes[strings.ToLower(name)] = shape{name: name, fixed: true, ocpus: 8, memoryGB: 64, storageGB: 6800, storageKnown: true}
	}

	got, bErr := build(catalog(items), nil, shapes)

	if bErr != nil || len(got) != 33+8+15+1 {
		t.Fatalf("baseline: %d %v", len(got), bErr)
	}

	if _, bErr := build(catalog(items[5:]), nil, shapes); bErr == nil || bErr.Error() != collector.ClassFormat {
		t.Fatalf("three series missing: %v", bErr)
	}

	// Every series resolves, but too few shapes are composed: dense I/O shapes without a disk and shapes whose disk does not
	// parse are left out.
	for _, s := range allSeries {
		if s.memory != "" && !strings.HasPrefix(s.family, "Standard.E") {
			sh := shapes[strings.ToLower("BM."+s.family+".8")]
			sh.storageGB, sh.storageKnown = 0, s.nvme != ""
			shapes[strings.ToLower(sh.name)] = sh
		}
	}

	if _, bErr := build(catalog(items), nil, shapes); bErr == nil || bErr.Error() != collector.ClassFormat {
		t.Fatalf("few composed: %v", bErr)
	}
}

func TestComposed(t *testing.T) {
	parts := map[string]product{
		"O": part("O", "OCPU Per Hour", "0.0255"),
		"M": part("M", "Gigabyte Per Hour", "0.0017"),
		"N": part("N", "NVMe Terabyte Per Hour", "0.0612"),
	}
	shapes := map[string]shape{
		"bm.denseio.e9.128":   {name: "BM.DenseIO.E9.128", fixed: true, ocpus: 128, memoryGB: 1536, storageGB: 81600, storageKnown: true},
		"bm.denseio.e9.64":    {name: "BM.DenseIO.E9.64", fixed: true, ocpus: 64, memoryGB: 768, storageKnown: true},
		"bm.denseio.e9.32":    {name: "BM.DenseIO.E9.32", fixed: true, ocpus: 32, memoryGB: 384, storageGB: 6800},
		"vm.denseio.e9.flex":  {name: "VM.DenseIO.E9.Flex"},
		"bm.standard.e9.192":  {name: "BM.Standard.E9.192", fixed: true, ocpus: 192, memoryGB: 2304, storageKnown: true},
		"vm.standard.e9.flex": {name: "VM.Standard.E9.Flex"},
	}

	dense, dErr := series{family: "DenseIO.E9", ocpu: "O", memory: "M", nvme: "N", vcpus: 2}.offers(parts, shapes)

	// 3 components and the one dense I/O shape with a known NVMe disk: 128 x 0.0255 + 1536 x 0.0017 + 81.6 x 0.0612, exactly
	if dErr != nil || len(dense) != 4 {
		t.Fatalf("dense: %v %v", dense, dErr)
	}

	c := dense[3]
	want := "oci:global:DenseIO.E9:on_demand:vcpu,oci:global:DenseIO.E9:on_demand:memory_gib,oci:global:DenseIO.E9:on_demand:storage_gib"

	if c.GetSku() != "BM.DenseIO.E9.128" || c.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || c.GetClass() != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || c.GetPrice().GetAmount() != "10.86912" || c.GetAttrs()["composed"] != "true" || c.GetAttrs()["composed_from"] != want || c.GetResources().GetVcpu() != 256 || c.GetResources().GetStorageGb() != 81600 {
		t.Fatalf("composed: %v", c)
	}

	// Without an NVMe price only OCPUs and memory are priced (192 x 0.0255 + 2304 x 0.0017); flexible shapes are never composed.
	standard, sErr := series{family: "Standard.E9", ocpu: "O", memory: "M", vcpus: 2}.offers(parts, shapes)

	if sErr != nil || len(standard) != 3 || standard[2].GetPrice().GetAmount() != "8.8128" || standard[2].GetResources().GetStorageGb() != 0 {
		t.Fatalf("standard: %v %v", standard, sErr)
	}

	// Each region's record names its own region's components.
	expanded := regional(collector.ExpandGlobal([]*model.CloudOffer{c}, []string{"us-ashburn-1", "eu-frankfurt-1"}))

	if got := expanded[1].GetAttrs()["composed_from"]; got != strings.ReplaceAll(want, "global", "eu-frankfurt-1") || c.GetAttrs()["composed_from"] != want {
		t.Fatalf("regional: %q", got)
	}
}

// egressProduct is an outbound data transfer part of a free tier up to free GB and value beyond.
func egressProduct(number, origin, free, value string) product {
	p := part(number, "Gigabyte Outbound Data Transfer Per Month", "0")
	p.DisplayName = "Outbound Data Transfer - Originating in " + origin
	p.Localizations[0].Prices = []tier{{Model: payAsYouGo, Value: "0", RangeMin: num("0")}, {Model: payAsYouGo, Value: json.Number(value), RangeMin: num(free)}}

	return p
}

func egressParts() map[string]product {
	return map[string]product{
		"B88327": egressProduct("B88327", "North America, Europe, and UK", "10240", "0.0085"),
		"B93455": egressProduct("B93455", "APAC, Japan, and South America", "10240", "0.025"),
		"B93456": egressProduct("B93456", "Middle East and Africa", "10240", "0.05"),
	}
}

func TestEgress(t *testing.T) {
	regions := []string{"us-ashburn-1", "mx-queretaro-1", "uk-london-1", "eu-frankfurt-1", "ap-tokyo-1", "sa-saopaulo-1", "il-jerusalem-1", "me-dubai-1", "af-johannesburg-1", "ca-toronto-1"}
	got, eErr := egress(egressParts(), regions)

	if eErr != nil || len(got) != len(regions) {
		t.Fatalf("%v %v", got, eErr)
	}

	amounts := map[string]string{}

	for _, o := range got {
		amounts[o.GetRegion()] = o.GetPrice().GetAmount()
	}

	if amounts["mx-queretaro-1"] != "0.009126805504" || amounts["uk-london-1"] != "0.009126805504" || amounts["sa-saopaulo-1"] != "0.0268435456" || amounts["il-jerusalem-1"] != "0.0536870912" || amounts["af-johannesburg-1"] != "0.0536870912" {
		t.Errorf("amounts: %v", amounts)
	}

	a := got[0]

	if a.GetId() != "oci:us-ashburn-1:internet:on_demand:egress_gib" || a.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_GIB || a.GetAttrs()["tier_from_gib"] != "9536.7431640625" || a.GetAttrs()["free_allowance"] != "10240 GB per month" || a.GetAttrs()[collector.AttrPriceScope] != "" {
		t.Errorf("ashburn: %v", a)
	}

	// A price without a free tier has no tier bounds.
	parts := egressParts()
	parts["B88327"] = func() product {
		p := part("B88327", "Gigabyte Outbound Data Transfer Per Month", "0.0085")
		p.DisplayName = "Outbound Data Transfer - Originating in North America, Europe, and UK"

		return p
	}()

	if flat, fErr := egress(parts, regions[:1]); fErr != nil || flat[0].GetAttrs()["tier_from_gib"] != "" || flat[0].GetAttrs()["free_allowance"] != "" {
		t.Errorf("no free tier: %v %v", flat, fErr)
	}

	// A region of an area no part names has no egress record, unless too many do.
	if some, sErr := egress(egressParts(), append(regions, "xx-new-1")); sErr != nil || len(some) != len(regions) {
		t.Errorf("unknown area: %v %v", some, sErr)
	}

	cases := map[string]func(map[string]product){
		"part missing":              func(p map[string]product) { delete(p, "B93456") },
		"origin not stated":         func(p map[string]product) { p["B93455"] = egressProduct("B93455", "", "10240", "0.025") },
		"renamed":                   func(p map[string]product) { x := p["B93455"]; x.DisplayName = "Data Egress - APAC"; p["B93455"] = x },
		"metric per hour":           func(p map[string]product) { x := p["B88327"]; x.MetricName = "Gigabyte Per Hour"; p["B88327"] = x },
		"free beyond the allowance": func(p map[string]product) { p["B88327"] = egressProduct("B88327", "North America", "10240", "0") },
	}

	for name, change := range cases {
		p := egressParts()
		change(p)

		if _, err := egress(p, regions); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, cErr := egress(egressParts(), append(regions[:8:8], "xx-new-1", "yy-new-1")); cErr == nil || cErr.Error() != collector.ClassFormat {
		t.Errorf("coverage: %v", cErr)
	}
}

func TestBlockVolume(t *testing.T) {
	o, bErr := blockVolume(map[string]product{blockPart: part(blockPart, "Gigabyte Storage Capacity Per Month", "0.0255")})

	if bErr != nil || o.GetId() != "oci:global:block-volume:on_demand:storage_gib" || o.GetPrice().GetAmount() != "0.000037610462" || o.GetAttrs()["storage_type"] != "block" || o.GetAttrs()["stated_unit"] != "GB-month" {
		t.Fatalf("%v %v", o, bErr)
	}

	for name, parts := range map[string]map[string]product{
		"missing":         {},
		"performance":     {blockPart: part(blockPart, "Performance Units Per Gigabyte Per Month", "0.0017")},
		"free":            {blockPart: part(blockPart, "Gigabyte Storage Capacity Per Month", "0")},
		"priced per hour": {blockPart: part(blockPart, "Gigabyte Storage Capacity Per Hour", "0.0255")},
	} {
		if _, err := blockVolume(parts); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestPageFloors fails each page with format_changed when it lists too few shapes, GPU shapes or regions.
func TestPageFloors(t *testing.T) {
	shapes := `<table><tr><th>Shape</th><th>OCPU</th><th>Memory (GB)</th></tr><tr><td>BM.Standard.E4.128</td><td>128</td><td>2048</td></tr></table>`
	gpus := `<table><tr><td>Shape</td><td>GPUs</td><td>GPU price per hour</td></tr><tr><td>BM.GPU.H100.8</td><td>8x H100</td><td data-partnumber="B98415"></td></tr></table>`
	regions := `<table><tr><th>Region Identifier</th></tr><tr><td>us-ashburn-1</td></tr></table>`

	if _, err := parseShapes([]byte(shapes)); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("shapes: %v", err)
	}

	if _, err := parseGPURows([]byte(gpus)); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("gpus: %v", err)
	}

	if _, err := parseRegions([]byte(regions)); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("regions: %v", err)
	}
}

func TestFormat(t *testing.T) {
	if a, fErr := format(big.NewRat(1, 8)); fErr != nil || a != "0.125" {
		t.Fatalf("%v %v", a, fErr)
	}

	for _, r := range []*big.Rat{big.NewRat(1, 3), new(big.Rat), big.NewRat(-1, 2)} {
		if _, fErr := format(r); fErr == nil || fErr.Error() != collector.ClassParse {
			t.Errorf("%v: %v", r, fErr)
		}
	}
}
