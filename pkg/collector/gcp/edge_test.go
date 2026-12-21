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

package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// jspbCell, jspbRow, jspbView and jspbTable build the page's embedded JSPB as observed (see page.go).
func jspbCell(text string) any {
	return []any{1, 1, nil, []any{nil, []any{nil, text}}, 1}
}

func jspbRow(texts ...string) any {
	cells := make([]any, len(texts))

	for i, s := range texts {
		cells[i] = jspbCell(s)
	}

	return []any{cells}
}

func jspbView(label string, header []string, rows ...[]string) any {
	body := make([]any, len(rows))

	for i, r := range rows {
		body[i] = jspbRow(r...)
	}

	return []any{[]any{jspbRow(header...)}, body, label, []any{3}}
}

// jspbMonthly is a monthly view ([2]).
func jspbMonthly(label string, header []string, rows ...[]string) any {
	view := jspbView(label, header, rows...).([]any)
	view[3] = []any{2}

	return view
}

func jspbTable(title string, views ...any) any {
	return []any{[]any{1, 2, 3}, []any{"Iowa (us-central1)"}, []any{}, views, []any{3, 2}, nil, nil, title}
}

// pageHTML renders a page whose rendered tables select region and show cells, with the tables nested as on the real pages.
func pageHTML(region string, cells []string, tables ...any) []byte {
	data, _ := json.Marshal([]any{[]any{40, []any{"x", "en"}, []any{[]any{32, map[string]any{"10000": []any{1, 2}}, tables}}}})
	var b strings.Builder

	b.WriteString(`<div role="option" aria-selected="true" data-value="` + region + `"></div>`)

	for _, c := range cells {
		b.WriteString("<td>" + c + "</td>")
	}

	b.WriteString(`<script class="ds:0">AF_initDataCallback({key: 'ds:0', hash: '1', data:` + string(data) + `, sideChannel: {}});</script>`)

	return []byte(b.String())
}

var standard = []string{"<p>Machine type</p>", "<p>Virtual CPUs</p>", "<p>Memory</p>", "<p>Default<sup>*</sup> (USD)</p>"}

func TestParsePageReadsTables(t *testing.T) {
	tables := []any{
		jspbTable("e2-standard-machine-types",
			jspbView("Iowa (us-central1)", standard, []string{"<p>e2-standard-2</p>", "<p>2</p>", "<p>8 GiB</p>", "$0.06701142 / 1 hour"}, []string{"<p>e2-standard-4</p>", "4", "5,952 GiB", "N/A"}),
			jspbView("Belgium (europe-west1)", standard, []string{"<p>e2-standard-2</p>", "2", "8 GiB", "$0.07371546 / 1 hour"}),
			// monthly prices, a monthly view ([2]) whatever its cells, and an unknown region are not read
			jspbView("Belgium (europe-west1)", standard, []string{"e2-standard-2", "2", "8 GiB", "$53.85 / 1 month"}),
			jspbMonthly("Oregon (us-west1)", standard, []string{"e2-standard-2", "2", "8 GiB", "$0.07 / 1 hour"}),
			jspbView("Worldwide (global)", standard, []string{"e2-standard-2", "2", "8 GiB", "$1 / 1 hour"}),
		),
		jspbTable("n1-shared-core-machine-types", jspbView("Iowa (us-central1)", []string{"Machine type", "vCPUs", "Memory (GiB)", "Price (USD) *"}, []string{"f1-micro", "0.2", "0.60 GiB", "$0.0076 / 1 hour"}, []string{"c4n-standard-2", "2", "7", "$1,234.5 / 1 hour"}, []string{"m9-megamem-2", "2", "1 TB", "$1 / 1 hour"}, []string{"m9-megamem-4", "-", "8 GiB", "$1 / 1 hour"})),
		jspbTable("", jspbView("Iowa (us-central1)", []string{"VM Shape", "Cores", "Memory", "Local SSD", "Default* (USD)"}, []string{"z3-highmem-14-standardlssd", "14", "112 GiB", "3,000 GiB", "$1.769304123 / 1 hour"}, []string{"h4d-standard-192", "192", "720 GiB", "-", "$7.85376 / 1 hour"}, []string{"c4n-highcpu-4", "4", "8", "-", "$0.5 / 1 hour"})),
		// the on-demand column is only in the view with commitment columns; group headings and N/A are skipped
		jspbTable("", jspbView("Iowa (us-central1)", []string{"Machine type", "GPU", "Components", "Price (USD)", "DWS Flex-start price (USD)"},
			[]string{"<p><b>G4 Standard</b></p>", "", "", "", ""},
			[]string{"g4-standard-6", "NVIDIA RTX PRO 6000", "<p>GPUs: 1/8</p><p>vCPUs: 6</p><p>Memory: 22GiB</p>", "$0.64688 / 1 hour", "$0.35 / 1 hour"},
			[]string{"a3-highgpu-8g", "<p>Nvidia H100</p>", "<p>GPUs: 8</p><p>vCPUs: 208</p><p>Memory: 1,871GB</p><p>SSD: 6,000 GiB</p>", "<p>$88.490000119 / 1 hour</p>", "N/A"},
			[]string{"a4-highgpu-8g", "Nvidia B200", "GPUs: 8 vCPUs: 224 Memory: 3,968GB", "<p>N/A</p>", "$64.44 / 1 hour"},
			[]string{"x9-gpu-1g", "", "GPUs: 1 vCPUs: 8 Memory: 8GiB", "$1 / 1 hour", ""},
			// a count is whole or a partition of one GPU
			[]string{"x9-gpu-3h", "Nvidia L4", "GPUs: 3/2 vCPUs: 12 Memory: 48GiB", "$1 / 1 hour", ""},
		)),
		jspbTable("n2-custom-vcpus-and-memory", jspbView("Iowa (us-central1)", []string{"Item", "Default* (USD)"}, []string{"Custom vCPUs", "$0.03319155 / 1 hour"}, []string{"Custom Memory", "$0.00444885 / 1 gibibyte hour"}, []string{"Extended memory", "$0.00955 / 1 gibibyte hour"}, []string{"Sole-tenant premium", "$0.01 / 1 hour"})),
		jspbTable("n4-custom-vcpus-and-memory", jspbView("Iowa (us-central1)", []string{"Item", "Default* (USD)"}, []string{"Custom vCPUse", "$0.03275 / 1 gibibyte hour"}, []string{"Custom Memory", "$0.003717 / 1 hour"})),
		jspbTable("", jspbView("Iowa (us-central1)", []string{"Model", "GPUs", "GPU memory", "GPU price (USD)"}, []string{"NVIDIA RTX PRO 6000 Virtual Workstation", "1 GPU", "96 GB GDDR7", "$1.09565 / 1 hour"}, []string{"2 GPUs", "192 GB GDDR7"}, []string{"NVIDIA T4", "2 GPUs", "32 GB GDDR6", "$0.7 / 1 hour"})),
		// sole-tenant nodes have no vCPU or memory columns
		jspbTable("", jspbView("Iowa (us-central1)", []string{"Machine type", "Default* (USD)"}, []string{"c3-node-176-352", "$8.2330336 / 1 hour"})),
		// arrays that only look like a table
		[]any{[]any{1}, []any{"a"}, nil, []any{"not an entry"}},
		[]any{[]any{1}, []any{"a"}, nil, []any{}},
	}
	p, pErr := parsePage(pageHTML("Iowa (us-central1)", nil, tables...), nil)

	if pErr != nil {
		t.Fatal(pErr)
	}

	got := map[string]instance{}

	for _, in := range p.instances {
		got[in.region+":"+in.sku] = in
	}

	want := map[string]instance{
		"us-central1:e2-standard-2":              {region: "us-central1", sku: "e2-standard-2", amount: "0.06701142", cell: "$0.06701142 / 1 hour", vcpu: 2, memoryGiB: 8},
		"europe-west1:e2-standard-2":             {region: "europe-west1", sku: "e2-standard-2", amount: "0.07371546", cell: "$0.07371546 / 1 hour", vcpu: 2, memoryGiB: 8},
		"us-central1:f1-micro":                   {region: "us-central1", sku: "f1-micro", amount: "0.0076", cell: "$0.0076 / 1 hour", vcpu: 0.2, memoryGiB: 0.6},
		"us-central1:c4n-standard-2":             {region: "us-central1", sku: "c4n-standard-2", amount: "1234.5", cell: "$1,234.5 / 1 hour", vcpu: 2, memoryGiB: 7},
		"us-central1:z3-highmem-14-standardlssd": {region: "us-central1", sku: "z3-highmem-14-standardlssd", amount: "1.769304123", cell: "$1.769304123 / 1 hour", vcpu: 14, memoryGiB: 112, storageGB: 3221.225472},
		"us-central1:h4d-standard-192":           {region: "us-central1", sku: "h4d-standard-192", amount: "7.85376", cell: "$7.85376 / 1 hour", vcpu: 192, memoryGiB: 720},
		"us-central1:g4-standard-6":              {region: "us-central1", sku: "g4-standard-6", amount: "0.64688", cell: "$0.64688 / 1 hour", vcpu: 6, memoryGiB: 22, gpuModel: "RTX PRO 6000", gpuCount: 0.125, gpu: true},
		"us-central1:a3-highgpu-8g":              {region: "us-central1", sku: "a3-highgpu-8g", amount: "88.490000119", cell: "<p>$88.490000119 / 1 hour</p>", vcpu: 208, memoryGiB: 1742.5045371055603, storageGB: 6442.450944, gpuModel: "H100", gpuCount: 8, gpu: true},
		// a bare figure under a plain "Memory" header is in GB, as the machine type documentation states it
		"us-central1:c4n-highcpu-4": {region: "us-central1", sku: "c4n-highcpu-4", amount: "0.5", cell: "$0.5 / 1 hour", vcpu: 4, memoryGiB: 7.450580596923828},
	}

	if len(got) != len(want) || len(p.instances) != len(want) {
		t.Errorf("got %d instances: %v", len(p.instances), got)
	}

	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %+v", k, got[k])
		}
	}

	wantComponents := []component{{region: "us-central1", family: "n2", amount: "0.03319155"}, {region: "us-central1", family: "n2", memory: true, amount: "0.00444885"}, {region: "us-central1", family: "n4", memory: true, amount: "0.003717"}}

	if len(p.components) != len(wantComponents) {
		t.Fatalf("components: %+v", p.components)
	}

	for i, c := range wantComponents {
		if p.components[i] != c {
			t.Errorf("component %d: %+v", i, p.components[i])
		}
	}

	if len(p.vram) != 1 || p.vram["RTX PRO 6000"] != 96 || p.region != "us-central1" {
		t.Errorf("vram %v, region %s", p.vram, p.region)
	}
}

func TestParsePageFormatChecks(t *testing.T) {
	prices := jspbTable("", jspbView("Iowa (us-central1)", standard, []string{"e2-standard-2", "2", "8 GiB", "$0.06701142 / 1 hour"}))
	good := pageHTML("Iowa (us-central1)", nil, prices)
	marker := func(label string) []byte {
		return []byte(`<div role="option" aria-selected="true" data-value="` + label + `"></div>`)
	}
	// a table that lists machine types with hourly prices but whose columns are not read, beside one that is
	unread := jspbTable("n2-standard-machine-types", jspbView("Iowa (us-central1)", []string{"Machine type", "Threads", "Memory", "Default* (USD)"}, []string{"n2-standard-2", "2", "8 GiB", "$0.097118 / 1 hour"}))
	pages := map[string][]byte{
		"truncated data":          good[:bytes.Index(good, []byte("sideChannel"))-40],
		"invalid data":            bytes.Replace(good, []byte(`"Iowa (us-central1)",[`), []byte(`"Iowa (us-central1)",[,`), 1),
		"no region selected":      pageHTML("", nil, prices),
		"unknown region selected": pageHTML("Iowa", nil, prices),
		"two regions selected":    append(marker("Belgium (europe-west1)"), good...),
		"table not read":          pageHTML("Iowa (us-central1)", nil, prices, unread),
	}

	for name, b := range pages {
		if _, pErr := parsePage(b, nil); pErr == nil || pErr.Error() != collector.ClassFormat {
			t.Errorf("%s: got %v", name, pErr)
		}
	}

	if _, pErr := parsePage(append(marker("Iowa (us-central1)"), good...), nil); pErr != nil {
		t.Errorf("one region selected twice: %v", pErr)
	}

	// Pages without machine types, such as other prices the overview links, have no records and need no region.
	gpus := jspbTable("", jspbView("Iowa (us-central1)", []string{"Model", "GPUs", "GPU memory", "GPU price (USD)"}, []string{"NVIDIA T4", "1 GPU", "16 GB GDDR6", "$0.35 / 1 hour"}))
	soleTenant := jspbTable("", jspbView("Iowa (us-central1)", []string{"Machine type", "Default* (USD)"}, []string{"c3-node-176-352", "$8.2330336 / 1 hour"}))

	for name, b := range map[string][]byte{"no embedded data": bytes.ReplaceAll(good, []byte("AF_initDataCallback"), []byte("Other")), "other prices": pageHTML("", nil, gpus, soleTenant)} {
		if p, pErr := parsePage(b, nil); pErr != nil || len(p.instances) != 0 || p.region != "" {
			t.Errorf("%s: got %v, %v", name, p, pErr)
		}
	}
}

func TestCrossCheck(t *testing.T) {
	prices := jspbTable("", jspbView("Iowa (us-central1)", standard, []string{"e2-standard-2", "2", "8 GiB", "$0.06701142 / 1 hour"}), jspbView("Belgium (europe-west1)", standard, []string{"e2-standard-2", "2", "8 GiB", "$0.07371546 / 1 hour"}))
	cases := map[string]struct {
		region string
		cells  []string
		ok     bool
	}{
		"shown":                     {"Iowa (us-central1)", []string{"$0.06701142 / 1 hour"}, true},
		"another price shown":       {"Iowa (us-central1)", []string{"$0.07371546 / 1 hour"}, false},
		"nothing in the region":     {"Oregon (us-west1)", []string{"$0.06701142 / 1 hour"}, false},
		"other region's price only": {"Belgium (europe-west1)", []string{"$0.06701142 / 1 hour"}, false},
	}

	for name, c := range cases {
		p, pErr := parsePage(pageHTML(c.region, c.cells, prices), nil)

		if pErr != nil {
			t.Fatal(pErr)
		}

		if cErr := p.crossCheck(); (cErr == nil) != c.ok || (cErr != nil && cErr.Error() != collector.ClassFormat) {
			t.Errorf("%s: got %v", name, cErr)
		}
	}
}

func TestDatasetRejectsConflictsAndEmptyPages(t *testing.T) {
	in := instance{region: "us-central1", sku: "e2-standard-2", amount: "0.06701142", vcpu: 2, memoryGiB: 8}
	ds := newDataset()

	if err := ds.add("general-purpose", &page{region: "us-central1", instances: []instance{in, in}}); err != nil || ds.shown != 1 {
		t.Fatalf("repeated price: %v, shown %d", err, ds.shown)
	}

	other := in
	other.amount = "0.07"

	if err := ds.add("general-purpose", &page{instances: []instance{other}}); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("conflicting price: %v", err)
	}

	other = in
	other.memoryGiB = 16

	if err := ds.add("general-purpose", &page{instances: []instance{other}}); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("conflicting resources: %v", err)
	}

	comp := component{region: "us-central1", family: "n2", amount: "0.03"}
	changed := comp
	changed.amount = "0.04"

	if err := ds.add("general-purpose", &page{instances: []instance{in}, components: []component{comp, changed}}); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("conflicting component: %v", err)
	}

	if err := ds.add("general-purpose", &page{components: []component{comp}}); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("page without machine types: %v", err)
	}
}

func TestCountsFloors(t *testing.T) {
	floor := counts{machineTypes: minMachineTypes, regions: minRegions, shown: minShown, families: minFamilies, storage: minStorage, egress: minEgress, egressRegions: minEgressRegions, ipv4: minRegions}

	if err := floor.check(); err != nil {
		t.Fatal(err)
	}

	below := map[string]func(*counts){
		"machine types": func(n *counts) { n.machineTypes-- },
		"regions":       func(n *counts) { n.regions-- },
		"shown":         func(n *counts) { n.shown-- },
		"families":      func(n *counts) { n.families-- },
		"disk type":     func(n *counts) { n.missingDisks++ },
		"storage":       func(n *counts) { n.storage-- },
		"egress":        func(n *counts) { n.egress-- },
		"egress region": func(n *counts) { n.egressRegions-- },
		"IPv4 region":   func(n *counts) { n.ipv4-- },
	}

	for name, f := range below {
		n := floor
		f(&n)

		if err := n.check(); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestOffers(t *testing.T) {
	ds := newDataset()
	ds.vram["RTX PRO 6000"] = 96
	g4 := instance{region: "us-central1", sku: "g4-standard-6", amount: "0.64688", vcpu: 6, memoryGiB: 22, gpuModel: "RTX PRO 6000", gpuCount: 0.125, gpu: true}
	a3 := instance{region: "us-central1", sku: "a3-highgpu-8g", amount: "88.49", vcpu: 208, memoryGiB: 1871, gpuModel: "H100", gpuCount: 8, gpu: true}
	mega := instance{region: "us-central1", sku: "a3-megagpu-8g", amount: "93.4", vcpu: 208, memoryGiB: 1872, gpuModel: "H100", gpuCount: 8, gpu: true}

	if err := ds.add("accelerator-optimized", &page{instances: []instance{g4, a3, mega}, components: []component{{region: "us-central1", family: "n2", memory: true, amount: "0.004"}}}); err != nil {
		t.Fatal(err)
	}

	if _, err := ds.result(map[string]gpuDoc{"a3-highgpu-8g": {count: 4, vram: 160}}); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("documented count differs: %v", err)
	}

	// the price tables give no memory for H100, so an undocumented machine type would have none
	if _, err := ds.result(map[string]gpuDoc{"a3-highgpu-8g": {count: 8, vram: 80}}); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("GPU without memory: %v", err)
	}

	offers, rErr := ds.result(map[string]gpuDoc{"a3-highgpu-8g": {count: 8, vram: 80}, "a3-megagpu-8g": {count: 8, vram: 80}, "g2-standard-4": {count: 1, vram: 24}})

	if rErr != nil {
		t.Fatal(rErr)
	}

	for _, o := range offers {
		g := o.GetResources().GetGpu()

		switch o.GetSku() {
		case "g4-standard-6":
			if o.GetId() != "gcp:us-central1:g4-standard-6:on_demand" || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_GPU || g.GetCount() != 0 || g.GetFraction() != 0.125 || g.GetVramGb() != 12 || o.GetAttrs()["category"] != "accelerator-optimized" {
				t.Errorf("fraction: %v", o)
			}
		case "a3-highgpu-8g":
			if g.GetCount() != 8 || g.GetFraction() != 0 || g.GetVramGb() != 80 {
				t.Errorf("documented memory: %v", o)
			}
		case "a3-megagpu-8g":
			if g.GetCount() != 8 || g.GetVramGb() != 80 {
				t.Errorf("documented memory: %v", o)
			}
		default:
			if o.GetId() != "gcp:us-central1:n2-custom:on_demand:memory_gib" || o.GetComponent() != model.Component_COMPONENT_MEMORY_GIB || o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT {
				t.Errorf("component: %v", o)
			}
		}
	}
}

// TestCategories reads category links from an overview alone: without a known category, no category page is requested.
func TestCategories(t *testing.T) {
	links := []string{"general-purpose#e2", "general-purpose", "compute-optimized", "memory-optimized", "storage-optimized", "network-optimized", "accelerator-optimized#a3", "sole-tenant"}
	overview := func(n int) *collector.HTTPClient {
		dir := t.TempDir()
		req, _ := http.NewRequest(http.MethodGet, overviewURL, nil)
		var b strings.Builder

		for _, l := range links[:n] {
			b.WriteString(`<a href="` + overviewURL + "/" + l + `">x</a><a href="` + overviewURL + `?hl=de">y</a>`)
		}

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}

		return collector.NewReplayClient(dir)
	}

	if _, cErr := New(overview(6)).Collect(context.Background()); cErr == nil || cErr.Error() != collector.ClassFormat {
		t.Errorf("accelerator-optimized not linked: got %v", cErr)
	}

	got, cErr := New(overview(8)).(*Collector).categories(context.Background())

	if cErr != nil || strings.Join(got, ",") != "accelerator-optimized,compute-optimized,general-purpose,memory-optimized,network-optimized,sole-tenant,storage-optimized" {
		t.Errorf("got %v, %v", got, cErr)
	}
}

// mutated copies the recorded fixtures into a directory, replacing old with new in the fixture of rawURL.
func mutated(t *testing.T, rawURL string, old string, replacement string) *collector.HTTPClient {
	t.Helper()

	return collector.NewReplayClient(mutatedDir(t, rawURL, old, replacement))
}

// mutatedDir is the directory of mutated.
func mutatedDir(t *testing.T, rawURL string, old string, replacement string) string {
	t.Helper()

	dir := t.TempDir()
	files, _ := filepath.Glob(filepath.Join(fixtures, "*.json"))
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	target := collector.FixtureName(req)

	for _, f := range files {
		b, rErr := os.ReadFile(f)

		if rErr != nil {
			t.Fatal(rErr)
		}

		if filepath.Base(f) == target {
			if !bytes.Contains(b, []byte(old)) {
				t.Fatalf("%s does not contain %q", target, old)
			}

			b = bytes.ReplaceAll(b, []byte(old), []byte(replacement))
		}

		if err := os.WriteFile(filepath.Join(dir, filepath.Base(f)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

// TestCollectFormatChecks changes one recorded page at a time so that a sanity check fails; TestCountsFloors covers each floor.
func TestCollectFormatChecks(t *testing.T) {
	cases := map[string]*collector.HTTPClient{
		"no embedded data":        mutated(t, overviewURL+"/storage-optimized", "AF_initDataCallback", "X"),
		"broken embedded data":    mutated(t, overviewURL+"/accelerator-optimized", `"Iowa (us-central1)",[`, `"Iowa (us-central1)",[[`),
		"rendered prices differ":  mutated(t, overviewURL+"/general-purpose", "<tr><td>$0.", "<tr><td>$9."),
		"rendered region differs": mutated(t, overviewURL+"/compute-optimized", `Iowa (us-central1)"></div>`, `Belgium (europe-west1)"></div>`),
		"no machine types":        mutated(t, overviewURL+"/network-optimized", "Machine Type", "Machine Kind"),
		"too few custom families": mutated(t, overviewURL+"/general-purpose", "-custom-vcpus-and-memory", "-other"),
		"too few machine types":   mutated(t, overviewURL+"/general-purpose", "Virtual CPUs", "Threads"),
		"no GPU memory column":    mutated(t, gpuDocsURL, "| GPU memory (GB", "| Memory per GPU (GB"),
		"GPU counts differ":       mutated(t, gpuDocsURL, "| 1,000 | 8 | 640 |", "| 1,000 | 4 | 640 |"),
		// the h3 table alone is lost: every floor and the rendered prices still pass
		"one table not read": mutated(t, overviewURL+"/compute-optimized", `\u003cp\u003eCores\u003c/p\u003e`, `\u003cp\u003eThreads\u003c/p\u003e`),
		// the price tables give no memory for H100
		"GPU memory undocumented":   mutated(t, gpuDocsURL, "`a3-highgpu-8g` |", "`a3-highgpu-9g` |"),
		"known category not linked": mutated(t, overviewURL, "/storage-optimized", "/storage"),
		// a known disk type is no longer read, the egress rows or the IPv4 row are renamed, a unit changes
		"disk type renamed":  mutated(t, diskURL, "Hyperdisk ML provisioned space", "Hyperdisk ML capacity"),
		"egress renamed":     mutated(t, networkURL, "Network (data transfer out) TO", "Data transfer out to"),
		"IPv4 renamed":       mutated(t, networkURL, "Static and ephemeral IP addresses in use on", "Addresses in use on"),
		"egress unit change": mutated(t, networkURL, "/ 1 gibibyte, per", "/ 1 gigabyte, per"),
	}

	for name, client := range cases {
		if _, cErr := New(client).Collect(context.Background()); cErr == nil || cErr.Error() != collector.ClassFormat {
			t.Errorf("%s: got %v", name, cErr)
		}
	}
}

// TestCollectSkipsOtherPages links a page without machine types from the overview: it is read and skipped.
func TestCollectSkipsOtherPages(t *testing.T) {
	extra := overviewURL + "/sole-tenant"
	dir := mutatedDir(t, overviewURL, `href="`+overviewURL+`/storage-optimized"`, `href="`+overviewURL+`/storage-optimized" href="`+extra+`"`)
	req, _ := http.NewRequest(http.MethodGet, extra, nil)
	soleTenant := jspbTable("", jspbView("Iowa (us-central1)", []string{"Machine type", "Default* (USD)"}, []string{"c3-node-176-352", "$8.2330336 / 1 hour"}))

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), pageHTML("", nil, soleTenant), 0o644); err != nil {
		t.Fatal(err)
	}

	res, cErr := New(collector.NewReplayClient(dir)).Collect(context.Background())

	if cErr != nil || len(res.Offers) != 3566 {
		t.Fatalf("got %v", cErr)
	}
}

func TestBareMetal(t *testing.T) {
	for sku, want := range map[string]bool{"c3-standard-192-metal": true, "z4m-highmem-192-metal-cd": true, "c4-standard-288-lssd-metal": true, "c3-standard-192": false, "metallic-1": false, "n2-standard-2": false} {
		if bareMetal(sku) != want {
			t.Errorf("bareMetal(%q) = %v", sku, !want)
		}
	}
}
