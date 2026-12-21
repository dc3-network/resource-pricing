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
	"bytes"
	"regexp"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The regional availability page has one table per product: a header of region codes after the table's title ("Droplet
// Plans", "On-Demand Plans"), then a row per plan type whose cells are empty (not offered), "NYC1: Available" or
// "ATL1: Limited availability: Only Premium Intel CPUs are available.".
const (
	dropletTable = "droplet plans"
	gpuTable     = "on-demand plans"
	available    = "Available"
	limited      = "Limited availability:"
)

// limits are the availability notes a region may carry, as the CPU options they allow. "" is a region without a note.
// Any other note fails the source with format_changed rather than being guessed at.
var limits = map[string]func(option string) bool{
	"":                                       func(string) bool { return true },
	"Premium AMD CPUs are not available.":    func(o string) bool { return o != premiumAMD },
	"Only Premium CPUs are available.":       func(o string) bool { return o == premiumIntel || o == premiumAMD },
	"Only Premium Intel CPUs are available.": func(o string) bool { return o == premiumIntel },
	"Only Regular CPUs are available.":       func(o string) bool { return o == regular },
}

var (
	regionCode = regexp.MustCompile(`^[a-z]+[0-9]+$`)
	gpuCount   = regexp.MustCompile(`\s*×\s*[0-9]+\s*$`)
)

// table is one HTML table: its header cells and its body rows, as text.
type table struct {
	header []string
	rows   [][]string
}

// availability is a parsed availability table: its regions in page order and, per row label, the note of each region the
// row's plans are offered in. The GPU table's rows are keyed by gpuKey, and names holds each key's model as the table
// spells it.
type availability struct {
	regions []string
	rows    map[string]map[string]string
	names   map[string]string
}

// gpuModel reduces a GPU description such as "NVIDIA HGX H100×8" or "AMD Instinct™ MI300X" to the model, "H100" or
// "MI300X" (see collector.GPUModel). The availability page names models the same way, with a qualifier after a comma
// ("NVIDIA B300, air-cooled").
func gpuModel(s string) string {
	return collector.GPUModel(gpuCount.ReplaceAllString(s, ""))
}

// tables returns the page's tables keyed by their lowercase title, the first header cell. A repeated title keeps the first.
func tables(page []byte) (map[string]table, error) {
	all, aErr := pageTables(page)

	if aErr != nil {
		return nil, aErr
	}

	out := map[string]table{}

	for _, t := range all {
		title := strings.ToLower(collector.Cell(t.header, 0))

		if _, seen := out[title]; !seen && title != "" {
			out[title] = t
		}
	}

	return out, nil
}

// pageTables returns every table of the page, in page order.
func pageTables(page []byte) ([]table, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	var out []table

	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.DataAtom == atom.Table {
			out = append(out, readTable(n))
		}
	}

	return out, nil
}

// volumeRegions returns the regions, in page order, of the volumesRow row, which is in a table titled "Product" (another
// table of that title lists Bare Metal GPUs, and its rows carry notes such as "Available: Private preview" that parse
// rejects, so the row is read alone). It fails with format_changed when no table has the row or a cell of it does not
// parse.
func volumeRegions(page []byte) ([]string, error) {
	all, aErr := pageTables(page)

	if aErr != nil {
		return nil, aErr
	}

	for _, t := range all {
		if row := volumesRowOf(t); row != nil {
			a, pErr := table{header: t.header, rows: [][]string{row}}.parse()

			if pErr != nil {
				return nil, pErr
			}

			return a.regionsFor(volumesRow, ""), nil
		}
	}

	return nil, collector.Fail(collector.ClassFormat)
}

// volumesRowOf returns the volumesRow row of t, or nil.
func volumesRowOf(t table) []string {
	for _, row := range t.rows {
		if collector.Cell(row, 0) == volumesRow {
			return row
		}
	}

	return nil
}

func readTable(n *html.Node) table {
	var t table

	for d := range n.Descendants() {
		switch {
		case d.Type != html.ElementNode:
		case d.DataAtom == atom.Th:
			t.header = append(t.header, text(d))
		case d.DataAtom == atom.Tr:
			var cells []string

			for c := range d.ChildNodes() {
				if c.Type == html.ElementNode && c.DataAtom == atom.Td {
					cells = append(cells, text(c))
				}
			}

			if len(cells) > 0 {
				t.rows = append(t.rows, cells)
			}
		}
	}

	return t
}

// text is the text of n with runs of white space collapsed.
func text(n *html.Node) string {
	var b strings.Builder

	for d := range n.Descendants() {
		if d.Type == html.TextNode {
			b.WriteString(d.Data)
		}
	}

	return strings.Join(strings.Fields(b.String()), " ")
}

// parse reads t as an availability table, failing with format_changed on a header that is not a region code, a cell that
// is neither empty, available nor limited, or a note outside limits.
func (t table) parse() (*availability, error) {
	a := &availability{rows: map[string]map[string]string{}}

	for _, h := range t.header[min(1, len(t.header)):] {
		region := strings.ToLower(h)

		if !regionCode.MatchString(region) {
			return nil, collector.Fail(collector.ClassFormat)
		}

		a.regions = append(a.regions, region)
	}

	for _, row := range t.rows {
		label := collector.Cell(row, 0)
		offered := map[string]string{}

		for i, region := range a.regions {
			note, ok, sErr := status(collector.Cell(row, i+1), t.header[i+1])

			if sErr != nil {
				return nil, sErr
			}

			if ok {
				offered[region] = note
			}
		}

		if _, seen := a.rows[label]; !seen && label != "" {
			a.rows[label] = offered
		}
	}

	return a, nil
}

// status parses a cell under the region heading header: whether the region offers the row's plans, and its note.
func status(c string, header string) (string, bool, error) {
	s, _ := strings.CutPrefix(c, header+":")
	s = strings.TrimSpace(s)

	if s == "" {
		return "", false, nil
	}

	if s == available {
		return "", true, nil
	}

	note, ok := strings.CutPrefix(s, limited)
	note = strings.TrimSpace(note)

	if _, known := limits[note]; !ok || note == "" || !known {
		return "", false, collector.Fail(collector.ClassFormat)
	}

	return note, true, nil
}

// offered returns the regions, in page order, that offer any row's plans.
func (a *availability) offered() []string {
	var out []string

	for _, region := range a.regions {
		for _, row := range a.rows {
			if _, ok := row[region]; ok {
				out = append(out, region)

				break
			}
		}
	}

	return out
}

// regionsFor returns the regions of row, in page order, whose note allows the CPU option.
func (a *availability) regionsFor(row string, option string) []string {
	var out []string
	offered := a.rows[row]

	for _, region := range a.regions {
		if note, ok := offered[region]; ok && limits[note](option) {
			out = append(out, region)
		}
	}

	return out
}

// trimAvailability keeps the tables the collector reads, in the shape tables parses: the Droplets and on-demand GPU tables
// and the table with the volumesRow row.
func trimAvailability(page []byte) ([]byte, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	var b bytes.Buffer

	b.WriteString("<!doctype html><html><body>\n")

	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.DataAtom != atom.Table {
			continue
		}

		t := readTable(n)
		title := strings.ToLower(collector.Cell(t.header, 0))

		if title != dropletTable && title != gpuTable {
			if volumesRowOf(t) == nil {
				continue
			}

			keepVolumesRow(n)
		}

		if err := html.Render(&b, n); err != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		b.WriteString("\n")
	}

	b.WriteString("</body></html>\n")

	return b.Bytes(), nil
}

// keepVolumesRow removes the body rows of table n but the volumesRow row.
func keepVolumesRow(n *html.Node) {
	var drop []*html.Node

	for d := range n.Descendants() {
		if d.Type != html.ElementNode || d.DataAtom != atom.Tr {
			continue
		}

		if label := firstCell(d); label != nil && text(label) != volumesRow {
			drop = append(drop, d)
		}
	}

	for _, d := range drop {
		d.Parent.RemoveChild(d)
	}
}

// firstCell returns the first td of row tr, or nil for a header row.
func firstCell(tr *html.Node) *html.Node {
	for c := range tr.ChildNodes() {
		if c.Type == html.ElementNode && c.DataAtom == atom.Td {
			return c
		}
	}

	return nil
}
