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
	"context"
	"encoding/json"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

func readFixture(t *testing.T, rawURL string) []byte {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	b, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

	if rErr != nil {
		t.Fatal(rErr)
	}

	return b
}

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

// renderTable renders t as the availability page does: titled header cells, then rows of a label and status cells.
func renderTable(t table) string {
	var b strings.Builder

	b.WriteString("<table><thead>")

	for _, h := range t.header {
		b.WriteString("<th>" + html.EscapeString(h) + "</th>")
	}

	b.WriteString("</thead><tbody>")

	for _, row := range t.rows {
		b.WriteString("<tr>")

		for _, c := range row {
			b.WriteString("<td>" + html.EscapeString(c) + "</td>")
		}

		b.WriteString("</tr>")
	}

	b.WriteString("</tbody></table>")

	return b.String()
}

// recordedTables returns the recorded Droplets and on-demand GPU tables.
func recordedTables(t *testing.T) (table, table) {
	t.Helper()

	all, tErr := tables(readFixture(t, availabilityURL))

	if tErr != nil {
		t.Fatal(tErr)
	}

	return all[dropletTable], all[gpuTable]
}

func availabilityPage(ts ...table) []byte {
	var b strings.Builder

	for _, t := range ts {
		b.WriteString(renderTable(t))
	}

	return []byte("<html><body>" + b.String() + "</body></html>")
}

// clone deep-copies t so a case can edit it.
func clone(t table) table {
	c := table{header: slices.Clone(t.header)}

	for _, row := range t.rows {
		c.rows = append(c.rows, slices.Clone(row))
	}

	return c
}

// renameRegion renames the region heading of column i, and its cells' labels with it.
func renameRegion(t *table, i int, name string) {
	for _, row := range t.rows {
		row[i] = strings.Replace(row[i], t.header[i]+":", name+":", 1)
	}

	t.header[i] = name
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

func TestGPUModel(t *testing.T) {
	for in, out := range map[string]string{
		"NVIDIA HGX H100":                "H100",
		"NVIDIA HGX H200×8":              "H200",
		"AMD Instinct™ MI300X× 8":        "MI300X",
		"NVIDIA RTX 4000 Ada Generation": "RTX 4000 Ada",
		"NVIDIA RTX 4000 Ada":            "RTX 4000 Ada",
		"NVIDIA B300, air-cooled":        "B300",
		"NVIDIA L40S":                    "L40S",
		"NVIDIA":                         "",
		"":                               "",
	} {
		if got := gpuModel(in); got != out {
			t.Errorf("%q: got %q", in, got)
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
		p, pErr := toPrice(price{Hourly: json.Number(c.hourly), Monthly: json.Number(c.monthly)})

		if pErr != nil || p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" {
			t.Errorf("%v: got %v %v", c, p, pErr)
		}
	}

	if p, pErr := toPrice(price{Hourly: "0", Monthly: "6"}); p != nil || pErr != nil {
		t.Errorf("zero hourly: %v %v", p, pErr)
	}

	for _, bad := range []price{{Hourly: "x"}, {Hourly: "1", Monthly: "1/2"}} {
		if _, err := toPrice(bad); err == nil || err.Error() != collector.ClassParse {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

func basicPlan() plan {
	return plan{size: size{Slug: "s-1vcpu-1gb", Memory: "1", CPUs: "1", Disk: disk{Boot: "25"}, Price: price{Hourly: "0.00893", Monthly: "6", TransferQuota: "1000"}}, category: "basic", cpuOption: regular}
}

func gpuPlan() plan {
	return plan{size: size{Slug: "gpu-h100x8-640gb", Memory: "1920", CPUs: "160", Disk: disk{Boot: "2046"}, GPU: &gpuSpec{Variant: "8", Memory: "640"}, Description: "NVIDIA HGX H100×8", Price: price{Hourly: "35.28", Monthly: "26248.32"}}, category: gpuClass}
}

func TestOfferDropsIncompleteSizes(t *testing.T) {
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
		if o, oErr := offer(p); o != nil || oErr != nil {
			t.Errorf("%s: kept (%v, %v)", name, o, oErr)
		}
	}
}

func TestOfferGPU(t *testing.T) {
	one := gpuPlan()
	one.GPU = &gpuSpec{Memory: "80"}
	o, oErr := offer(one)

	if oErr != nil || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_GPU || !proto.Equal(o.GetResources().GetGpu(), &model.Gpu{Model: "H100", Count: 1, VramGib: 80}) || o.GetPrice().GetMonthlyCap() != "" {
		t.Fatalf("got %v %v", o, oErr)
	}

	api := basicPlan()
	api.API = true
	o, _ = offer(api)

	if o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || o.GetAttrs()["api_only"] != "true" || o.GetResources().GetGpu() != nil {
		t.Fatalf("got %v", o)
	}
}

func TestStatus(t *testing.T) {
	cases := []struct {
		cell, note string
		ok         bool
	}{
		{"", "", false},
		{"NYC1: Available", "", true},
		{"Available", "", true},
		{"NYC1: Limited availability: Only Premium CPUs are available.", "Only Premium CPUs are available.", true},
		{"Limited availability: Premium AMD CPUs are not available.", "Premium AMD CPUs are not available.", true},
	}

	for _, c := range cases {
		if note, ok, sErr := status(c.cell, "NYC1"); note != c.note || ok != c.ok || sErr != nil {
			t.Errorf("%q: got %q %v %v", c.cell, note, ok, sErr)
		}
	}

	for _, bad := range []string{"NYC1: Coming soon", "NYC1: Only Premium CPUs are available.", "NYC1: Limited availability:", "NYC1: Limited availability: Private preview", "NYC1: available"} {
		if _, _, err := status(bad, "NYC1"); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestRegionsFor(t *testing.T) {
	a := &availability{regions: []string{"nyc1", "sfo2", "atl1", "ric1", "tor1"}, rows: map[string]map[string]string{"Basic": {"nyc1": "", "sfo2": "Premium AMD CPUs are not available.", "atl1": "Only Premium CPUs are available.", "ric1": "Only Premium Intel CPUs are available.", "tor1": "Only Regular CPUs are available."}}}
	cases := map[string][]string{
		regular:      {"nyc1", "sfo2", "tor1"},
		premiumIntel: {"nyc1", "sfo2", "atl1", "ric1"},
		premiumAMD:   {"nyc1", "atl1"},
		"":           {"nyc1", "sfo2"},
	}

	for option, expected := range cases {
		if got := a.regionsFor("Basic", option); !slices.Equal(got, expected) {
			t.Errorf("%q: got %v", option, got)
		}
	}

	if got := a.regionsFor("Missing", ""); got != nil {
		t.Errorf("missing row: %v", got)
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

// TestFormatChecks fails the source with format_changed whenever a page no longer has the shape or the size it has today.
// Each case breaks one check, starting from the recorded pages.
func TestFormatChecks(t *testing.T) {
	droplets, gpus := recordedData(t, dropletsURL, "basic"), recordedData(t, gpuDropletsURL, gpuPlans)
	dropletRows, gpuRows := recordedTables(t)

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

	edit := func(base table, f func(*table)) table {
		c := clone(base)
		f(&c)

		return c
	}
	availabilityPages := map[string][]byte{
		"no droplets table":         availabilityPage(gpuRows),
		"no gpu table":              availabilityPage(dropletRows),
		"region heading not a code": availabilityPage(edit(dropletRows, func(t *table) { renameRegion(t, 3, "New York") }), gpuRows),
		"unknown cell status":       availabilityPage(edit(dropletRows, func(t *table) { t.rows[0][1] = "NYC1: Coming soon" }), gpuRows),
		"unknown availability note": availabilityPage(edit(dropletRows, func(t *table) { t.rows[0][1] = "NYC1: Limited availability: Only AMDv5 CPUs are available." }), gpuRows),
		"few droplet regions":       availabilityPage(edit(dropletRows, func(t *table) { t.header = t.header[:minRegions] }), gpuRows),
		"few gpu regions":           availabilityPage(dropletRows, edit(gpuRows, func(t *table) { t.header = t.header[:minRegions] })),
		"few gpu models":            availabilityPage(dropletRows, edit(gpuRows, func(t *table) { t.rows = t.rows[:minGPUModels-1] })),
		"category row renamed":      availabilityPage(edit(dropletRows, func(t *table) { t.rows[1][0] = "General-Purpose" }), gpuRows),
	}

	for name, page := range availabilityPages {
		if _, _, err := availabilities(page); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	dropletAvail, gpuAvail, aErr := availabilities(availabilityPage(dropletRows, gpuRows))

	if aErr != nil {
		t.Fatal(aErr)
	}

	allDroplets, _ := dropletPlans(readFixture(t, dropletsURL))
	allGPUs, _ := gpuDropletPlans(readFixture(t, gpuDropletsURL))
	renamed := slices.Clone(allGPUs)

	for i := range renamed {
		renamed[i].Description = "Accelerator X" + renamed[i].Description
	}

	builds := map[string][2][]plan{
		"few droplet sizes":   {allDroplets[:minDropletSizes-1], allGPUs},
		"few gpu sizes":       {allDroplets, allGPUs[:minGPUSizes-1]},
		"gpu models unlisted": {allDroplets, renamed},
	}

	for name, c := range builds {
		if _, err := build(c[0], c[1], dropletAvail, gpuAvail); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	if res, err := build(allDroplets, allGPUs, dropletAvail, gpuAvail); err != nil || len(res.Offers) != 2995 {
		t.Fatalf("recorded pages: %v", err)
	}
}

// TestCollectFailsOnFormatChange runs the whole collector on a recorded set with one page replaced.
func TestCollectFailsOnFormatChange(t *testing.T) {
	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, gpuDropletsURL, nil)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), rscPage(map[string]any{"plans": []any{}}), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := New(collector.NewReplayClient(dir, fixtures)).Collect(context.Background()); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("got %v", err)
	}
}

func TestAvailabilitiesMergeRowsOfAModel(t *testing.T) {
	dropletRows, gpuRows := recordedTables(t)
	merged := clone(gpuRows)
	cooled := make([]string, len(merged.header))
	cooled[0] = "NVIDIA H100, liquid-cooled"
	cooled[1] = merged.header[1] + ": Available"
	merged.rows = append(merged.rows, cooled)
	_, gpuAvail, aErr := availabilities(availabilityPage(dropletRows, merged))

	if aErr != nil {
		t.Fatal(aErr)
	}

	if got := gpuAvail.regionsFor("h100", ""); !slices.Equal(got, []string{"nyc1", "nyc2", "ams3", "tor1"}) {
		t.Fatalf("got %v", got)
	}
}

func TestBuildKeepsTheFirstListingOfASlug(t *testing.T) {
	dropletRows, gpuRows := recordedTables(t)
	dropletAvail, gpuAvail, _ := availabilities(availabilityPage(dropletRows, gpuRows))
	allDroplets, _ := dropletPlans(readFixture(t, dropletsURL))
	allGPUs, _ := gpuDropletPlans(readFixture(t, gpuDropletsURL))
	dup := allDroplets[0]
	dup.Price.Hourly = "99"
	res, bErr := build(append(slices.Clone(allDroplets), dup), allGPUs, dropletAvail, gpuAvail)

	if bErr != nil {
		t.Fatal(bErr)
	}

	for _, o := range res.Offers {
		if o.GetSku() == dup.Slug && o.GetPrice().GetAmount() == "99" {
			t.Fatalf("kept the second listing: %v", o)
		}
	}
}

func TestTrimFixture(t *testing.T) {
	c := &Collector{}
	req := func(u string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, u, nil)

		return r
	}

	// A pricing page keeps only its payload scripts, and parses to the same plans.
	page := rscPage(map[string]any{"plans": []any{map[string]any{"slug": "gpu-x", "cpus": 1}}})
	raw := append([]byte(`<html><head><style>.a{}</style></head><body><div class="pricing">table</div>`), page...)
	trimmed, tErr := c.TrimFixture(req(gpuDropletsURL), raw)

	if tErr != nil || strings.Contains(string(trimmed), "pricing") || strings.Contains(string(trimmed), "<style>") {
		t.Fatalf("pricing page: %s %v", trimmed, tErr)
	}

	before, _ := gpuDropletPlans(raw)
	after, _ := gpuDropletPlans(trimmed)

	if len(before) != 1 || !slices.EqualFunc(before, after, func(a plan, b plan) bool { return a.Slug == b.Slug && a.CPUs == b.CPUs }) {
		t.Fatalf("pricing page plans: %v, %v", before, after)
	}

	// Trimming a recorded page again changes nothing.
	for _, u := range []string{dropletsURL, gpuDropletsURL, availabilityURL} {
		recorded := readFixture(t, u)

		if again, err := c.TrimFixture(req(u), recorded); err != nil || string(again) != string(recorded) {
			t.Errorf("%s: trimmed again: %v", u, err)
		}
	}

	// The availability page keeps the two tables the collector reads.
	dropletRows, gpuRows := recordedTables(t)
	other := table{header: []string{"Droplet Backups", "NYC1"}, rows: [][]string{{"Backups", "Available"}}}
	avail, aErr := c.TrimFixture(req(availabilityURL), []byte("<html><body><h2>Droplets</h2>"+renderTable(dropletRows)+renderTable(other)+renderTable(gpuRows)+"</body></html>"))

	if aErr != nil || strings.Contains(string(avail), "Backups") || strings.Contains(string(avail), "<h2>") {
		t.Fatalf("availability page: %s %v", avail, aErr)
	}

	kept, _ := tables(avail)

	if len(kept) != 2 || !slices.Equal(kept[dropletTable].header, dropletRows.header) || len(kept[gpuTable].rows) != len(gpuRows.rows) {
		t.Fatalf("availability tables: %v", kept)
	}

	if body, _ := c.TrimFixture(req("https://example.com/x"), []byte("raw")); string(body) != "raw" {
		t.Fatal("other host trimmed")
	}
}
