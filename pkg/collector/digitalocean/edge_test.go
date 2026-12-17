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
)

const gpuPageURL = apiBase + gpuGroup + "/skus?page_size=100"

func readFixture(t *testing.T, rawURL string) []byte {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	b, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

	if rErr != nil {
		t.Fatal(rErr)
	}

	return b
}

// recordedSKUs returns the recorded SKUs of the droplets and GPU groups.
func recordedSKUs(t *testing.T) ([]sku, []sku) {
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

	return droplets, gpus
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
	for catalog, table := range map[string]string{"nvidia_h100": "H100", "nvidia_rtx4000_ada": "RTX 4000 Ada", "nvidia_rtx6000_ada": "RTX 6000 Ada", "amd_mi325x": "MI325X", "nvidia_l40s": "L40S"} {
		if gpuKey(catalog) != gpuKey(table) || gpuKey(table) == "" {
			t.Errorf("%q and %q: %q, %q", catalog, table, gpuKey(catalog), gpuKey(table))
		}
	}
}

func TestListPrice(t *testing.T) {
	cases := []struct {
		p                  price
		amount, monthlyCap string
	}{
		// list_rate is the unrounded list rate; rate is rounded to 12 places
		{price{Currency: "USD", Unit: perSecond, Rate: "0.000002480159", ListRate: "0.0000024801587302", MonthlyCap: "6.00"}, "0.0000024801587302", "6"},
		{price{Currency: "USD", Unit: perSecond, Rate: "0.001225000000", MonthlyCap: "3281.04"}, "0.001225", "3281.04"},
		{price{Currency: "USD", Unit: perSecond, Rate: "0.1"}, "0.1", ""},
		{price{Currency: "USD", Unit: perSecond, Rate: "0.1", MonthlyCap: "0.00"}, "0.1", ""},
		{price{Currency: "USD", Unit: perSecond, Rate: "0", MonthlyCap: "0.00"}, "0", ""},
	}

	for _, c := range cases {
		amount, monthlyCap, pErr := listPrice(sku{Prices: []price{c.p}})

		if pErr != nil || amount != c.amount || monthlyCap != c.monthlyCap {
			t.Errorf("%v: got %q %q %v", c.p, amount, monthlyCap, pErr)
		}
	}

	for _, bad := range []price{{Currency: "USD", Unit: perSecond, Rate: "x"}, {Currency: "USD", Unit: perSecond, Rate: "1", MonthlyCap: "1/2"}} {
		if _, _, err := listPrice(sku{Prices: []price{bad}}); err == nil || err.Error() != collector.ClassParse {
			t.Errorf("%v: %v", bad, err)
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
	droplets, _ := recordedSKUs(t)
	seen := map[string]int{}

	for _, s := range droplets {
		a := s.attrs()

		if !isSize(a) {
			continue
		}

		category, option, cErr := classify(s, a)

		if cErr != nil || categories[category] == "" || (option == "") != (category == v5) || (a[attrSlug].Value == "") != (category == v5) {
			t.Errorf("%s %q: %q %q %v", s.SKU, s.DisplayName, category, option, cErr)
		}

		seen[category+"/"+option]++
	}

	for _, key := range []string{"basic/regular", "basic/premiumIntel", "basic/premiumAMD", "generalPurpose/regular", "generalPurpose/premiumIntel", "cpuOptimized/premiumIntel", "memoryOptimized/regular", "storageOptimized/regular", "v5/"} {
		if seen[key] == 0 {
			t.Errorf("no %s sizes", key)
		}
	}

	if seen["v5/"] != 129 {
		t.Errorf("%d v5 sizes", seen["v5/"])
	}
}

// TestFormatChecks fails the source with format_changed whenever the catalog or the availability page no longer has the
// shape or the size it has today. Each case breaks one check, starting from the recorded responses.
func TestFormatChecks(t *testing.T) {
	droplets, gpus := recordedSKUs(t)
	dropletAvail, gpuAvail := recordedAvailability(t)
	basicSize, gpuSize := "s-1vcpu-1gb", "gpu-h100x8-640gb"
	onDroplet := func(f func(*sku)) [2][]sku { return [2][]sku{edit(t, droplets, basicSize, f), gpus} }
	onGPU := func(f func(*sku)) [2][]sku { return [2][]sku{droplets, edit(t, gpus, gpuSize, f)} }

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
		setAttr(&c, attrGPUModel, "nvidia_x1", "")
		unlisted = append(unlisted, c)
	}

	builds := map[string][2][]sku{
		"size without vcpu":             onDroplet(func(s *sku) { setAttr(s, attrVCPU, "", "") }),
		"vcpu not a number":             onDroplet(func(s *sku) { setAttr(s, attrVCPU, "one", "") }),
		"memory in another unit":        onDroplet(func(s *sku) { setAttr(s, attrMemory, "1", "GB") }),
		"size without disk":             onDroplet(func(s *sku) { setAttr(s, attrDisk, "", "") }),
		"size without cpu type":         onDroplet(func(s *sku) { setAttr(s, attrCPUType, "", "") }),
		"size without plan family":      onDroplet(func(s *sku) { setAttr(s, attrFamily, "", "") }),
		"unknown plan family":           {edit(t, droplets, "m-2vcpu-16gb", func(s *sku) { setAttr(s, attrFamily, "Burstable", "") }), gpus},
		"unknown cpu option":            onDroplet(func(s *sku) { s.DisplayName = "Shared Premium ARM Droplets - 1VCPU 1GB RAM 25GB" }),
		"name disagrees with cpu type":  onDroplet(func(s *sku) { setAttr(s, attrCPUType, "Dedicated", "") }),
		"size in an unknown group":      onDroplet(func(s *sku) { s.Group.ID = "droplet-arm" }),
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
		"few droplet size skus":         {noV5, gpus},
		"few droplet sizes with a slug": {sameSlug, gpus},
		"few gpu sizes":                 {droplets, gpus[:minGPUSizes-1]},
		"gpu models not in the table":   {droplets, unlisted},
		"no droplet catalog":            {nil, gpus},
		"no gpu catalog":                {droplets, nil},
	}

	for name, c := range builds {
		if _, err := build(c[0], c[1], dropletAvail, gpuAvail); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	if res, err := build(droplets, gpus, dropletAvail, gpuAvail); err != nil || len(res.Offers) != 1850 {
		t.Fatalf("recorded catalog: %v", err)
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

// TestSizesLeftOut leaves out SKUs that are not sizes, v5 sizes without a slug and sizes without a positive price.
func TestSizesLeftOut(t *testing.T) {
	cases := map[string]sku{
		"public ipv4":  {SKU: "1-DR-DROPL-0IPV4", DisplayName: "Public IPv4", Group: group{ID: dropletsGroup}, Prices: []price{{Currency: "USD", Unit: perSecond, Rate: "0"}}},
		"custom image": {SKU: "1-DR-DROPL-0CUST", DisplayName: "Custom Images", Group: group{ID: "droplet-custom-images"}, Prices: []price{{Currency: "USD", Unit: "GB_PER_HOUR", Rate: "0.00009"}}},
		"v5":           {SKU: "1-DR-DROPL-00641", DisplayName: "General Purpose v5 Droplets - 2VCPU 4GB RAM 30GB", Group: group{ID: "droplet-dedicated-amd"}, Attributes: []attribute{{Name: attrCPUType, Value: "Dedicated"}, {Name: attrDisk, Value: "30", Unit: gib}, {Name: attrMemory, Value: "4", Unit: gib}, {Name: attrFamily, Value: "General Purpose"}, {Name: attrVCPU, Value: "2"}}, Prices: []price{{Currency: "USD", Unit: perSecond, Rate: "0.000021188023", MonthlyCap: "56.75"}}},
		"free":         {SKU: "1-DR-DROPL-00105", DisplayName: "Shared Regular Droplets - 1VCPU 1GB RAM 25GB", Group: group{ID: "droplet-basic"}, Attributes: []attribute{{Name: attrCPUType, Value: "Shared"}, {Name: attrDisk, Value: "25", Unit: gib}, {Name: attrMemory, Value: "1", Unit: gib}, {Name: attrFamily, Value: "General Purpose"}, {Name: attrSlug, Value: "s-1vcpu-1gb"}, {Name: attrVCPU, Value: "1"}}, Prices: []price{{Currency: "USD", Unit: perSecond, Rate: "0", MonthlyCap: "0.00"}}},
	}

	for name, s := range cases {
		if o, category, _, oErr := dropletOffer(s); o != nil || oErr != nil || (category == "") != (name == "public ipv4" || name == "custom image") {
			t.Errorf("%s: %v %q %v", name, o, category, oErr)
		}
	}

	if o, _, oErr := gpuOffer(sku{SKU: "1-DR-DROPL-0IPV4", Group: group{ID: "gpu-droplet-h100"}}); o != nil || oErr != nil {
		t.Errorf("gpu add-on: %v %v", o, oErr)
	}
}

// TestFetchGroupChecksTotal fails with format_changed when a complete listing does not hold total_count SKUs.
func TestFetchGroupChecksTotal(t *testing.T) {
	var p page

	if err := json.Unmarshal(readFixture(t, gpuPageURL), &p); err != nil {
		t.Fatal(err)
	}

	p.TotalCount++
	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, gpuPageURL, nil)
	b, _ := json.Marshal(p)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), b, 0o644); err != nil {
		t.Fatal(err)
	}

	c := &Collector{client: collector.NewReplayClient(dir)}

	if _, err := c.fetchGroup(context.Background(), gpuGroup); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("got %v", err)
	}
}

// TestCollectFailsOnFormatChange runs the whole collector on a recorded set with the GPU page replaced by an empty one.
func TestCollectFailsOnFormatChange(t *testing.T) {
	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, gpuPageURL, nil)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(`{"skus":[],"total_count":0}`), 0o644); err != nil {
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

	if got := gpuAvail.regionsFor("h100", ""); !slices.Equal(got, []string{"nyc1", "nyc2", "ams3", "tor1"}) || gpuAvail.names["h100"] != "H100" {
		t.Fatalf("got %v %q", got, gpuAvail.names["h100"])
	}
}

func TestBuildKeepsTheFirstListingOfASlug(t *testing.T) {
	droplets, gpus := recordedSKUs(t)
	dropletAvail, gpuAvail := recordedAvailability(t)
	dup := edit(t, droplets, "s-1vcpu-1gb", func(s *sku) { s.Prices[0].ListRate = "99" })
	i := slices.IndexFunc(dup, func(s sku) bool { return slugOf(s) == "s-1vcpu-1gb" })
	res, bErr := build(append(slices.Clone(droplets), dup[i]), gpus, dropletAvail, gpuAvail)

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
	for _, u := range []string{gpuPageURL, availabilityURL} {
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
