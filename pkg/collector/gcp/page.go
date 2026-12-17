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
	"encoding/json"
	"html"
	"regexp"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
)

// A category page (about 35 MB for general-purpose) is server-rendered HTML followed by the page's data as JSPB, positional
// JSON arrays, in AF_initDataCallback({key: 'ds:0', hash: '1', data:[...], sideChannel: {}}). The rendered part shows each
// pricing table for one region, selected in a region drop-down (aria-selected="true" data-value="Iowa (us-central1)"); the
// data holds every table for every region it is sold in:
//
//	table: [[1,2,3], ["Iowa (us-central1)", ...], [title rows], [entry, ...], [3,2], null, null, "e2-standard-machine-types"]
//	entry: [[header row], [body row, ...], "Iowa (us-central1)", [3], 1]
//	row:   [[cell, ...]]
//	cell:  [1, 1, null, [null, [null, "<p>e2-standard-2</p>"]], 1]
//
// A table has four entries per region: hourly ([3]) and monthly ([2]) prices, each without and with (trailing 1) the
// commitment columns. The views repeat the on-demand price, which is read wherever it is given per hour; some tables show
// it only in the view with commitment columns.
//
// The accelerator-optimized page's A series table (a2, a3 and a4 machine types) is the exception: its drop-down and its
// four entries hold us-central1 alone, and the rendered table has no region drop-down, so those machine types are priced
// for us-central1 only, although Google's GPU regions documentation lists them in more regions (A2 Standard in 10, A3 High
// in 17, as of December 2026). No other pricing page lists them.
var (
	dataStart    = regexp.MustCompile(`AF_initDataCallback\(\{[^{}]*?\bdata:`)
	selected     = regexp.MustCompile(`aria-selected="true" data-value="([^"]+)"`)
	regionLabel  = regexp.MustCompile(`\(([a-z]+-[a-z]+[0-9]+)\)\s*$`)
	machineType  = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)+$`)
	customTable  = regexp.MustCompile(`^([a-z0-9]+)-custom-vcpus-and-memory$`)
	hourly       = regexp.MustCompile(`^\$\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*/\s*1 hour$`)
	perGiBHourly = regexp.MustCompile(`^\$\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*/\s*1 (?:gibibyte )?hour$`)
	quantityGiB  = regexp.MustCompile(`^([0-9][0-9,]*(?:\.[0-9]+)?)\s*(?:GiB|GB)?$`)
	gpuMemory    = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*GB\b`)
	tag          = regexp.MustCompile(`<[^>]*>`)
	headerNoise  = regexp.MustCompile(`[^a-z0-9()]+`)
	nvidia       = regexp.MustCompile(`(?i)\bnvidia\b|\bvirtual workstation\b`)

	// The accelerator-optimized tables list a machine type's resources in one cell: "GPUs: 1/8 vCPUs: 6 Memory: 22GiB".
	componentGPUs   = regexp.MustCompile(`GPUs:\s*([0-9]+(?:/[0-9]+)?)\b`)
	componentVCPUs  = regexp.MustCompile(`vCPUs:\s*([0-9][0-9,]*(?:\.[0-9]+)?)`)
	componentMemory = regexp.MustCompile(`Memory:\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(?:GiB|GB)\b`)
	componentSSD    = regexp.MustCompile(`SSD:\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*GiB\b`)
)

// Columns the parser reads.
const (
	colSKU        = "sku"
	colVCPU       = "vcpu"
	colMemory     = "memory"
	colPrice      = "price"
	colSSD        = "ssd"
	colGPU        = "gpu"
	colComponents = "components"
	colItem       = "item"
	colModel      = "model"
	colGPUs       = "gpus"
	colGPUMemory  = "gpu memory"
)

// columnNames maps a header, lowercase with everything but letters, digits and parentheses removed, to the column it is.
// The price column is the on-demand price: "Default* (USD)" or "Price (USD)"; "Cores" are the vCPUs of the types whose
// tables say so (h3, z3, m4, ...), as their names show.
var columnNames = map[string]string{
	"machinetype":          colSKU,
	"vmshape":              colSKU,
	"virtualcpus":          colVCPU,
	"vcpus":                colVCPU,
	"vcpu":                 colVCPU,
	"cores":                colVCPU,
	"cores(hyperthreaded)": colVCPU,
	"memory":               colMemory,
	"memory(gib)":          colMemory,
	"default(usd)":         colPrice,
	"price(usd)":           colPrice,
	"localssd":             colSSD,
	"gpu":                  colGPU,
	"components":           colComponents,
	"item":                 colItem,
	"model":                colModel,
	"gpus":                 colGPUs,
	"gpumemory":            colGPUMemory,
}

// instance is one machine type's on-demand price in one region.
type instance struct {
	region     string
	sku        string
	amount     string
	cell       string
	vcpu       float64
	memoryGiB  float64
	storageGiB float64
	gpuModel   string
	gpuCount   float64
	gpu        bool
}

// component is the on-demand price of one vCPU or one GiB of memory of a family's custom machine types in one region.
type component struct {
	region string
	family string
	memory bool
	amount string
}

// page is what one category page yields.
type page struct {
	instances  []instance
	components []component
	// vram is the memory of one GPU, by model, from the GPU price tables.
	vram map[string]float64
	// region is the region the rendered tables show.
	region   string
	rendered []byte
}

// table is one pricing table of the embedded data. fields keeps every element as given, for TrimFixture.
type table struct {
	fields  []json.RawMessage
	title   string
	entries []json.RawMessage
}

// entry is one region and view of a table, cells as the page gives them (HTML fragments).
type entry struct {
	label  string
	header []string
	rows   [][]string
}

// parsePage reads a category page: the region of its rendered tables, and every table of its embedded data, which is also
// passed to visit when it is set. Tables are read one at a time and not kept, so the page is never held decoded.
func parsePage(b []byte, visit func(table)) (*page, error) {
	starts := dataStart.FindAllIndex(b, -1)

	if len(starts) == 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	p := &page{vram: map[string]float64{}, rendered: b[:starts[0][0]]}
	region, rErr := renderedRegion(p.rendered)

	if rErr != nil {
		return nil, rErr
	}

	p.region = region

	for _, s := range starts {
		sErr := scanTables(b[s[1]:], func(t table) {
			for _, raw := range t.entries {
				if e, ok := decodeEntry(raw); ok {
					p.add(t.title, e)
				}
			}

			if visit != nil {
				visit(t)
			}
		})

		if sErr != nil {
			return nil, sErr
		}
	}

	return p, nil
}

// renderedRegion returns the one region code the rendered region drop-downs select.
func renderedRegion(rendered []byte) (string, error) {
	region := ""

	for _, m := range selected.FindAllSubmatch(rendered, -1) {
		code := regionCode(html.UnescapeString(string(m[1])))

		if code == "" || (region != "" && code != region) {
			return "", collector.Fail(collector.ClassFormat)
		}

		region = code
	}

	if region == "" {
		return "", collector.Fail(collector.ClassFormat)
	}

	return region, nil
}

// crossCheck fails with format_changed unless the rendered tables show the price read from the embedded data for at least
// minRenderedMatch of the machine types in the rendered region, which proves the data is read for the right regions.
func (p *page) crossCheck() error {
	shown, total := 0, 0

	for _, in := range p.instances {
		if in.region != p.region {
			continue
		}

		total++

		if bytes.Contains(p.rendered, []byte(">"+in.cell+"<")) {
			shown++
		}
	}

	if total == 0 || float64(shown) < minRenderedMatch*float64(total) {
		return collector.Fail(collector.ClassFormat)
	}

	return nil
}

// node summarizes one value of the embedded data for table detection.
type node struct {
	array   bool
	strings bool
	numbers bool
}

// frame is an array or object being read.
type frame struct {
	start  int64
	object bool
	kids   []node
}

// scanTables stream-reads the JSON value at the start of data, without holding it decoded, and passes each pricing table to
// visit: arrays whose first element is an array of numbers, second a non-empty array of strings (the region drop-down) and
// fourth an array (the entries). Arrays that look like tables but do not decode as one are skipped.
func scanTables(data []byte, visit func(table)) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	var stack []*frame

	for {
		tok, tErr := dec.Token()

		if tErr != nil {
			return collector.Fail(collector.ClassFormat)
		}

		var n node

		switch v := tok.(type) {
		case json.Delim:
			if v == '[' || v == '{' {
				stack = append(stack, &frame{start: dec.InputOffset() - 1, object: v == '{'})

				continue
			}

			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			n = summarize(f)

			if isTable(f) {
				if t, ok := decodeTable(data[f.start:dec.InputOffset()]); ok {
					visit(t)
				}
			}
		case string:
			n = node{strings: true}
		case float64:
			n = node{numbers: true}
		}

		if len(stack) == 0 {
			return nil
		}

		if top := stack[len(stack)-1]; !top.object {
			top.kids = append(top.kids, n)
		}
	}
}

func summarize(f *frame) node {
	n := node{array: !f.object, strings: !f.object && len(f.kids) > 0, numbers: !f.object && len(f.kids) > 0}

	for _, k := range f.kids {
		n.strings = n.strings && k.strings && !k.array
		n.numbers = n.numbers && k.numbers && !k.array
	}

	return n
}

func isTable(f *frame) bool {
	k := f.kids

	return !f.object && len(k) >= 4 && k[0].array && k[0].numbers && k[1].array && k[1].strings && k[3].array
}

func decodeTable(raw []byte) (table, bool) {
	var t table

	if err := json.Unmarshal(raw, &t.fields); err != nil || len(t.fields) < 4 {
		return table{}, false
	}

	if err := json.Unmarshal(t.fields[3], &t.entries); err != nil {
		return table{}, false
	}

	// The title is the table's anchor, such as "e2-standard-machine-types"; tables without one have null.
	if len(t.fields) > 7 {
		_ = json.Unmarshal(t.fields[7], &t.title)
	}

	return t, true
}

// decodeEntry decodes an entry; a malformed one is skipped.
func decodeEntry(raw []byte) (entry, bool) {
	var fields []json.RawMessage

	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) < 3 {
		return entry{}, false
	}

	var e entry
	var header [][]string

	if json.Unmarshal(fields[2], &e.label) != nil || decodeRows(fields[0], &header) != nil || decodeRows(fields[1], &e.rows) != nil || len(header) == 0 {
		return entry{}, false
	}

	e.header = header[0]

	return e, true
}

// decodeRows decodes [[[cell, ...]], ...] into the text of each cell. A cell without text, such as a merged one, is "".
func decodeRows(raw []byte, out *[][]string) error {
	var rows [][][]json.RawMessage

	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}

	for _, r := range rows {
		if len(r) == 0 {
			continue
		}

		cells := make([]string, len(r[0]))

		for i, c := range r[0] {
			cells[i] = cellText(c)
		}

		*out = append(*out, cells)
	}

	return nil
}

// cellText returns the text of [_, _, _, [_, [_, "text"]], ...], or "".
func cellText(raw []byte) string {
	var cell []json.RawMessage
	var content, text []json.RawMessage
	var s string

	if json.Unmarshal(raw, &cell) != nil || len(cell) < 4 || json.Unmarshal(cell[3], &content) != nil || len(content) < 2 {
		return ""
	}

	if json.Unmarshal(content[1], &text) != nil || len(text) < 2 || json.Unmarshal(text[1], &s) != nil {
		return ""
	}

	return s
}

// add reads one entry and returns how many records it yields: machine type prices, custom machine type component prices or
// GPU memory sizes, by the columns its header has.
func (p *page) add(title string, e entry) int {
	region := regionCode(e.label)

	if region == "" {
		return 0
	}

	cols := columns(e.header)
	_, hasPrice := cols[colPrice]
	_, hasSKU := cols[colSKU]
	_, hasVCPU := cols[colVCPU]
	_, hasMemory := cols[colMemory]
	_, hasComponents := cols[colComponents]
	_, hasItem := cols[colItem]
	_, hasGPUMemory := cols[colGPUMemory]
	family := firstSubmatch(customTable, title)
	n := 0

	for _, row := range e.rows {
		switch {
		case hasSKU && hasPrice && ((hasVCPU && hasMemory) || hasComponents):
			if in, ok := readInstance(region, cols, row); ok {
				p.instances = append(p.instances, in)
				n++
			}
		case hasItem && hasPrice && family != "":
			if c, ok := readComponent(region, family, cols, row); ok {
				p.components = append(p.components, c)
				n++
			}
		case hasGPUMemory && len(row) == len(e.header):
			if name, vram, ok := readGPUMemory(cols, row); ok {
				p.vram[name] = vram
				n++
			}
		}
	}

	return n
}

// readInstance reads a machine type row, or reports false for a row without an hourly on-demand price (a group heading,
// "N/A", a monthly view) or without resources.
func readInstance(region string, cols map[string]int, row []string) (instance, bool) {
	in := instance{region: region, sku: plain(at(row, cols, colSKU)), cell: at(row, cols, colPrice)}
	amount, ok := price(hourly, in.cell)

	if !ok || !machineType.MatchString(in.sku) {
		return instance{}, false
	}

	in.amount = amount

	if _, ok := cols[colComponents]; ok {
		comp := plain(at(row, cols, colComponents))
		in.vcpu = number(firstSubmatch(componentVCPUs, comp))
		in.memoryGiB = number(firstSubmatch(componentMemory, comp))
		in.storageGiB = number(firstSubmatch(componentSSD, comp))
		in.gpuModel = gpuName(plain(at(row, cols, colGPU)))
		in.gpuCount = quantity(firstSubmatch(componentGPUs, comp))
		in.gpu = true

		return in, in.vcpu > 0 && in.memoryGiB > 0 && in.gpuModel != "" && in.gpuCount > 0
	}

	in.vcpu = number(plain(at(row, cols, colVCPU)))
	in.memoryGiB = number(firstSubmatch(quantityGiB, plain(at(row, cols, colMemory))))
	in.storageGiB = number(firstSubmatch(quantityGiB, plain(at(row, cols, colSSD))))

	return in, in.vcpu > 0 && in.memoryGiB > 0
}

// readComponent reads the "Custom vCPUs" or "Custom Memory" row of a custom machine type table; extended memory is left out.
func readComponent(region string, family string, cols map[string]int, row []string) (component, bool) {
	item := strings.ToLower(plain(at(row, cols, colItem)))
	c := component{region: region, family: family, memory: strings.HasPrefix(item, "custom memory")}
	pattern := hourly

	switch {
	case c.memory:
		pattern = perGiBHourly
	case !strings.HasPrefix(item, "custom vcpu"):
		return component{}, false
	}

	amount, ok := price(pattern, plain(at(row, cols, colPrice)))
	c.amount = amount

	return c, ok
}

// readGPUMemory reads the first row of a GPU model ("NVIDIA L4", "1 GPU", "24 GB GDDR6"); the rows for more GPUs span the
// model cell and are shorter than the header.
func readGPUMemory(cols map[string]int, row []string) (string, float64, bool) {
	name := gpuName(plain(at(row, cols, colModel)))
	vram := number(firstSubmatch(gpuMemory, plain(at(row, cols, colGPUMemory))))

	return name, vram, name != "" && plain(at(row, cols, colGPUs)) == "1 GPU" && vram > 0
}

// price parses a price cell such as "$0.08596572 / 1 hour" with pattern into a normalized positive amount.
func price(pattern *regexp.Regexp, cell string) (string, bool) {
	m := pattern.FindStringSubmatch(plain(cell))

	if m == nil {
		return "", false
	}

	amount, nErr := decimal.Normalize(strings.ReplaceAll(m[1], ",", ""))

	return amount, nErr == nil && decimal.Positive(amount)
}

// columns maps each column the parser reads to its first index in header.
func columns(header []string) map[string]int {
	cols := map[string]int{}

	for i, h := range header {
		name, ok := columnNames[headerNoise.ReplaceAllString(strings.ToLower(plain(h)), "")]

		if _, seen := cols[name]; ok && !seen {
			cols[name] = i
		}
	}

	return cols
}

func at(row []string, cols map[string]int, col string) string {
	i, ok := cols[col]

	if !ok || i >= len(row) {
		return ""
	}

	return row[i]
}

// regionCode returns the region code of a drop-down label such as "Iowa (us-central1)", or "".
func regionCode(label string) string {
	return firstSubmatch(regionLabel, label)
}

// gpuName reduces "Nvidia H100" or "NVIDIA L4 Virtual Workstation" to the model, "H100" or "L4".
func gpuName(s string) string {
	return strings.Join(strings.Fields(nvidia.ReplaceAllString(s, " ")), " ")
}

// plain returns the text of an HTML fragment with whitespace collapsed.
func plain(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tag.ReplaceAllString(s, " "))), " ")
}

// number parses "1,488" or "0.2"; anything else, or a negative value, is 0.
func number(s string) float64 {
	f, pErr := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)

	if pErr != nil || f < 0 {
		return 0
	}

	return f
}

// quantity parses a GPU count, "2" or a partition such as "1/8"; anything else is 0.
func quantity(s string) float64 {
	if num, den, ok := strings.Cut(s, "/"); ok {
		n, d := number(num), number(den)

		if n <= 0 || d <= 0 {
			return 0
		}

		return n / d
	}

	return number(s)
}

func firstSubmatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}

	return ""
}
