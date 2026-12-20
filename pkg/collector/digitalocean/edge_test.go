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
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// gpuCatalogURL is the recorded first (and only) page of the catalog's GPU group.
const gpuCatalogURL = apiBase + gpuGroup + "/skus?page_size=100"

func readFixture(t *testing.T, rawURL string) []byte {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	b, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

	if rErr != nil {
		t.Fatal(rErr)
	}

	return b
}

// recordedSources returns the recorded SKUs of the catalog's droplets and GPU groups and plans of the pricing pages.
func recordedSources(t *testing.T) sources {
	t.Helper()

	c := &Collector{client: collector.NewReplayClient(fixtures)}
	droplets, dErr := c.fetchGroup(context.Background(), dropletsGroup)

	if dErr != nil {
		t.Fatal(dErr)
	}

	gpus, gErr := c.fetchGroup(context.Background(), gpuGroup)

	if gErr != nil {
		t.Fatal(gErr)
	}

	pageDroplets, pdErr := dropletPlans(readFixture(t, dropletsURL))

	if pdErr != nil {
		t.Fatal(pdErr)
	}

	pageGPUs, pgErr := gpuDropletPlans(readFixture(t, gpuDropletsURL))

	if pgErr != nil {
		t.Fatal(pgErr)
	}

	return sources{droplets: droplets, gpus: gpus, pageDroplets: pageDroplets, pageGPUs: pageGPUs}
}

// recordedAvailability returns the parsed recorded availability tables.
func recordedAvailability(t *testing.T) (*availability, *availability) {
	t.Helper()

	dropletAvail, gpuAvail, aErr := availabilities(readFixture(t, availabilityURL))

	if aErr != nil {
		t.Fatal(aErr)
	}

	return dropletAvail, gpuAvail
}

// slugOf returns a SKU's size slug.
func slugOf(s sku) string {
	return s.attrs()[attrSlug].Value
}

// edit returns a copy of skus whose SKU with the slug is changed by f. f may edit the copy's slices freely.
func edit(t *testing.T, skus []sku, slug string, f func(*sku)) []sku {
	t.Helper()

	out := slices.Clone(skus)
	i := slices.IndexFunc(out, func(s sku) bool { return slugOf(s) == slug })

	if i < 0 {
		t.Fatalf("no sku %s", slug)
	}

	s := out[i]
	s.Attributes, s.Prices, s.Allowances = slices.Clone(s.Attributes), slices.Clone(s.Prices), slices.Clone(s.Allowances)
	f(&s)
	out[i] = s

	return out
}

// setAttr sets an attribute's value and unit, or removes it when value is "".
func setAttr(s *sku, name string, value string, unit string) {
	s.Attributes = slices.DeleteFunc(s.Attributes, func(a attribute) bool { return a.Name == name })

	if value != "" {
		s.Attributes = append(s.Attributes, attribute{Name: name, Value: value, Unit: unit})
	}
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

func TestGPUModelAndKey(t *testing.T) {
	for in, out := range map[string]string{
		"NVIDIA H100":                    "H100",
		"NVIDIA HGX H200×8":              "H200",
		"AMD Instinct™ MI300X× 8":        "MI300X",
		"AMD Instinct MI300X":            "MI300X",
		"NVIDIA RTX 4000 Ada Generation": "RTX 4000 Ada",
		"NVIDIA RTX 4000 Ada":            "RTX 4000 Ada",
		"NVIDIA B300, air-cooled":        "B300",
		"NVIDIA L40S":                    "L40S",
		"NVIDIA":                         "",
	} {
		if got := gpuModel(in); got != out {
			t.Errorf("%q: got %q", in, got)
		}
	}

	// The catalog's gpu_model values meet the table's model names.
	for catalogModel, tableModel := range map[string]string{"nvidia_h100": "H100", "nvidia_rtx4000_ada": "RTX 4000 Ada", "nvidia_rtx6000_ada": "RTX 6000 Ada", "amd_mi325x": "MI325X", "nvidia_l40s": "L40S"} {
		if gpuKey(catalogModel) != gpuKey(tableModel) || gpuKey(tableModel) == "" {
			t.Errorf("%q and %q: %q, %q", catalogModel, tableModel, gpuKey(catalogModel), gpuKey(tableModel))
		}
	}
}

func TestListPrice(t *testing.T) {
	cases := []struct {
		p                  price
		amount, monthlyCap string
	}{
		// A droplet's rate is stated to 16 places. Times 3600 exactly, not the page's 0.00893. 6 is 672 hourly charges: a cap.
		{price{Currency: "USD", Unit: perSecond, Rate: "0.0000024801587302", MonthlyCap: "6.00"}, "0.00892857142872", "6"},
		// Until 2026-12 a droplet stated that rate as list_rate and rate rounded to 12 places: list_rate is preferred.
		{price{Currency: "USD", Unit: perSecond, Rate: "0.000002480159", ListRate: "0.0000024801587302", MonthlyCap: "6.00"}, "0.00892857142872", "6"},
		// 3281.04 is 744 charges of 4.41 an hour: no cap
		{price{Currency: "USD", Unit: perSecond, Rate: "0.001225000000", MonthlyCap: "3281.04"}, "4.41", ""},
		// 565.44 is 744.00000039 charges of the rounded rate's 0.7599999996 an hour: no cap
		{price{Currency: "USD", Unit: perSecond, Rate: "0.000211111111", MonthlyCap: "565.44"}, "0.7599999996", ""},
		// just below and at the 740-hour threshold: 1 a second is 3600 an hour
		{price{Currency: "USD", Unit: perSecond, Rate: "1", MonthlyCap: "2663999.99"}, "3600", "2663999.99"},
		{price{Currency: "USD", Unit: perSecond, Rate: "1", MonthlyCap: "2664000"}, "3600", ""},
		{price{Currency: "USD", Unit: perSecond, Rate: "0.1"}, "360", ""},
		{price{Currency: "USD", Unit: perSecond, Rate: "0.1", MonthlyCap: "0.00"}, "360", ""},
		// the finest rate a decimal may state (18 places) keeps every place an hour
		{price{Currency: "USD", Unit: perSecond, Rate: "0.000000000000000001"}, "0.0000000000000036", ""},
	}

	for _, c := range cases {
		p, pErr := listPrice(sku{Prices: []price{c.p}})

		if pErr != nil || p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" {
			t.Errorf("%v: got %v %v", c.p, p, pErr)
		}
	}

	if p, pErr := listPrice(sku{Prices: []price{{Currency: "USD", Unit: perSecond, Rate: "0", MonthlyCap: "0.00"}}}); p != nil || pErr != nil {
		t.Errorf("zero rate: %v %v", p, pErr)
	}

	for _, bad := range []price{{Currency: "USD", Unit: perSecond, Rate: "x"}, {Currency: "USD", Unit: perSecond, Rate: "1", MonthlyCap: "1/2"}} {
		if _, err := listPrice(sku{Prices: []price{bad}}); err == nil || err.Error() != collector.ClassParse {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

// TestHourlyPrice prices a size with a rounded rate per hour, from its 744-hour monthly cap, only when that hourly price
// terminates, rounds to the rate at its stated places and agrees with the pricing page.
func TestHourlyPrice(t *testing.T) {
	gpu := func(rate string, listRate string, monthlyCap string) sku {
		return sku{Prices: []price{{Currency: "USD", Unit: perSecond, Rate: rate, ListRate: listRate, MonthlyCap: monthlyCap}}}
	}
	cases := []struct {
		name     string
		s        sku
		page     string
		expected string
	}{
		{"rounded rate, page agrees", gpu("0.000211111111", "", "565.44"), "0.76", "0.76"},
		{"rounded rate, no page", gpu("0.000211111111", "", "565.44"), "", "0.76"},
		{"rounded rate, 6 places", gpu("0.001225", "", "3281.04"), "", "4.41"},
		{"rate rounded up", gpu("0.005755555556", "", "15415.68"), "", "20.72"},
		{"page disagrees", gpu("0.000211111111", "", "565.44"), "0.77", ""},
		{"cap not 744 hours of the rate", gpu("0.000211111111", "", "511.68"), "", ""},
		{"rate truncated, not rounded", gpu("0.005755555555", "", "15415.68"), "", ""},
		{"hourly price does not terminate", gpu("0.000000000373", "", "0.001"), "", ""},
		{"list rate stated", gpu("0.000002480159", "0.0000024801587302", "6"), "", ""},
		{"droplet rate, 672-hour cap", gpu("0.0000024801587302", "", "6.00"), "", ""},
		{"droplet rate, 672-hour cap, page agrees", gpu("0.0000024801587302", "", "6.00"), "0.00893", ""},
		{"no cap", gpu("0.000211111111", "", ""), "", ""},
		{"zero cap", gpu("0", "", "0"), "", ""},
		{"rate with an exponent", gpu("2.11111111E-4", "", "565.44"), "", ""},
	}

	for _, c := range cases {
		p := hourlyPrice(c.s, c.page)

		if p.GetAmount() != c.expected || (p != nil && (p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetMonthlyCap() != "" || p.GetCurrency() != "USD")) {
			t.Errorf("%s: got %v", c.name, p)
		}
	}
}

func TestTransfer(t *testing.T) {
	cases := []struct {
		allowances []allowance
		expected   string
	}{
		{[]allowance{{Quantity: "1000", Unit: "GIB"}}, "1000"},
		{[]allowance{{Quantity: "1000", Unit: "GB"}}, ""},
		{[]allowance{{Quantity: "1", Unit: "GIB"}, {Quantity: "2", Unit: "GIB"}}, ""},
		{nil, ""},
	}

	for _, c := range cases {
		if got := transfer(sku{Allowances: c.allowances}); got != c.expected {
			t.Errorf("%v: got %q", c.allowances, got)
		}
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

// TestClassifyRecorded maps every recorded droplet size to a category and, but for v5, a CPU option; only v5 lacks a slug.
func TestClassifyRecorded(t *testing.T) {
	seen := map[string]int{}

	for _, s := range recordedSources(t).droplets {
		a := s.attrs()

		if !isSize(a) {
			continue
		}

		category, option, cpuType, cErr := classify(s, a)

		if cErr != nil || categories[category] == "" || (option == "") != (category == v5) || (a[attrSlug].Value == "") != (category == v5) {
			t.Errorf("%s %q: %q %q %v", s.SKU, s.DisplayName, category, option, cErr)
		}

		// Basic sizes are shared-CPU, the other bundled plans dedicated; v5 configurations are either.
		if (category == basic && cpuType != shared) || (category != basic && category != v5 && cpuType != dedicated) || (category == v5 && strings.HasPrefix(s.DisplayName, "Shared") != (cpuType == shared)) {
			t.Errorf("%s %q: cpu type %q", s.SKU, s.DisplayName, cpuType)
		}

		seen[category+"/"+option+"/"+cpuType]++
	}

	for _, key := range []string{"basic/regular/shared", "basic/premiumIntel/shared", "basic/premiumAMD/shared", "generalPurpose/regular/dedicated", "generalPurpose/premiumIntel/dedicated", "cpuOptimized/premiumIntel/dedicated", "memoryOptimized/regular/dedicated", "storageOptimized/regular/dedicated", "v5//shared", "v5//dedicated"} {
		if seen[key] == 0 {
			t.Errorf("no %s sizes", key)
		}
	}

	if seen["v5//shared"]+seen["v5//dedicated"] != 129 {
		t.Errorf("%d v5 sizes", seen["v5//shared"]+seen["v5//dedicated"])
	}
}

// TestFormatChecks fails the source with format_changed whenever the catalog, a pricing page or the availability page no
// longer has the shape or the size it has today. Each case breaks one check, starting from the recorded responses.
func TestFormatChecks(t *testing.T) {
	in := recordedSources(t)
	droplets, gpus := in.droplets, in.gpus
	dropletAvail, gpuAvail := recordedAvailability(t)
	basicSize, gpuSlug := "s-1vcpu-1gb", "gpu-h100x8-640gb"
	with := func(f func(*sources)) sources {
		c := in
		f(&c)

		return c
	}
	onDroplet := func(f func(*sku)) sources {
		return with(func(c *sources) { c.droplets = edit(t, droplets, basicSize, f) })
	}
	onGPU := func(f func(*sku)) sources { return with(func(c *sources) { c.gpus = edit(t, gpus, gpuSlug, f) }) }

	var noV5, sameSlug []sku

	for _, s := range droplets {
		if !v5Name.MatchString(s.DisplayName) {
			noV5 = append(noV5, s)
		}

		// Give 40 sizes one slug, so all but one are repeats.
		if slugOf(s) != "" && len(sameSlug) < 40 {
			c := s
			c.Attributes = slices.Clone(s.Attributes)
			setAttr(&c, attrSlug, basicSize, "")
			sameSlug = append(sameSlug, c)

			continue
		}

		sameSlug = append(sameSlug, s)
	}

	var unlisted []sku

	for _, s := range gpus {
		c := s
		c.Attributes = slices.Clone(s.Attributes)
		setAttr(&c, attrGPUModel, "nvidia_x_"+slugOf(s), "")
		unlisted = append(unlisted, c)
	}

	// A second catalog GPU size of the H100x8's model and count, under another slug.
	twin := edit(t, gpus, gpuSlug, func(s *sku) { setAttr(s, attrSlug, "gpu-h100x8-640gb-b", "") })
	twin = append(slices.Clone(gpus), twin[slices.IndexFunc(twin, func(s sku) bool { return slugOf(s) == "gpu-h100x8-640gb-b" })])
	renamed := slices.Clone(in.pageGPUs)

	for i := range renamed {
		renamed[i].Description = "Accelerator X" + renamed[i].Description
	}

	// A v5 configuration of a CPU type other than Shared or Dedicated: v5 sizes skip the display name's CPU type check.
	burstable := slices.Clone(droplets)
	v5At := slices.IndexFunc(burstable, func(s sku) bool { return v5Name.MatchString(s.DisplayName) })
	burstable[v5At].Attributes = slices.Clone(burstable[v5At].Attributes)
	setAttr(&burstable[v5At], attrCPUType, "Burstable", "")
	// The page's H100x8 with twice the GPU memory: the same model and count as the catalog's, but other specs.
	page := func(slug string, f func(*plan)) []plan {
		out := slices.Clone(in.pageGPUs)
		i := slices.IndexFunc(out, func(p plan) bool { return p.Slug == slug })
		f(&out[i])

		return out
	}
	moreMemory := page(gpuSlug, func(p *plan) { p.GPU = &gpuSpec{Variant: "8", Memory: "1280"} })
	// A page GPU size of another model with the specs of the catalog's H100x8.
	otherModel := page("gpu-b300x8-2304gb", func(p *plan) { p.Slug, p.GPU = "gpu-z100x8-640gb", &gpuSpec{Variant: "8", Memory: "640"} })

	builds := map[string]sources{
		"unknown cpu type":               with(func(c *sources) { c.droplets = burstable }),
		"page gpu of other specs":        with(func(c *sources) { c.pageGPUs = moreMemory }),
		"page gpu specs of another name": with(func(c *sources) { c.pageGPUs = otherModel }),
		"size without vcpu":              onDroplet(func(s *sku) { setAttr(s, attrVCPU, "", "") }),
		"vcpu not a number":              onDroplet(func(s *sku) { setAttr(s, attrVCPU, "one", "") }),
		"memory in another unit":         onDroplet(func(s *sku) { setAttr(s, attrMemory, "1", "GB") }),
		"size without disk":              onDroplet(func(s *sku) { setAttr(s, attrDisk, "", "") }),
		"size without cpu type":          onDroplet(func(s *sku) { setAttr(s, attrCPUType, "", "") }),
		"size without plan family":       onDroplet(func(s *sku) { setAttr(s, attrFamily, "", "") }),
		"unknown plan family": with(func(c *sources) {
			c.droplets = edit(t, droplets, "m-2vcpu-16gb", func(s *sku) { setAttr(s, attrFamily, "Burstable", "") })
		}),
		"unknown cpu option":            onDroplet(func(s *sku) { s.DisplayName = "Shared Premium ARM Droplets - 1VCPU 1GB RAM 25GB" }),
		"name disagrees with cpu type":  onDroplet(func(s *sku) { setAttr(s, attrCPUType, "Dedicated", "") }),
		"size in an unknown group":      onDroplet(func(s *sku) { s.Group.ID = "droplet-arm" }),
		"size in a retired group":       onDroplet(func(s *sku) { s.Group.ID = "droplet-basic" }),
		"size without a slug":           onDroplet(func(s *sku) { setAttr(s, attrSlug, "", "") }),
		"slug unfit for an id":          onDroplet(func(s *sku) { setAttr(s, attrSlug, "s:1", "") }),
		"price per hour":                onDroplet(func(s *sku) { s.Prices[0].Unit = "ITEM_PER_HOUR" }),
		"price in another currency":     onDroplet(func(s *sku) { s.Prices[0].Currency = "EUR" }),
		"two prices":                    onDroplet(func(s *sku) { s.Prices = append(s.Prices, s.Prices[0]) }),
		"no price":                      onDroplet(func(s *sku) { s.Prices = nil }),
		"gpu in the spot group":         onGPU(func(s *sku) { s.Group.ID = spotGroup }),
		"gpu in an unknown group":       onGPU(func(s *sku) { s.Group.ID = "kubernetes" }),
		"gpu without a count":           onGPU(func(s *sku) { setAttr(s, attrGPUCount, "", "") }),
		"gpu partial count":             onGPU(func(s *sku) { setAttr(s, attrGPUCount, "0.5", "") }),
		"gpu without a model":           onGPU(func(s *sku) { setAttr(s, attrGPUModel, "", "") }),
		"gpu memory in another unit":    onGPU(func(s *sku) { setAttr(s, attrGPUVRAM, "640", "GB") }),
		"gpu without a slug":            onGPU(func(s *sku) { setAttr(s, attrSlug, "", "") }),
		"gpu price per hour":            onGPU(func(s *sku) { s.Prices[0].Unit = "ITEM_PER_HOUR" }),
		"few droplet size skus":         with(func(c *sources) { c.droplets = noV5 }),
		"few droplet sizes with a slug": with(func(c *sources) { c.droplets = sameSlug }),
		"few gpu sizes":                 with(func(c *sources) { c.gpus = gpus[:minGPUSizes-1] }),
		"gpu models not in the table":   with(func(c *sources) { c.gpus = unlisted }),
		"two gpu sizes of one model":    with(func(c *sources) { c.gpus = twin }),
		"no droplet catalog":            with(func(c *sources) { c.droplets = nil }),
		"no gpu catalog":                with(func(c *sources) { c.gpus = nil }),
		"few page droplet sizes":        with(func(c *sources) { c.pageDroplets = in.pageDroplets[:minPageDropletSizes-1] }),
		"few page gpu sizes":            with(func(c *sources) { c.pageGPUs = in.pageGPUs[:minPageGPUSizes-1] }),
		"page gpu models not listed":    with(func(c *sources) { c.pageGPUs = renamed }),
		"no droplets page":              with(func(c *sources) { c.pageDroplets = nil }),
		"no gpu page":                   with(func(c *sources) { c.pageGPUs = nil }),
	}

	for name, c := range builds {
		if _, err := build(c, dropletAvail, gpuAvail); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	if res, err := build(in, dropletAvail, gpuAvail); err != nil || len(res.Offers) != 2996 {
		t.Fatalf("recorded sources: %v", err)
	}

	edit2 := func(base table, f func(*table)) table {
		c := clone(base)
		f(&c)

		return c
	}
	dropletRows, gpuRows := recordedTables(t)
	availabilityPages := map[string][]byte{
		"no droplets table":         availabilityPage(gpuRows),
		"no gpu table":              availabilityPage(dropletRows),
		"region heading not a code": availabilityPage(edit2(dropletRows, func(t *table) { renameRegion(t, 3, "New York") }), gpuRows),
		"unknown cell status":       availabilityPage(edit2(dropletRows, func(t *table) { t.rows[0][1] = "NYC1: Coming soon" }), gpuRows),
		"unknown availability note": availabilityPage(edit2(dropletRows, func(t *table) { t.rows[0][1] = "NYC1: Limited availability: Only AMDv5 CPUs are available." }), gpuRows),
		"few droplet regions":       availabilityPage(edit2(dropletRows, func(t *table) { t.header = t.header[:minRegions] }), gpuRows),
		"few gpu regions":           availabilityPage(dropletRows, edit2(gpuRows, func(t *table) { t.header = t.header[:minRegions] })),
		"few gpu models":            availabilityPage(dropletRows, edit2(gpuRows, func(t *table) { t.rows = t.rows[:minGPUModels-1] })),
		"category row renamed":      availabilityPage(edit2(dropletRows, func(t *table) { t.rows[1][0] = "General-Purpose" }), gpuRows),
	}

	for name, page := range availabilityPages {
		if _, _, err := availabilities(page); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestSizesLeftOut leaves out SKUs that are not sizes and v5 sizes without a slug, and leaves a size without a positive
// price unpriced.
func TestSizesLeftOut(t *testing.T) {
	cases := map[string]sku{
		"public ipv4": {SKU: "1-DR-DROPL-0IPV4", DisplayName: "Public IPv4", Group: group{ID: dropletsGroup}, Prices: []price{{Currency: "USD", Unit: perSecond, Rate: "0"}}},
		"v5":          {SKU: "1-DR-DROPL-00641", DisplayName: "General Purpose v5 Droplets - 2VCPU 4GB RAM 30GB", Group: group{ID: "droplet-v5"}, Attributes: []attribute{{Name: attrCPUType, Value: "Dedicated"}, {Name: attrDisk, Value: "30", Unit: gib}, {Name: attrMemory, Value: "4", Unit: gib}, {Name: attrFamily, Value: "General Purpose"}, {Name: attrVCPU, Value: "2"}}, Prices: []price{{Currency: "USD", Unit: perSecond, Rate: "0.000021188023", MonthlyCap: "56.75"}}},
		"free":        {SKU: "1-DR-DROPL-00105", DisplayName: "Shared Regular Droplets - 1VCPU 1GB RAM 25GB", Group: group{ID: "droplet-shared"}, Attributes: []attribute{{Name: attrCPUType, Value: "Shared"}, {Name: attrDisk, Value: "25", Unit: gib}, {Name: attrMemory, Value: "1", Unit: gib}, {Name: attrFamily, Value: "General Purpose"}, {Name: attrSlug, Value: "s-1vcpu-1gb"}, {Name: attrVCPU, Value: "1"}}, Prices: []price{{Currency: "USD", Unit: perSecond, Rate: "0", MonthlyCap: "0.00"}}},
	}

	for name, s := range cases {
		o, category, _, oErr := dropletOffer(s)

		if oErr != nil || (o != nil) != (name == "free") || o.GetPricing() != nil || (category == "") != (name == "public ipv4") {
			t.Errorf("%s: %v %q %v", name, o, category, oErr)
		}
	}

	if o, oErr := gpuOffer(sku{SKU: "1-DR-DROPL-0IPV4", Group: group{ID: "gpu-droplet-h100"}}); o != nil || oErr != nil {
		t.Errorf("gpu add-on: %v %v", o, oErr)
	}
}

// TestFetchGroupChecksTotal fails with format_changed when a complete listing does not hold total_count SKUs.
func TestFetchGroupChecksTotal(t *testing.T) {
	var p skuPage

	if err := json.Unmarshal(readFixture(t, gpuCatalogURL), &p); err != nil {
		t.Fatal(err)
	}

	*p.TotalCount++
	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, gpuCatalogURL, nil)
	b, _ := json.Marshal(p)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), b, 0o644); err != nil {
		t.Fatal(err)
	}

	c := &Collector{client: collector.NewReplayClient(dir)}

	if _, err := c.fetchGroup(context.Background(), gpuGroup); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("got %v", err)
	}
}

// catalogServer answers a catalog search with the body for its page_token ("" for the first page), counting requests.
type catalogServer struct {
	page     func(token string) string
	requests int
}

func (c *catalogServer) RoundTrip(req *http.Request) (*http.Response, error) {
	c.requests++

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(c.page(req.URL.Query().Get("page_token")))), Request: req}, nil
}

// TestFetchGroupPaging follows page tokens to the end of a listing, failing with format_changed when a page lacks
// total_count or the listing does not hold total_count SKUs, and with parse_error when it does not end within maxPages.
func TestFetchGroupPaging(t *testing.T) {
	threePages := func(total string, first string) func(string) string {
		return func(token string) string {
			switch token {
			case "":
				return `{"skus":[{"sku":"1"}],` + first + `"next_page_token":"b"}`
			case "b":
				return `{"skus":[{"sku":"2"}],"total_count":` + total + `,"next_page_token":"c"}`
			}

			return `{"skus":[{"sku":"3"}],"total_count":` + total + `}`
		}
	}
	fetch := func(page func(string) string) ([]sku, *catalogServer, error) {
		server := &catalogServer{page: page}
		c := &Collector{client: collector.NewHTTPClient(collector.WithTransport(server), collector.WithBackoff(time.Millisecond), collector.WithRateLimit(1000))}
		skus, fErr := c.fetchGroup(context.Background(), gpuGroup)

		return skus, server, fErr
	}

	if skus, server, fErr := fetch(threePages("3", `"total_count":3,`)); fErr != nil || len(skus) != 3 || skus[2].SKU != "3" || server.requests != 3 {
		t.Fatalf("three pages: %v %v", skus, fErr)
	}

	failures := map[string]func(string) string{
		"more skus than total_count":   threePages("4", `"total_count":4,`),
		"fewer skus than total_count":  threePages("2", `"total_count":2,`),
		"page without total_count":     threePages("3", ""),
		"empty page, null total_count": func(string) string { return `{"skus":[],"total_count":null}` },
	}

	for name, page := range failures {
		if _, _, err := fetch(page); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A listing that never ends stops after maxPages requests.
	endless := func(token string) string {
		return `{"skus":[{"sku":"x` + token + `"}],"total_count":1,"next_page_token":"x` + token + `"}`
	}

	if _, server, err := fetch(endless); err == nil || err.Error() != collector.ClassParse || server.requests != maxPages {
		t.Fatalf("endless listing: %v after %d requests", err, server.requests)
	}
}

// TestCollectFailsOnFormatChange runs the whole collector on a recorded set with one response replaced: either source
// failing fails the whole source.
func TestCollectFailsOnFormatChange(t *testing.T) {
	replaced := map[string][]byte{
		gpuCatalogURL:  []byte(`{"skus":[],"total_count":0}`),
		gpuDropletsURL: rscPage(map[string]any{"plans": []any{}}),
	}

	for u, body := range replaced {
		dir := t.TempDir()
		req, _ := http.NewRequest(http.MethodGet, u, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), body, 0o644); err != nil {
			t.Fatal(err)
		}

		if _, err := New(collector.NewReplayClient(dir, fixtures)).Collect(context.Background()); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: got %v", u, err)
		}
	}
}

// TestFallback emits a pricing page size only when the catalog lacks it: by slug, and for a GPU size also by GPU model and
// count. Sizes the catalog drops fall back to the page.
func TestFallback(t *testing.T) {
	in := recordedSources(t)
	dropletAvail, gpuAvail := recordedAvailability(t)
	sourceOf := func(c sources) map[string]map[string]bool {
		res, bErr := build(c, dropletAvail, gpuAvail)

		if bErr != nil {
			t.Fatal(bErr)
		}

		out := map[string]map[string]bool{}

		for _, o := range res.Offers {
			if out[o.GetSku()] == nil {
				out[o.GetSku()] = map[string]bool{}
			}

			out[o.GetSku()][o.GetAttrs()[attrPriceSource]] = true
		}

		return out
	}

	got := sourceOf(in)
	cases := map[string]string{
		// in both: the catalog only
		"s-1vcpu-1gb":       fromCatalog,
		"gpu-mi325x1-256gb": fromCatalog,
		// renamed GPU sizes: the catalog's slug only
		"gpu-4000adax1-20gb": fromCatalog,
		"gpu-h200x8-1128gb":  fromCatalog,
		"gpu-rtx4000x1-20gb": "",
		"gpu-h200x8-1920gb":  "",
		// lacking from the catalog: the page
		"g5-2vcpu-4gb-30gb":  fromPage,
		"m-2vcpu-16gb-intel": fromPage,
		"c-2":                fromPage,
	}

	for slug, expected := range cases {
		if from := got[slug]; len(from) > 1 || !from[expected] && expected != "" || expected == "" && from != nil {
			t.Errorf("%s: %v", slug, from)
		}
	}

	// A size the catalog drops falls back to the page; a page GPU size of a model and count the catalog lacks is emitted.
	dropped := slices.DeleteFunc(slices.Clone(in.droplets), func(s sku) bool { return slugOf(s) == "c-4-intel" })
	fourWay := slices.Clone(in.pageGPUs)
	i := slices.IndexFunc(fourWay, func(p plan) bool { return p.Slug == "gpu-h100x8-640gb" })
	fourWay[i].Slug, fourWay[i].GPU = "gpu-h100x4-320gb", &gpuSpec{Variant: "4", Memory: "320"}
	got = sourceOf(sources{droplets: dropped, gpus: in.gpus, pageDroplets: in.pageDroplets, pageGPUs: fourWay})

	if !got["c-4-intel"][fromPage] || !got["gpu-h100x4-320gb"][fromPage] || len(got["gpu-h100x8-640gb"]) != 1 {
		t.Errorf("fallbacks: %v %v %v", got["c-4-intel"], got["gpu-h100x4-320gb"], got["gpu-h100x8-640gb"])
	}

	// A page GPU size under a catalog slug is the catalog's, whatever the page says its GPUs are.
	relabeled := slices.Clone(in.pageGPUs)
	relabeled[i].GPU = &gpuSpec{Variant: "2", Memory: "160"}
	got = sourceOf(sources{droplets: in.droplets, gpus: in.gpus, pageDroplets: in.pageDroplets, pageGPUs: relabeled})

	if from := got["gpu-h100x8-640gb"]; len(from) != 1 || !from[fromCatalog] {
		t.Errorf("relabeled: %v", from)
	}
}

// TestCatalogSizes keeps a size the catalog lists the catalog's: its specs where the page disagrees (the page lists a
// smaller disk for 15 sizes), unpriced rather than priced from the page when the catalog has no price, and with the page's
// api_only flag.
func TestCatalogSizes(t *testing.T) {
	in := recordedSources(t)
	dropletAvail, gpuAvail := recordedAvailability(t)
	bySKU := func(c sources) map[string]*model.CloudOffer {
		res, bErr := build(c, dropletAvail, gpuAvail)

		if bErr != nil {
			t.Fatal(bErr)
		}

		out := map[string]*model.CloudOffer{}

		for _, o := range res.Offers {
			out[o.GetSku()] = o
		}

		return out
	}
	got := bySKU(in)
	disks := map[string]float64{}

	for _, p := range in.pageDroplets {
		disks[p.Slug] = collector.Number(p.Disk.Boot.String())
	}

	differ := 0

	for slug, o := range got {
		if o.GetAttrs()[attrPriceSource] == fromCatalog && disks[slug] > 0 && disks[slug] != collector.GiB.In(o.GetResources().GetStorageGb()) {
			differ++
		}
	}

	if o := got["m3-16vcpu-128gb"]; differ != 15 || disks["m3-16vcpu-128gb"] != 1170 || o.GetResources().GetStorageGb() != gibGB(1200) || o.GetAttrs()[attrPriceSource] != fromCatalog {
		t.Errorf("disk: %d sizes differ, %v", differ, o)
	}

	var apiOnly []string

	for slug, o := range got {
		if o.GetAttrs()[attrAPIOnly] == "true" {
			apiOnly = append(apiOnly, slug)
		}
	}

	if slices.Sort(apiOnly); !slices.Equal(apiOnly, []string{"s-1vcpu-1gb-intel", "s-1vcpu-2gb-intel", "s-2vcpu-2gb-intel", "s-2vcpu-4gb-intel", "s-4vcpu-8gb-intel", "s-8vcpu-16gb-intel"}) || got["s-1vcpu-1gb-intel"].GetAttrs()[attrPriceSource] != fromCatalog {
		t.Errorf("api_only: %v", apiOnly)
	}

	unpriced := func(s *sku) { s.Prices[0].Rate, s.Prices[0].ListRate, s.Prices[0].MonthlyCap = "0", "", "" }
	got = bySKU(sources{droplets: edit(t, in.droplets, "c-4-intel", unpriced), gpus: edit(t, in.gpus, "gpu-4000adax1-20gb", unpriced), pageDroplets: in.pageDroplets, pageGPUs: in.pageGPUs})

	for _, slug := range []string{"c-4-intel", "gpu-4000adax1-20gb", "gpu-rtx4000x1-20gb"} {
		if got[slug] != nil {
			t.Errorf("unpriced catalog size emitted: %v", got[slug])
		}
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

	if got := gpuAvail.regionsFor("h100", ""); !slices.Equal(got, []string{"nyc1", "nyc2", "ams3", "tor1"}) || gpuAvail.names["h100"] != "H100" {
		t.Fatalf("got %v %q", got, gpuAvail.names["h100"])
	}
}

func TestBuildKeepsTheFirstListingOfASlug(t *testing.T) {
	in := recordedSources(t)
	dropletAvail, gpuAvail := recordedAvailability(t)
	dup := edit(t, in.droplets, "s-1vcpu-1gb", func(s *sku) { s.Prices[0].ListRate = "99" })
	i := slices.IndexFunc(dup, func(s sku) bool { return slugOf(s) == "s-1vcpu-1gb" })
	in.droplets = append(slices.Clone(in.droplets), dup[i])
	res, bErr := build(in, dropletAvail, gpuAvail)

	if bErr != nil {
		t.Fatal(bErr)
	}

	for _, o := range res.Offers {
		if o.GetSku() == "s-1vcpu-1gb" && o.GetPrice().GetAmount() == "99" {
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

	// Trimming a recorded response again changes nothing; catalog pages are kept whole.
	for _, u := range []string{gpuCatalogURL, availabilityURL} {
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
}
