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

package cl8

import (
	"bytes"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The miCloud VPS page is server-rendered. Its packages are in two tab panes, monthly (id monthlystandard-cloud-vps) and
// yearly, each holding a table.pricing-table: a header cell per package with its name in an h5 ("VPS-1") and its price in
// a span.price ("€9.50 <small>/ month</small>"), then one body row per spec, a th.sticky-col label ("Ram", "CPU", "Disk",
// "Monthly Bandwidth") and a cell per package in header order ("1GB", "1", "20GB", "Unlimited"). Only the monthly pane is
// read.
const (
	monthlyPane = "monthly"
	classPane   = "tab-pane"
	classTable  = "pricing-table"
	classPrice  = "price"
	classLabel  = "sticky-col"
	labelRAM    = "Ram"
	labelCPU    = "CPU"
	labelDisk   = "Disk"
)

// vps is one package of the monthly table, as the page states it.
type vps struct {
	name  string
	price string
	ram   string
	cpu   string
	disk  string
}

// packages returns the packages of the monthly table in page order, failing with format_changed when the page has no
// monthly table, or a package lacks its name or price, or the RAM, CPU or Disk row does not have a cell for every package.
func packages(page []byte) ([]vps, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	table := find(monthlyTab(doc), classTable)

	if table == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var out []vps

	rows := map[string][]string{}

	for n := range table.Descendants() {
		switch {
		case n.Type != html.ElementNode:
		case n.DataAtom == atom.Th && element(n, atom.H5) != nil:
			out = append(out, vps{name: text(element(n, atom.H5)), price: text(find(n, classPrice))})
		case n.DataAtom == atom.Tr && find(n, classLabel) != nil:
			rows[text(find(n, classLabel))] = cells(n)
		}
	}

	for _, label := range []string{labelRAM, labelCPU, labelDisk} {
		if len(rows[label]) != len(out) {
			return nil, collector.Fail(collector.ClassFormat)
		}
	}

	for i := range out {
		out[i].ram, out[i].cpu, out[i].disk = rows[labelRAM][i], rows[labelCPU][i], rows[labelDisk][i]

		if out[i].name == "" || out[i].price == "" {
			return nil, collector.Fail(collector.ClassFormat)
		}
	}

	return out, nil
}

// monthlyTab returns the monthly tab pane, or nil.
func monthlyTab(doc *html.Node) *html.Node {
	for n := range doc.Descendants() {
		if hasClass(n, classPane) && strings.HasPrefix(attr(n, "id"), monthlyPane) {
			return n
		}
	}

	return nil
}

// cells returns the text of each td of a row, in order.
func cells(row *html.Node) []string {
	var out []string

	for c := range row.ChildNodes() {
		if c.Type == html.ElementNode && c.DataAtom == atom.Td {
			out = append(out, text(c))
		}
	}

	return out
}

// find returns the first descendant of n with class, or nil.
func find(n *html.Node, class string) *html.Node {
	if n == nil {
		return nil
	}

	for d := range n.Descendants() {
		if hasClass(d, class) {
			return d
		}
	}

	return nil
}

// element returns the first descendant element of n of type a, or nil.
func element(n *html.Node, a atom.Atom) *html.Node {
	for d := range n.Descendants() {
		if d.Type == html.ElementNode && d.DataAtom == a {
			return d
		}
	}

	return nil
}

func hasClass(n *html.Node, class string) bool {
	return n != nil && n.Type == html.ElementNode && slices.Contains(strings.Fields(attr(n, "class")), class)
}

func attr(n *html.Node, key string) string {
	if n == nil {
		return ""
	}

	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}

	return ""
}

// text is the text of n with runs of white space collapsed, or "" for nil.
func text(n *html.Node) string {
	if n == nil {
		return ""
	}

	var b strings.Builder

	for d := range n.Descendants() {
		if d.Type == html.TextNode {
			b.WriteString(d.Data + " ")
		}
	}

	return strings.Join(strings.Fields(b.String()), " ")
}
