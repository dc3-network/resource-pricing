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
	got := tables(md)

	if len(got) != 2 || got[0].header[1] != "vcpus (qty.)" || got[0].rows[0][0] != "Standard_D2s_v5" || got[0].rows[0][1] != "2" || number(got[0].rows[0][2]) != 1900 || got[1].rows[0][0] != "Accelerators" {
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
		perGPU     float64
		want       *model.Gpu
	}{
		{"2", 160, 80, &model.Gpu{Model: "A100", Count: 2, VramGib: 80}},
		{"4", 192, 0, &model.Gpu{Model: "A100", Count: 4, VramGib: 48}},
		{"1/4", 8, 32, &model.Gpu{Model: "A100", Fraction: 0.25, VramGib: 8}},
		{"0.5", 12, 0, &model.Gpu{Model: "A100", Fraction: 0.5, VramGib: 12}},
		{"", 8, 0, nil},
		{"1.5", 8, 0, nil},
		{"0/4", 8, 0, nil},
		{"n/a", 8, 0, nil},
	}

	for _, c := range cases {
		if got := gpu(c.qty, c.sizeMemory, "A100", c.perGPU); !proto.Equal(got, c.want) {
			t.Errorf("gpu(%q) = %v; want %v", c.qty, got, c.want)
		}
	}

	for in, want := range map[string]string{"Nvidia PCIe A100 GPU (80GB)": "A100", "Nvidia Tesla T4 GPU (16GB)": "T4", "AMD Instinct MI300X GPU (192GB)": "Instinct MI300X", "AMD Radeon™ Pro V710": "Radeon Pro V710"} {
		if got := gpuModelName(in); got != want {
			t.Errorf("gpuModelName(%q) = %q", in, got)
		}
	}

	for in, want := range map[string]*model.Gpu{"8x H100": {Model: "H100", Count: 8}, "1/2X A10": {Model: "A10", Fraction: 0.5}, "8x 80GB A100 (NVlink)": {Model: "A100", Count: 8}, "0.25": {Fraction: 0.25}, "1 V710": {Model: "V710", Count: 1}, "": nil} {
		if got := (calcOffer{GPU: in}).gpu(); !proto.Equal(got, want) {
			t.Errorf("calculator gpu %q = %v", in, got)
		}
	}
}

func TestResolve(t *testing.T) {
	h100 := &model.Gpu{Model: "H100", Count: 1, VramGib: 94}
	s := &specs{
		docs: &docSizes{base: map[string]spec{"standard_d32s_v3": {vcpu: 32, memoryGiB: 128}, "standard_m176ds_3_v3": {vcpu: 176, memoryGiB: 2794}, "standard_nc40ads_h100_v5": {vcpu: 40, memoryGiB: 320}}, gpus: map[string]*model.Gpu{"standard_nc40ads_h100_v5": h100}},
		calc: map[string]calcOffer{"linux-a1-basic": {Cores: 1, RAM: 1.75}, "linux-nc6-standard": {Cores: 6, RAM: 56, GPU: "1X K80"}, "linux-d2sv5-standard": {Cores: 99, RAM: 99}},
	}
	cases := map[string]spec{
		"Standard_D32s_v3":          {vcpu: 32, memoryGiB: 128},
		"Standard_D32-16s_v3":       {vcpu: 16, memoryGiB: 128},
		"Standard_D32-16s_v3_Promo": {vcpu: 16, memoryGiB: 128},
		"Standard_M176ds-44_3_v3":   {vcpu: 44, memoryGiB: 2794},
		"Standard_NC40ads_H100_v5":  {vcpu: 40, memoryGiB: 320, gpu: h100},
		"Basic_A1":                  {vcpu: 1, memoryGiB: 1.75},
		"Standard_NC6":              {vcpu: 6, memoryGiB: 56, gpu: &model.Gpu{Model: "K80", Count: 1}},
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

// TestFormatChecks fails the source with format_changed when a spec source stops parsing, and with parse_error when a
// listing points outside the documentation.
func TestFormatChecks(t *testing.T) {
	cases := map[string]struct {
		bodies map[string]string
		want   string
	}{
		"calculator lost its offers":    {map[string]string{calculatorURL: `{"offers": {"linux-a1-basic": {"cores": 1, "ram": 1}}}`}, collector.ClassFormat},
		"docs listing empty":            {map[string]string{contentsAPI + docsRoot: `[]`}, collector.ClassFormat},
		"docs listing outside the root": {map[string]string{contentsAPI + docsRoot: `[{"name": "x", "path": "articles/other/x", "type": "dir"}]`}, collector.ClassParse},
		"docs path traversal":           {map[string]string{contentsAPI + docsRoot: `[{"name": "x", "path": "articles/virtual-machines/sizes/../../x", "type": "dir"}]`}, collector.ClassParse},
	}

	for name, c := range cases {
		_, sErr := New(override(t, c.bodies)).(*Collector).fetchSpecs(context.Background())

		if sErr == nil || sErr.Error() != c.want {
			t.Errorf("%s: %v", name, sErr)
		}
	}

	s, sErr := New(collector.NewReplayClient(fixtures)).(*Collector).fetchSpecs(context.Background())

	if sErr != nil || len(s.docs.base) < minDocSizes || len(s.calc) < minCalculatorSizes || len(s.docs.gpus) == 0 {
		t.Fatalf("recorded specs: %v", sErr)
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

	md, _ := c.TrimFixture(req(rawBase+docsRoot+"/x.md"), []byte("---\ntitle: x\n---\n# H\n| a | b |\n|---|---|\n| 1 | 2 |\ntext\n\n[!INCLUDE [s](./includes/x-specs.md)]\nmore\n| c |\n"))

	if string(md) != "| a | b |\n|---|---|\n| 1 | 2 |\n\n[!INCLUDE [s](./includes/x-specs.md)]\n\n| c |\n" {
		t.Fatalf("markdown: %q", md)
	}

	listing, _ := c.TrimFixture(req(contentsAPI+docsRoot), []byte(`[{"name": "a", "path": "p", "type": "dir", "sha": "x", "_links": {}}]`))

	if string(listing) != `[{"name":"a","path":"p","type":"dir"}]` {
		t.Fatalf("listing: %s", listing)
	}

	if page, _ := c.TrimFixture(req(endpoint), []byte("raw")); string(page) != "raw" {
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
