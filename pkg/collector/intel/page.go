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

package intel

import (
	"bytes"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The ARK pages are server-rendered. The ARK home page (ark.html) lists the product families as div[data-panel-key] labels
// ("Intel® Xeon® Processors", PanelLabel595) and, per family, a div[data-parent-panel-key] panel linking its series pages
// (/content/www/us/en/ark/products/series/<id>/<slug>.html). A series page is a table with one tr[data-product-id] per
// product, whose td.ark-product-name links the product's specifications page (/content/www/us/en/products/sku/<id>/...) with
// the product's name. The compare page (products/compare.html?productIds=...) states each specification of each product in
// a desktop table cell td[data-product-id][data-key="CoreCount"] (and again in a mobile table of spans, not read).
const (
	panelKeyAttr  = "data-panel-key"
	panelAttr     = "data-parent-panel-key"
	productIDAttr = "data-product-id"
	specKeyAttr   = "data-key"
	className     = "ark-product-name"
	// xeonFamily is the label of the Xeon family on the ARK home page.
	xeonFamily = "Intel® Xeon® Processors"
)

var (
	// seriesLink is a link to a series page: /content/www/us/en/ark/products/series/240357/intel-xeon-6-processors.html.
	seriesLink = regexp.MustCompile(`^/content/www/us/en/ark/products/series/[0-9]+/[a-z0-9-]+\.html$`)
	// productLink is a series page's link to a product's specifications page; its group is the product id.
	productLink = regexp.MustCompile(`^/content/www/us/en/products/sku/([0-9]+)/[a-z0-9-]+/specifications\.html$`)
)

// product is one row of a series page, as the page states it.
type product struct {
	id   string
	name string
}

// parseHTML parses a page, failing with decode_error when it is not HTML.
func parseHTML(page []byte) (*html.Node, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	return doc, nil
}

// xeonPanel returns the Xeon family's panel of the ARK home page, or nil when the page has no such family.
func xeonPanel(doc *html.Node) *html.Node {
	key := ""

	for n := range doc.Descendants() {
		if attr(n, panelKeyAttr) != "" && text(n) == xeonFamily {
			key = attr(n, panelKeyAttr)

			break
		}
	}

	if key == "" {
		return nil
	}

	for n := range doc.Descendants() {
		if attr(n, panelAttr) == key {
			return n
		}
	}

	return nil
}

// xeonSeries returns the paths of the series pages the ARK home page's Xeon panel links to, in page order, failing with
// format_changed when the panel is missing or links implausibly few series.
func xeonSeries(page []byte) ([]string, error) {
	doc, pErr := parseHTML(page)

	if pErr != nil {
		return nil, pErr
	}

	panel := xeonPanel(doc)

	if panel == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var out []string

	for n := range panel.Descendants() {
		if href := attr(n, "href"); n.DataAtom == atom.A && seriesLink.MatchString(href) && !slices.Contains(out, href) {
			out = append(out, href)
		}
	}

	if len(out) < minSeries {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// seriesProducts returns the products of a series page in page order, failing with format_changed on a row whose link or
// name is missing or names another product.
func seriesProducts(page []byte) ([]product, error) {
	doc, pErr := parseHTML(page)

	if pErr != nil {
		return nil, pErr
	}

	var out []product

	for n := range doc.Descendants() {
		if n.DataAtom != atom.Tr || attr(n, productIDAttr) == "" {
			continue
		}

		p, ok := readRow(n)

		if !ok {
			return nil, collector.Fail(collector.ClassFormat)
		}

		out = append(out, p)
	}

	return out, nil
}

// readRow reads a series row, reporting false unless its name cell links the row's own product and names it.
func readRow(n *html.Node) (product, bool) {
	p := product{id: attr(n, productIDAttr)}

	for d := range n.Descendants() {
		if !hasClass(d, className) {
			continue
		}

		for a := range d.Descendants() {
			if a.DataAtom == atom.A && collector.FirstSubmatch(productLink, attr(a, "href")) == p.id {
				p.name = text(a)
			}
		}
	}

	return p, p.name != ""
}

// compareSpecs reads the desktop table of a compare page: each product's stated value of each key in keys, by product id.
// It streams the page, which states some 200 specifications of each product (about 14 MB for 100 products), and fails
// with format_changed when a product states a key twice with different values.
func compareSpecs(r io.Reader, keys map[string]string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	z := html.NewTokenizer(r)

	var pid, key string

	var b strings.Builder

	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() != io.EOF {
				return nil, collector.Fail(collector.ClassDecode)
			}

			return out, nil
		case html.StartTagToken:
			t := z.Token()

			if t.DataAtom != atom.Td {
				continue
			}

			pid, key = tokenAttr(t, productIDAttr), tokenAttr(t, specKeyAttr)
			b.Reset()

			if _, ok := keys[key]; !ok || pid == "" {
				pid, key = "", ""
			}
		case html.TextToken:
			if key != "" {
				b.Write(z.Text())
				b.WriteString(" ")
			}
		case html.EndTagToken:
			if key == "" || z.Token().DataAtom != atom.Td {
				continue
			}

			v := strings.Join(strings.Fields(b.String()), " ")

			if out[pid] == nil {
				out[pid] = map[string]string{}
			}

			if prev, ok := out[pid][key]; ok && prev != v {
				return nil, collector.Fail(collector.ClassFormat)
			}

			out[pid][key] = v
			pid, key = "", ""
		}
	}
}

func hasClass(n *html.Node, class string) bool {
	return n != nil && n.Type == html.ElementNode && slices.Contains(strings.Fields(attr(n, "class")), class)
}

func attr(n *html.Node, key string) string {
	if n == nil || n.Type != html.ElementNode {
		return ""
	}

	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}

	return ""
}

func tokenAttr(t html.Token, key string) string {
	for _, a := range t.Attr {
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

// trimHome keeps what the collector reads of the ARK home page: the Xeon family's label and panel, in the shape xeonSeries
// parses.
func trimHome(page []byte) ([]byte, error) {
	doc, pErr := parseHTML(page)

	if pErr != nil {
		return nil, pErr
	}

	panel := xeonPanel(doc)

	if panel == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	label := `<div ` + panelKeyAttr + `="` + html.EscapeString(attr(panel, panelAttr)) + `"><span>` + html.EscapeString(xeonFamily) + `</span></div>`

	return render([]*html.Node{panel}, label)
}

// trimSeries keeps the product rows of a series page, each reduced to its id and its name cell's link, in the shape
// seriesProducts parses. A row that does not read is kept without its name, so that replay fails as the page would.
func trimSeries(page []byte) ([]byte, error) {
	doc, pErr := parseHTML(page)

	if pErr != nil {
		return nil, pErr
	}

	var b strings.Builder

	b.WriteString("<!doctype html><html><body><table><tbody>\n")

	for n := range doc.Descendants() {
		if n.DataAtom != atom.Tr || attr(n, productIDAttr) == "" {
			continue
		}

		p, _ := readRow(n)
		id := html.EscapeString(p.id)
		b.WriteString(`<tr ` + productIDAttr + `="` + id + `">`)

		if p.name != "" {
			b.WriteString(`<td class="` + className + `"><a href="/content/www/us/en/products/sku/` + id + `/product/specifications.html">` + html.EscapeString(p.name) + `</a></td>`)
		}

		b.WriteString("</tr>\n")
	}

	b.WriteString("</tbody></table></body></html>\n")

	return []byte(b.String()), nil
}

// trimCompare keeps the cells of a compare page that compareSpecs reads, one per product and key.
func trimCompare(page []byte) ([]byte, error) {
	specs, sErr := compareSpecs(bytes.NewReader(page), specKeys)

	if sErr != nil {
		return nil, sErr
	}

	var b strings.Builder

	b.WriteString("<!doctype html><html><body><table><tbody>\n")

	for _, pid := range slices.Sorted(maps.Keys(specs)) {
		b.WriteString("<tr>")

		for _, key := range slices.Sorted(maps.Keys(specs[pid])) {
			b.WriteString(`<td ` + productIDAttr + `="` + html.EscapeString(pid) + `" ` + specKeyAttr + `="` + html.EscapeString(key) + `">` + html.EscapeString(specs[pid][key]) + `</td>`)
		}

		b.WriteString("</tr>\n")
	}

	b.WriteString("</tbody></table></body></html>\n")

	return []byte(b.String()), nil
}

// render renders prefix and nodes as a minimal page.
func render(nodes []*html.Node, prefix string) ([]byte, error) {
	var b bytes.Buffer

	b.WriteString("<!doctype html><html><body>\n" + prefix + "\n")

	for _, n := range nodes {
		if err := html.Render(&b, n); err != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		b.WriteString("\n")
	}

	b.WriteString("</body></html>\n")

	return b.Bytes(), nil
}
