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
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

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
// commitment columns. The hourly views repeat the on-demand price, which is read wherever it is given per hour; some tables
// show it only in the view with commitment columns. The monthly views are not read.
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
	// quantityMemory is a memory cell, "8 GiB", or a bare "8" whose unit is the column's (see memoryUnits).
	quantityMemory = regexp.MustCompile(`^([0-9][0-9,]*(?:\.[0-9]+)?)\s*(GiB|GB)?$`)
	// quantitySize is a size with its unit, such as a Local SSD cell's "375 GiB"; a cell without a unit has no size.
	quantitySize = regexp.MustCompile(`^([0-9][0-9,]*(?:\.[0-9]+)?)\s*(GiB|GB|TiB|TB)$`)
	gpuMemory    = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*GB\b`)
	tag          = regexp.MustCompile(`<[^>]*>`)
	headerNoise  = regexp.MustCompile(`[^a-z0-9()]+`)

	// The accelerator-optimized tables list a machine type's resources in one cell: "GPUs: 1/8 vCPUs: 6 Memory: 22GiB".
	componentGPUs   = regexp.MustCompile(`GPUs:\s*([0-9]+(?:/[0-9]+)?)\b`)
	componentVCPUs  = regexp.MustCompile(`vCPUs:\s*([0-9][0-9,]*(?:\.[0-9]+)?)`)
	componentMemory = regexp.MustCompile(`Memory:\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(GiB|GB)\b`)
	componentSSD    = regexp.MustCompile(`SSD:\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(GiB)\b`)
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

// memoryUnits is the unit of a memory column's bare figures, by header as columnNames keys it; a cell that states its unit
// ("8 GiB", nearly every table) keeps it. "Memory (GiB)" (m4n) states GiB. A plain "Memory" header with bare figures (c4n)
// states no unit, so its figures take the one Google's machine type documentation gives the same figures:
// "Memory (GB)" in every machine series table (c4n in docs.cloud.google.com/compute/docs/network-optimized-machines).
var memoryUnits = map[string]collector.Unit{"memory": collector.GB, "memory(gib)": collector.GiB}

// instance is one machine type's on-demand price in one region.
type instance struct {
	region    string
	sku       string
	amount    string
	cell      string
	vcpu      float64
	memoryGiB float64
	storageGB float64
	gpuModel  string
	gpuCount  float64
	gpu       bool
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
	// region is the region the rendered tables show, read when the page has machine types.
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

// parsePage reads a page: every table of its embedded data, which is also passed to visit when it is set, and, when the
// tables price machine types, the region of its rendered tables. Tables are read one at a time and not kept, so the page is
// never held decoded. A page without embedded data has no records. A table that lists machine types with hourly prices but
// yields none (its columns are no longer read as intended) fails with format_changed, so no table is lost silently.
func parsePage(b []byte, visit func(table)) (*page, error) {
	starts := dataStart.FindAllIndex(b, -1)
	p := &page{vram: map[string]float64{}, rendered: b}

	if len(starts) > 0 {
		p.rendered = b[:starts[0][0]]
	}

	for _, s := range starts {
		sErr := scanTables(b[s[1]:], func(t table) error {
			before, listed := len(p.instances), false

			for _, raw := range t.entries {
				if e, ok := decodeEntry(raw); ok {
					p.add(t.title, e)
					listed = listed || listsMachineTypes(e)
				}
			}

			if listed && len(p.instances) == before {
				return collector.Fail(collector.ClassFormat)
			}

			if visit != nil {
				visit(t)
			}

			return nil
		})

		if sErr != nil {
			return nil, sErr
		}
	}

	// A page without machine types, such as a linked page of other prices, needs no rendered region.
	if len(p.instances) == 0 {
		return p, nil
	}

	region, rErr := renderedRegion(p.rendered)

	if rErr != nil {
		return nil, rErr
	}

	p.region = region

	return p, nil
}

// listsMachineTypes reports whether an entry has a row with a machine type in its first column, other than a sole-tenant
// node type such as c3-node-176-352 (priced per node, and not read), and an hourly price in another.
func listsMachineTypes(e entry) bool {
	for _, row := range e.rows {
		sku := ""

		if len(row) > 0 {
			sku = plain(row[0])
		}

		if !machineType.MatchString(sku) || strings.Contains(sku, "-node-") {
			continue
		}

		for _, cell := range row[1:] {
			if _, ok := price(hourly, cell); ok {
				return true
			}
		}
	}

	return false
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
	var cells []string

	for _, in := range p.instances {
		if in.region == p.region {
			cells = append(cells, in.cell)
		}
	}

	visible := p.shown(cells)
	count := 0

	for _, cell := range cells {
		if visible[cell] {
			count++
		}
	}

	if len(cells) == 0 || float64(count) < minRenderedMatch*float64(len(cells)) {
		return collector.Fail(collector.ClassFormat)
	}

	return nil
}

// shown returns, for each of cells, whether the rendered tables show it, as ">"+cell+"<". The rendered part is read once:
// at each ">", the text of each cell length is looked up.
func (p *page) shown(cells []string) map[string]bool {
	found := map[string]bool{}
	sizes := map[int]bool{}

	for _, cell := range cells {
		found[cell] = false
		sizes[len(cell)] = true
	}

	lengths := slices.Sorted(maps.Keys(sizes))
	r := p.rendered

	for start := bytes.IndexByte(r, '>') + 1; start > 0; start = nextText(r, start) {
		for _, n := range lengths {
			end := start + n

			if end >= len(r) || r[end] != '<' {
				continue
			}

			if seen, ok := found[string(r[start:end])]; ok && !seen {
				found[string(r[start:end])] = true
			}
		}
	}

	return found
}

// nextText returns the index after the next ">" in r from start, or 0 when there is none.
func nextText(r []byte, start int) int {
	i := bytes.IndexByte(r[start:], '>')

	if i < 0 {
		return 0
	}

	return start + i + 1
}

// The embedded data is validated as JSON whole, once, and then read in place: values are byte ranges of the page, found by
// skipping over the valid JSON, and only the strings the parser reads are decoded. Each byte is scanned a fixed number of
// times, and nothing is decoded that is not read.

// node summarizes one value of the embedded data for table detection.
type node struct {
	array   bool
	strings bool
	numbers bool
}

// frame summarizes the elements of an array being read: the first four, how many, and whether all are strings or numbers.
type frame struct {
	first   [4]node
	count   int
	strings bool
	numbers bool
}

func (f *frame) add(n node) {
	if f.count < len(f.first) {
		f.first[f.count] = n
	}

	f.count++
	f.strings = f.strings && n.strings && !n.array
	f.numbers = f.numbers && n.numbers && !n.array
}

// node returns the summary of the array.
func (f *frame) node() node {
	return node{array: true, strings: f.count > 0 && f.strings, numbers: f.count > 0 && f.numbers}
}

// isTable reports whether the array is a pricing table: its first element is an array of numbers, its second a non-empty
// array of strings (the region drop-down) and its fourth an array (the entries).
func (f *frame) isTable() bool {
	k := f.first

	return f.count >= 4 && k[0].array && k[0].numbers && k[1].array && k[1].strings && k[3].array
}

// scanTables validates the JSON value at the start of data and passes each pricing table within it to visit, without
// holding it decoded. Arrays that look like tables but do not decode as one are skipped; an error of visit stops the scan.
func scanTables(data []byte, visit func(table) error) error {
	start := skipSpace(data, 0)
	end := valueEnd(data, start)

	if end < 0 || !json.Valid(data[start:end]) {
		return collector.Fail(collector.ClassFormat)
	}

	_, _, wErr := walk(data[:end], start, visit)

	return wErr
}

// walk reads the valid JSON value at b[i], passing each table within it to visit, and returns its summary and end.
func walk(b []byte, i int, visit func(table) error) (node, int, error) {
	switch c := b[i]; {
	case c == '[':
		return walkArray(b, i, visit)
	case c == '{':
		return walkObject(b, i, visit)
	case c == '"':
		return node{strings: true}, valueEnd(b, i), nil
	case c == '-' || (c >= '0' && c <= '9'):
		return node{numbers: true}, valueEnd(b, i), nil
	}

	return node{}, valueEnd(b, i), nil
}

func walkArray(b []byte, i int, visit func(table) error) (node, int, error) {
	f := frame{strings: true, numbers: true}
	j := skipSpace(b, i+1)

	for b[j] != ']' {
		n, end, wErr := walk(b, j, visit)

		if wErr != nil {
			return node{}, 0, wErr
		}

		f.add(n)
		j = skipSeparator(b, end)
	}

	if f.isTable() {
		if t, ok := decodeTable(b[i : j+1]); ok {
			if err := visit(t); err != nil {
				return node{}, 0, err
			}
		}
	}

	return f.node(), j + 1, nil
}

func walkObject(b []byte, i int, visit func(table) error) (node, int, error) {
	j := skipSpace(b, i+1)

	for b[j] != '}' {
		// past the key and the colon
		_, end, wErr := walk(b, skipSpace(b, skipSpace(b, valueEnd(b, j))+1), visit)

		if wErr != nil {
			return node{}, 0, wErr
		}

		j = skipSeparator(b, end)
	}

	return node{}, j + 1, nil
}

// skipSpace returns the index of the first byte of b at or after i that is not whitespace.
func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}

	return i
}

// skipSeparator returns the index of the next element or member of a valid JSON array or object after a value ending at i,
// or of its closing bracket.
func skipSeparator(b []byte, i int) int {
	i = skipSpace(b, i)

	if i < len(b) && b[i] == ',' {
		i = skipSpace(b, i+1)
	}

	return i
}

// valueEnd returns the index just past the JSON value that starts at b[i], or -1 when b ends first. Only the extent of the
// value is found; json.Valid checks it.
func valueEnd(b []byte, i int) int {
	if i >= len(b) {
		return -1
	}

	switch b[i] {
	case '"':
		return stringEnd(b, i)
	case '[', '{':
		return nestedEnd(b, i)
	}

	for j := i; j < len(b); j++ {
		switch b[j] {
		case ',', ']', '}', ' ', '\t', '\n', '\r':
			return j
		}
	}

	return len(b)
}

// stringEnd returns the index just past the JSON string that starts at b[i], or -1.
func stringEnd(b []byte, i int) int {
	for j := i + 1; ; {
		k := bytes.IndexByte(b[j:], '"')

		if k < 0 {
			return -1
		}

		j += k
		escapes := 0

		for p := j - 1; p > i && b[p] == '\\'; p-- {
			escapes++
		}

		j++

		if escapes%2 == 0 {
			return j
		}
	}
}

// nestedEnd returns the index just past the JSON array or object that starts at b[i], or -1.
func nestedEnd(b []byte, i int) int {
	depth := 0

	for j := i; j < len(b); j++ {
		switch b[j] {
		case '"':
			end := stringEnd(b, j)

			if end < 0 {
				return -1
			}

			j = end - 1
		case '[', '{':
			depth++
		case ']', '}':
			depth--

			if depth == 0 {
				return j + 1
			}
		}
	}

	return -1
}

// element returns the element of the valid JSON array b that starts at or after i (inside its "[" or at the end of the
// previous element) and the index past it; nil at the end of the array.
func element(b []byte, i int) (json.RawMessage, int) {
	i = skipSeparator(b, i)

	if i >= len(b) || b[i] == ']' {
		return nil, i
	}

	end := valueEnd(b, i)

	return b[i:end], end
}

// items returns the elements of b, a valid JSON value; a value other than an array has none.
func items(b []byte) []json.RawMessage {
	var out []json.RawMessage

	if !isArray(b) {
		return nil
	}

	for e, i := element(b, 1); e != nil; e, i = element(b, i) {
		out = append(out, e)
	}

	return out
}

// nth returns the element at index n of b, a valid JSON value, or nil when b is not an array that long.
func nth(b []byte, n int) json.RawMessage {
	if !isArray(b) {
		return nil
	}

	e, i := element(b, 1)

	for k := 0; k < n && e != nil; k++ {
		e, i = element(b, i)
	}

	return e
}

func isArray(b []byte) bool {
	return len(b) > 0 && b[0] == '['
}

// textAt returns the string at path within b, a valid JSON value, such as "text" at 3, 1, 1 of
// [_, _, _, [_, [_, "text"]], ...], or "".
func textAt(b []byte, path ...int) string {
	for _, n := range path {
		b = nth(b, n)
	}

	return unquote(b)
}

// unquote returns the value of b, a valid JSON string, or "" for another value. A string without escapes is its bytes, as
// encoding/json decodes it.
func unquote(b []byte) string {
	if len(b) < 2 || b[0] != '"' {
		return ""
	}

	if inner := b[1 : len(b)-1]; bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		return string(inner)
	}

	var s string

	if err := json.Unmarshal(b, &s); err != nil {
		return ""
	}

	return s
}

// decodeTable reads a table in place: its elements, the entries and the title (the anchor, such as
// "e2-standard-machine-types"; tables without one have null).
func decodeTable(raw []byte) (table, bool) {
	t := table{fields: items(raw)}

	if len(t.fields) < 4 || !isArray(t.fields[3]) {
		return table{}, false
	}

	t.entries = items(t.fields[3])

	if len(t.fields) > 7 {
		t.title = unquote(t.fields[7])
	}

	return t, true
}

// decodeEntry decodes an entry; a malformed one is skipped, and so is a monthly view, before its rows are decoded.
func decodeEntry(raw []byte) (entry, bool) {
	fields := items(raw)

	if len(fields) < 3 || monthly(fields) {
		return entry{}, false
	}

	header, hOK := decodeRows(fields[0])
	rows, rOK := decodeRows(fields[1])

	if !hOK || !rOK || len(header) == 0 {
		return entry{}, false
	}

	return entry{label: unquote(fields[2]), header: header[0], rows: rows}, true
}

// monthly reports whether an entry's view is [2], monthly prices, which are not read.
func monthly(fields []json.RawMessage) bool {
	var view []int

	return len(fields) > 3 && json.Unmarshal(fields[3], &view) == nil && slices.Equal(view, []int{2})
}

// decodeRows decodes [[[cell, ...], ...], ...] into the text of each row's cells. A cell without text, such as a merged
// one, is ""; a row without cells is left out.
func decodeRows(raw []byte) ([][]string, bool) {
	var rows [][]string

	if !isArray(raw) {
		return nil, false
	}

	for _, row := range items(raw) {
		cells := nth(row, 0)

		if !isArray(row) || (cells != nil && !isArray(cells)) {
			return nil, false
		}

		if cells == nil {
			continue
		}

		texts := []string{}

		for _, cell := range items(cells) {
			// A cell is [_, _, _, [_, [_, "text"]], ...].
			texts = append(texts, textAt(cell, 3, 1, 1))
		}

		rows = append(rows, texts)
	}

	return rows, true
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
	family := collector.FirstSubmatch(customTable, title)
	memoryUnit := memoryUnits[headerKey(at(e.header, cols, colMemory))]
	n := 0

	for _, row := range e.rows {
		switch {
		case hasSKU && hasPrice && ((hasVCPU && hasMemory) || hasComponents):
			if in, ok := readInstance(region, cols, row, memoryUnit); ok {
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
// "N/A", a monthly view) or without resources. Memory is converted from the unit the cell states, else memoryUnit, the
// column's: "8 GiB" is 8 GiB, a components cell's "Memory: 170GB" (a2-ultragpu-1g) is 158.32483768463135 GiB.
func readInstance(region string, cols map[string]int, row []string, memoryUnit collector.Unit) (instance, bool) {
	in := instance{region: region, sku: plain(at(row, cols, colSKU)), cell: at(row, cols, colPrice)}
	amount, ok := price(hourly, in.cell)

	if !ok || !machineType.MatchString(in.sku) {
		return instance{}, false
	}

	in.amount = amount

	if _, hasComponents := cols[colComponents]; hasComponents {
		comp := plain(at(row, cols, colComponents))
		in.vcpu = collector.Number(collector.FirstSubmatch(componentVCPUs, comp))
		in.memoryGiB = memoryGiB(componentMemory.FindStringSubmatch(comp), 0)
		in.storageGB = sizeGB(componentSSD.FindStringSubmatch(comp))
		in.gpuModel = collector.GPUModel(plain(at(row, cols, colGPU)))
		in.gpuCount = collector.Quantity(collector.FirstSubmatch(componentGPUs, comp))
		in.gpu = true
		// A GPU count is whole or a partition of one GPU; another fraction, such as 3/2, has no GPU record.
		whole := in.gpuCount <= 1 || in.gpuCount == math.Trunc(in.gpuCount)

		return in, in.vcpu > 0 && in.memoryGiB > 0 && in.gpuModel != "" && in.gpuCount > 0 && whole
	}

	in.vcpu = collector.Number(plain(at(row, cols, colVCPU)))
	in.memoryGiB = memoryGiB(quantityMemory.FindStringSubmatch(plain(at(row, cols, colMemory))), memoryUnit)
	in.storageGB = sizeGB(quantitySize.FindStringSubmatch(plain(at(row, cols, colSSD))))

	return in, in.vcpu > 0 && in.memoryGiB > 0
}

// sizeGB returns a size match (number, unit) in GB, or 0 for no match. The pricing pages state Local SSD in GiB, in the
// Local SSD column ("375 GiB") and in the accelerator-optimized tables' components ("SSD: 3000 GiB"), so 375 GiB is
// 402.653184 GB.
func sizeGB(m []string) float64 {
	if m == nil {
		return 0
	}

	unit, _ := collector.ParseUnit(m[2])

	return unit.GB(collector.Number(m[1]))
}

// memoryGiB returns a memory match (number, unit or "") in GiB, in bare when the match states no unit, or 0 for no match or
// no unit.
func memoryGiB(m []string, bare collector.Unit) float64 {
	if m == nil {
		return 0
	}

	unit, stated := collector.ParseUnit(m[2])

	if !stated {
		unit = bare
	}

	return unit.GiB(collector.Number(m[1]))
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
	name := collector.GPUModel(plain(at(row, cols, colModel)))
	vram := collector.Number(collector.FirstSubmatch(gpuMemory, plain(at(row, cols, colGPUMemory))))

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
		name, ok := columnNames[headerKey(h)]

		if _, seen := cols[name]; ok && !seen {
			cols[name] = i
		}
	}

	return cols
}

// headerKey returns a header as columnNames and memoryUnits key it: lowercase, with everything but letters, digits and
// parentheses removed.
func headerKey(h string) string {
	return headerNoise.ReplaceAllString(strings.ToLower(plain(h)), "")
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
	return collector.FirstSubmatch(regionLabel, label)
}

// plain returns the text of an HTML fragment with whitespace collapsed.
func plain(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tag.ReplaceAllString(s, " "))), " ")
}
