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
	"bytes"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// table is one HTML table: the lowercase cells of its first row, and every later row.
type table struct {
	header []string
	rows   []row
}

// row is a table row: the text of its cells (th and td, in order) and the price list part numbers (data-partnumber) of the
// elements inside it.
type row struct {
	cells []string
	parts []string
}

// tables returns the tables of an HTML page in page order. Cell text leaves out footnote marks (sup elements), which the
// pages write against a value ("BM.DenseIO.E5.128<sup>1</sup>"), and collapses runs of white space.
func tables(page []byte) ([]table, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	var out []table

	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.DataAtom != atom.Table {
			continue
		}

		var t table

		for tr := range n.Descendants() {
			if tr.Type != html.ElementNode || tr.DataAtom != atom.Tr {
				continue
			}

			r := readRow(tr)

			if t.header == nil {
				t.header = lower(r.cells)

				continue
			}

			t.rows = append(t.rows, r)
		}

		out = append(out, t)
	}

	return out, nil
}

func readRow(tr *html.Node) row {
	var r row

	for c := range tr.ChildNodes() {
		if c.Type == html.ElementNode && (c.DataAtom == atom.Th || c.DataAtom == atom.Td) {
			r.cells = append(r.cells, text(c))
		}
	}

	for d := range tr.Descendants() {
		if d.Type != html.ElementNode {
			continue
		}

		for _, a := range d.Attr {
			if a.Key == "data-partnumber" {
				r.parts = append(r.parts, a.Val)
			}
		}
	}

	return r
}

// text is the text of n without footnote marks, with runs of white space collapsed.
func text(n *html.Node) string {
	var b strings.Builder

	var walk func(*html.Node)

	walk = func(m *html.Node) {
		for c := range m.ChildNodes() {
			switch {
			case c.Type == html.TextNode:
				b.WriteString(c.Data + " ")
			case c.Type == html.ElementNode && c.DataAtom != atom.Sup:
				walk(c)
			}
		}
	}

	walk(n)

	return strings.Join(strings.Fields(b.String()), " ")
}

// column returns the index of the first header cell equal to one of names (lowercase), or -1.
func (t table) column(names ...string) int {
	for i, h := range t.header {
		for _, n := range names {
			if h == n {
				return i
			}
		}
	}

	return -1
}

// firstWord is the first word of a cell: a shape name without the notes the pages write after it ("VM.GPU.A10.1 (new)",
// "BM.Standard.A1.160 See Arm-Based Compute.").
func firstWord(cell string) string {
	w, _, _ := strings.Cut(cell, " ")

	return w
}

func lower(cells []string) []string {
	out := make([]string, len(cells))

	for i, c := range cells {
		out[i] = strings.ToLower(c)
	}

	return out
}
