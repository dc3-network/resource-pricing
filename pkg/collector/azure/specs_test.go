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

package azure

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const fixtures = "../../../testdata/azure"

func TestTablesAndCells(t *testing.T) {
	md := "intro\n| Size Name | vCPUs (Qty.) | Memory (GiB) |\n| --- | --- | --- |\n| [Standard_D2s_v5](x.md) | 2<sup>1</sup> | **1,900** |\nprose\n| Part | Qty |\n|---|---|\n| Accelerators | 8 |"
	got := docTables(md)

	if len(got) != 2 || got[0].Header[1] != "vcpus (qty.)" || got[0].Column("vcpu") != 1 || got[0].Rows[0][0] != "Standard_D2s_v5" || got[0].Rows[0][1] != "2" || collector.Number(got[0].Rows[0][2]) != 1900 || got[1].Rows[0][0] != "Accelerators" {
		t.Fatalf("tables: %#v", got)
	}

	for in, want := range map[string]string{"Standard_D2s_v5": "standard_d2s_v5", "Basic_A1": "basic_a1", "A8": "standard_a8", "Standard D2 v5": "standard_d2_v5"} {
		if got, ok := normalizeSize(in); !ok || got != want {
			t.Errorf("normalizeSize(%q) = %q, %v", in, got, ok)
		}
	}

	for _, in := range []string{"Size", "None", "Constrained", ""} {
		if _, ok := normalizeSize(in); ok {
			t.Errorf("normalizeSize(%q) accepted", in)
		}
	}
}

func TestGpuParsing(t *testing.T) {
	cases := []struct {
		qty        string
		sizeMemory float64
		perGPU     memorySize
		want       *model.Gpu
	}{
		{"2", 160, memorySize{amount: 80, unit: collector.GB}, &model.Gpu{Model: "A100", Count: 2, VramGb: 80}},
		{"4", 192, memorySize{}, &model.Gpu{Model: "A100", Count: 4, VramGb: 48}},
		{"1/4", 8, memorySize{amount: 32, unit: collector.GB}, &model.Gpu{Model: "A100", Fraction: 0.25, VramGb: 8}},
		{"0.5", 12, memorySize{}, &model.Gpu{Model: "A100", Fraction: 0.5, VramGb: 12}},
		{"", 8, memorySize{}, nil},
		{"1.5", 8, memorySize{}, nil},
		{"0/4", 8, memorySize{}, nil},
		{"n/a", 8, memorySize{}, nil},
	}

	for _, c := range cases {
		if got := gpu(c.qty, c.sizeMemory, "A100", c.perGPU); !proto.Equal(got, c.want) {
			t.Errorf("gpu(%q) = %v; want %v", c.qty, got, c.want)
		}
	}

	for in, want := range map[string]string{"Nvidia PCIe A100 GPU (80GB)": "A100", "Nvidia Tesla T4 GPU (16GB)": "T4", "AMD Instinct MI300X GPU (192GB)": "MI300X", "AMD Radeon™ Pro V710": "V710"} {
		if got := collector.GPUModel(in); got != want {
			t.Errorf("GPUModel(%q) = %q", in, got)
		}
	}

	calculator := map[string]*model.Gpu{
		"8x H100":               {Model: "H100", Count: 8},
		"1/2X A10":              {Model: "A10", Fraction: 0.5},
		"8x 80GB A100 (NVlink)": {Model: "A100", Count: 8, VramGb: 80},
		"1x MI25 (16GB VRAM)":   {Model: "MI25", Count: 1, VramGb: 16},
		"1/8th MI25 (2GB VRAM)": {Model: "MI25", Fraction: 0.125, VramGb: 2},
		"1/4th MI25 (4GB VRAM)": {Model: "MI25", Fraction: 0.25, VramGb: 4},
		"0.25":                  {Fraction: 0.25},
		"1 V710":                {Model: "V710", Count: 1},
		"":                      nil,
	}

	for in, want := range calculator {
		if got := (calcOffer{GPU: in}).gpu(); !proto.Equal(got, want) {
			t.Errorf("calculator gpu %q = %v", in, got)
		}
	}
}

func TestResolve(t *testing.T) {
	h100 := &model.Gpu{Model: "H100", Count: 1, VramGb: 94}
	s := &specs{
		docs: &docSizes{base: map[string]spec{"standard_d32s_v3": {vcpu: 32, memoryGiB: 128}, "standard_m176ds_3_v3": {vcpu: 176, memoryGiB: 2794}, "standard_nc40ads_h100_v5": {vcpu: 40, memoryGiB: 320}, "standard_nd40rs_v2": {vcpu: 40, memoryGiB: 672}, "standard_nv4as_v4": {vcpu: 4, memoryGiB: 14}}, gpus: map[string]*model.Gpu{"standard_nc40ads_h100_v5": h100}, accelMemory: map[string]float64{"standard_nd40rs_v2": 256, "standard_nv4as_v4": 2}},
		calc: map[string]calcOffer{"linux-a1-basic": {Cores: 1, RAM: 1.75}, "linux-nc6-standard": {Cores: 6, RAM: 56, GPU: "1X K80"}, "linux-d2sv5-standard": {Cores: 99, RAM: 99}, "linux-nd40rsv2-standard": {Cores: 40, RAM: 672, GPU: "8X V100 (NVlink)"}, "linux-nv4asv4-standard": {Cores: 4, RAM: 14, GPU: "1/8th MI25"}},
	}
	cases := map[string]spec{
		"Standard_D32s_v3":          {vcpu: 32, memoryGiB: 128},
		"Standard_D32-16s_v3":       {vcpu: 16, memoryGiB: 128},
		"Standard_D32-16s_v3_Promo": {vcpu: 16, memoryGiB: 128},
		"Standard_M176ds-44_3_v3":   {vcpu: 44, memoryGiB: 2794},
		"Standard_NC40ads_H100_v5":  {vcpu: 40, memoryGiB: 320, gpu: h100},
		"Basic_A1":                  {vcpu: 1, memoryGiB: 1.75},
		// The calculator's count divides a documented accelerator memory that has no count of its own.
		"Standard_NC6":       {vcpu: 6, memoryGiB: 56, gpu: &model.Gpu{Model: "K80", Count: 1}},
		"Standard_ND40rs_v2": {vcpu: 40, memoryGiB: 672, gpu: &model.Gpu{Model: "V100", Count: 8, VramGb: 32}},
		// a partition has no count to divide by
		"Standard_NV4as_v4": {vcpu: 4, memoryGiB: 14, gpu: &model.Gpu{Model: "MI25", Fraction: 0.125}},
	}

	for sku, want := range cases {
		got, ok := s.resolve(sku)

		if !ok || got.vcpu != want.vcpu || got.memoryGiB != want.memoryGiB || !proto.Equal(got.gpu, want.gpu) {
			t.Errorf("%s: %+v, %v", sku, got, ok)
		}
	}

	for _, sku := range []string{"Standard_X1", "Standard_X32-16s_v3", "D160avdsv7", "Standard_D32-0s_v3"} {
		if _, ok := s.resolve(sku); ok {
			t.Errorf("%s resolved", sku)
		}
	}

	if calculatorKey("Standard_D2s_v5") != "linux-d2sv5-standard" || calculatorKey("Basic_A1") != "linux-a1-basic" || calculatorKey("D160avdsv7") != "" {
		t.Fatal("calculatorKey")
	}
}

func TestParseCalculator(t *testing.T) {
	got, pErr := parseCalculator(strings.NewReader(`{"regions": [{"slug": "x"}], "offers": {"linux-a1-basic": {"cores": 1, "ram": 1.75, "prices": {"perhour": {}}}, "windows-a1-basic": {"cores": 1, "ram": 1.75}, "linux-nc6-standard": {"cores": 6, "ram": 56, "gpu": "1X K80"}}, "skus": {}}`))

	if pErr != nil || len(got) != 2 || got["linux-a1-basic"].RAM != 1.75 || got["linux-nc6-standard"].GPU != "1X K80" {
		t.Fatalf("got %v, %v", got, pErr)
	}

	// Parsing stops at the end of the offers: what follows is never read.
	if early, eErr := parseCalculator(strings.NewReader(`{"offers": {"linux-a1-basic": {"cores": 1, "ram": 1.75}}, "skus": {not json`)); eErr != nil || len(early) != 1 {
		t.Fatalf("early return: %v, %v", early, eErr)
	}

	if none, nErr := parseCalculator(strings.NewReader(`{"regions": []}`)); nErr != nil || len(none) != 0 {
		t.Fatalf("no offers: %v, %v", none, nErr)
	}

	for _, bad := range []string{`[]`, `{"offers": []}`, `{"offers": {"linux-a": 5}}`, `{"offers": {`, ``} {
		if _, err := parseCalculator(strings.NewReader(bad)); err == nil || err.Error() != collector.ClassDecode {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestWithResources(t *testing.T) {
	s := &specs{docs: &docSizes{base: map[string]spec{"standard_d2_v5": {vcpu: 2, memoryGiB: 8}, "standard_nc6": {vcpu: 6, memoryGiB: 56}}, gpus: map[string]*model.Gpu{}}, calc: map[string]calcOffer{}}
	mk := func(sku string) *model.CloudOffer {
		o, _ := offer(row(sku, "1"))

		return o
	}
	offers := []*model.CloudOffer{mk("Standard_D2_v5"), mk("Standard_D2_v5"), mk("Standard_D2_v5"), mk("Standard_D2_v5"), mk("Standard_D2_v5"), mk("Standard_D2_v5"), mk("Standard_D2_v5"), mk("Standard_D2_v5"), mk("Standard_D2_v5"), mk("Standard_Unknown")}
	got, rErr := withResources(offers, s)

	if rErr != nil || len(got) != 9 || got[0].GetResources().GetVcpu() != 2 {
		t.Fatalf("got %d, %v", len(got), rErr)
	}

	// A GPU size without a documented GPU is dropped like a size without specs; two of ten missing is under 90% coverage.
	if _, err := withResources(append(offers[:8:8], mk("Standard_NC6"), mk("Standard_Unknown")), s); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("coverage: %v", err)
	}
}

// override writes fixtures for the given URLs into a directory that replay reads before those in fallback.
func override(t *testing.T, bodies map[string]string, fallback ...string) *collector.HTTPClient {
	t.Helper()

	dir := t.TempDir()

	for u, body := range bodies {
		req, _ := http.NewRequest(http.MethodGet, u, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return collector.NewReplayClient(append([]string{dir}, fallback...)...)
}

// recordedSha is the docs commit the fixtures were recorded at.
func recordedSha(t *testing.T) string {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, headRef, nil)
	b, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

	if rErr != nil {
		t.Fatal(rErr)
	}

	var r ref

	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}

	return r.Object.SHA
}

// TestFormatChecks fails the source with format_changed when a spec source stops parsing, with parse_error when a
// listing points outside the documentation, and with the HTTP status of a page that cannot be read.
func TestFormatChecks(t *testing.T) {
	sha := recordedSha(t)
	fake := strings.Repeat("0", 40)
	head := `{"object": {"sha": "` + fake + `", "type": "commit"}}`
	listing := func(paths ...string) map[string]string {
		entries := make([]string, len(paths))

		for i, p := range paths {
			entries[i] = `{"path": "` + p + `", "mode": "100644", "type": "blob"}`
		}

		return map[string]string{headRef: head, treeURL(fake): `{"truncated": false, "tree": [` + strings.Join(entries, ",") + `]}`}
	}
	cases := map[string]struct {
		bodies map[string]string
		want   string
	}{
		"calculator lost its offers":    {map[string]string{calculatorURL: `{"offers": {"linux-a1-basic": {"cores": 1, "ram": 1}}}`}, collector.ClassFormat},
		"docs listing empty":            {listing(), collector.ClassFormat},
		"docs listing truncated":        {map[string]string{headRef: head, treeURL(fake): `{"truncated": true, "tree": []}`}, collector.ClassFormat},
		"docs listing outside the root": {listing("../../other/x.md"), collector.ClassParse},
		"docs path traversal":           {listing("gpu-accelerated/../../../x.md"), collector.ClassParse},
		"head is not a commit":          {map[string]string{headRef: `{"object": {"sha": "` + fake + `", "type": "tag"}}`}, collector.ClassParse},
		"head sha unsafe":               {map[string]string{headRef: `{"object": {"sha": "../../x", "type": "commit"}}`}, collector.ClassParse},
		// The first page is recorded; the second is not, a 404 that fails the source.
		"page missing mid-listing": {map[string]string{treeURL(sha): `{"truncated": false, "tree": [{"path": "compute-optimized/f-family.md", "mode": "100644", "type": "blob"}, {"path": "compute-optimized/zz-missing.md", "mode": "100644", "type": "blob"}]}`}, "http_status 404"},
	}

	for name, c := range cases {
		_, sErr := New(override(t, c.bodies, fixtures)).(*Collector).fetchSpecs(context.Background())

		if sErr == nil || sErr.Error() != c.want {
			t.Errorf("%s: %v", name, sErr)
		}
	}

	// Too few documented sizes fail before the calculator is requested: it is not in this replay, so a request would be a 404.
	if _, sErr := New(override(t, listing())).(*Collector).fetchSpecs(context.Background()); sErr == nil || sErr.Error() != collector.ClassFormat {
		t.Errorf("docs checked first: %v", sErr)
	}

	s, sErr := New(collector.NewReplayClient(fixtures)).(*Collector).fetchSpecs(context.Background())

	if sErr != nil || len(s.docs.base) < minDocSizes || len(s.calc) < minCalculatorSizes || len(s.docs.gpus) == 0 {
		t.Fatalf("recorded specs: %v", sErr)
	}

	// NVv3 counts each GPU of a two-GPU M60 board: its include's 16 GB is the board's, the size table's 8 GB per GPU holds.
	want := map[string]*model.Gpu{
		"standard_nv12s_v3":              {Model: "M60", Count: 1, VramGb: 8},
		"standard_nv24s_v3":              {Model: "M60", Count: 2, VramGb: 8},
		"standard_nv48s_v3":              {Model: "M60", Count: 4, VramGb: 8},
		"standard_nv24":                  {Model: "M60", Count: 2, VramGb: 16},
		"standard_nd96amsr_a100_v4":      {Model: "A100", Count: 8, VramGb: 80},
		"standard_nd96isr_mi300x_v5":     {Model: "MI300X", Count: 8, VramGb: 192},
		"standard_nd128isr_ndr_gb200_v6": {Model: "GB200", Count: 4, VramGb: 206.158430208},
		"standard_nd128isr_gb300_v6":     {Model: "B300", Count: 4, VramGb: 288},
	}

	for size, g := range want {
		if !proto.Equal(s.docs.gpus[size], g) {
			t.Errorf("%s: %v", size, s.docs.gpus[size])
		}
	}

	if nd, ok := s.resolve("Standard_ND40rs_v2"); !ok || !proto.Equal(nd.gpu, &model.Gpu{Model: "V100", Count: 8, VramGb: 32}) {
		t.Errorf("Standard_ND40rs_v2: %v", nd.gpu)
	}
}

// TestReadPage reads a page's sizes and the GPU of its specs include, at the base it is given.
func TestReadPage(t *testing.T) {
	base := rawRepo + strings.Repeat("1", 40) + "/"
	dir := docsRoot + "/gpu-accelerated/"
	sizes := "| Size Name | vCPUs (Qty.) | Memory (GiB) |\n| --- | --- | --- |\n| Standard_X8 | 8 | 64 |\n| Standard_X16 | 16 | 128 |\n| Standard_X32 | 32 | 256 |\n"
	accel := "\n| Size Name | Accelerators (Qty.) | Accelerator-Memory (GB) |\n| --- | --- | --- |\n"
	specInc := "[!INCLUDE [specs](./includes/x-series-specs.md)]\n"
	include := func(desc string) string {
		return "| Part | Quantity | Specs |\n|---|---|---|\n| Accelerators | 1 - 4 GPUs | " + desc + " |\n"
	}
	cases := map[string]struct {
		page, include, summary string
		want                   map[string]*model.Gpu
	}{
		// per-size figures are totals: the include's per-GPU memory
		"totals": {sizes + accel + "| Standard_X8 | 1/2 | 40 |\n| Standard_X16 | 1 | 80 |\n| Standard_X32 | 4 | 320 |\n" + specInc, include("Nvidia H100 GPU (80GB)"), "", map[string]*model.Gpu{"standard_x8": {Model: "H100", Fraction: 0.5, VramGb: 40}, "standard_x16": {Model: "H100", Count: 1, VramGb: 80}, "standard_x32": {Model: "H100", Count: 4, VramGb: 80}}},
		// a per-size figure that is the per-GPU memory
		"per gpu": {sizes + accel + "| Standard_X32 | 8 | 80 |\n" + specInc, include("Nvidia A100 GPU (80GB)"), "", map[string]*model.Gpu{"standard_x32": {Model: "A100", Count: 8, VramGb: 80}}},
		// a row contradicting the include: the per-size figures divided by the count, on every row of the page
		"board memory": {sizes + accel + "| Standard_X8 | 1 | 8 |\n| Standard_X16 | 2 | 16 |\n| Standard_X32 | 4 | 32 |\n" + specInc, include("Nvidia Tesla M60 GPU (16GB)"), "", map[string]*model.Gpu{"standard_x8": {Model: "M60", Count: 1, VramGb: 8}, "standard_x16": {Model: "M60", Count: 2, VramGb: 8}, "standard_x32": {Model: "M60", Count: 4, VramGb: 8}}},
		// an architecture in the include gives way to the GPU its summary names
		"stated model":    {sizes + accel + "| Standard_X32 | 4 | 192 |\n[!INCLUDE [summary](./includes/x-series-summary.md)]\n" + specInc, include("Nvidia Blackwell GPU (192 GiB)"), "These VMs leverage the NVIDIA GB200 Tensor Core GPUs, built on Blackwell.\n", map[string]*model.Gpu{"standard_x32": {Model: "GB200", Count: 4, VramGb: 206.158430208}}},
		"no stated model": {sizes + accel + "| Standard_X32 | 4 | 192 |\n" + specInc, include("Nvidia Blackwell GPU (192 GiB)"), "", map[string]*model.Gpu{"standard_x32": {Model: "Blackwell", Count: 4, VramGb: 206.158430208}}},
	}

	for name, c := range cases {
		bodies := map[string]string{base + dir + "x-series.md": c.page, base + dir + "includes/x-series-specs.md": c.include}

		if c.summary != "" {
			bodies[base+dir+"includes/x-series-summary.md"] = c.summary
		}

		docs := &docSizes{base: map[string]spec{}, gpus: map[string]*model.Gpu{}, accelMemory: map[string]float64{}}

		if err := New(override(t, bodies)).(*Collector).readPage(context.Background(), base, dir+"x-series.md", docs); err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if len(docs.base) != 3 || docs.base["standard_x32"].memoryGiB != 256 || len(docs.gpus) != len(c.want) {
			t.Errorf("%s: %v %v", name, docs.base, docs.gpus)
		}

		for size, g := range c.want {
			if !proto.Equal(docs.gpus[size], g) {
				t.Errorf("%s: %s = %v", name, size, docs.gpus[size])
			}
		}
	}

	// A row with accelerator memory but no count keeps the memory for the calculator's count; no include is read.
	docs := &docSizes{base: map[string]spec{}, gpus: map[string]*model.Gpu{}, accelMemory: map[string]float64{}}
	noCount := map[string]string{base + dir + "y.md": sizes + accel + "| Standard_X32 |  | 256 |\n" + specInc}

	if err := New(override(t, noCount)).(*Collector).readPage(context.Background(), base, dir+"y.md", docs); err != nil || docs.accelMemory["standard_x32"] != 256 || len(docs.gpus) != 0 {
		t.Fatalf("no count: %v %v %v", err, docs.accelMemory, docs.gpus)
	}
}

// TestReadPageMemoryUnit converts memory from the unit its header states and fails on a header that states none.
func TestReadPageMemoryUnit(t *testing.T) {
	base := rawRepo + strings.Repeat("1", 40) + "/"
	dir := docsRoot + "/memory-optimized/"
	cases := map[string]float64{"Memory (GiB)": 16, "Memory: GiB": 16, "Memory (GB)": 14.901161193847656}

	for header, want := range cases {
		page := "| Size Name | vCPUs (Qty.) | " + header + " | Memory Bandwidth (GB/s) |\n| --- | --- | --- | --- |\n| Standard_E2s_v5 | 2 | 16 | 50 |\n"
		docs := &docSizes{base: map[string]spec{}, gpus: map[string]*model.Gpu{}, accelMemory: map[string]float64{}}

		if err := New(override(t, map[string]string{base + dir + "e.md": page})).(*Collector).readPage(context.Background(), base, dir+"e.md", docs); err != nil || docs.base["standard_e2s_v5"].memoryGiB != want {
			t.Errorf("%s: %v %v", header, err, docs.base)
		}
	}

	docs := &docSizes{base: map[string]spec{}, gpus: map[string]*model.Gpu{}, accelMemory: map[string]float64{}}
	unitless := map[string]string{base + dir + "e.md": "| Size Name | vCPUs (Qty.) | Memory |\n| --- | --- | --- |\n| Standard_E2s_v5 | 2 | 16 |\n"}

	if err := New(override(t, unitless)).(*Collector).readPage(context.Background(), base, dir+"e.md", docs); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("unitless memory header: %v", err)
	}
}

func TestTrimFixture(t *testing.T) {
	c := &Collector{}
	req := func(u string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, u, nil)

		return r
	}

	calc, cErr := c.TrimFixture(req(calculatorURL), []byte(`{"regions": [], "offers": {"linux-a1-basic": {"cores": 1, "ram": 1.75, "prices": {"perhour": {"x": {"value": 1}}}}, "windows-a1-basic": {"cores": 1}}}`))

	if cErr != nil || string(calc) != `{"offers":{"linux-a1-basic":{"cores":1,"ram":1.75}}}` {
		t.Fatalf("calculator: %s %v", calc, cErr)
	}

	md, _ := c.TrimFixture(req(rawRepo+strings.Repeat("0", 40)+"/"+docsRoot+"/x.md"), []byte("---\ntitle: x\n---\n# H\n| a | b |\n|---|---|\n| 1 | 2 |\ntext\n\n[!INCLUDE [s](./includes/x-specs.md)]\nmore\n| c |\nIt has four NVIDIA Blackwell B300 GPUs.\n"))

	if string(md) != "| a | b |\n|---|---|\n| 1 | 2 |\n\n[!INCLUDE [s](./includes/x-specs.md)]\n\n| c |\nIt has four NVIDIA Blackwell B300 GPUs.\n" {
		t.Fatalf("markdown: %q", md)
	}

	head, _ := c.TrimFixture(req(headRef), []byte(`{"ref": "refs/heads/main", "node_id": "x", "object": {"sha": "abc", "type": "commit", "url": "u"}}`))

	if string(head) != `{"object":{"sha":"abc","type":"commit"}}` {
		t.Fatalf("ref: %s", head)
	}

	listing, _ := c.TrimFixture(req(treeURL("abc")), []byte(`{"sha": "t", "url": "u", "tree": [{"path": "a/b.md", "mode": "100644", "type": "blob", "sha": "x", "size": 1, "url": "u"}], "truncated": false}`))

	if string(listing) != `{"truncated":false,"tree":[{"path":"a/b.md","mode":"100644","type":"blob"}]}` {
		t.Fatalf("listing: %s", listing)
	}

	if body, _ := c.TrimFixture(req(endpoint), []byte("raw")); string(body) != "raw" {
		t.Fatal("price page trimmed")
	}
}

func TestGithubHeader(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")

	if githubHeader() != nil {
		t.Fatal("header without a token")
	}

	t.Setenv("GITHUB_TOKEN", "abc")

	if githubHeader().Get("Authorization") != "Bearer abc" {
		t.Fatal("token not sent")
	}
}
