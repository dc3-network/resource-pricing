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

package hqserv

import (
	"bytes"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The Cyprus page is server-rendered. Its plan table has one row per plan: a cell with the processor (div.hq-cpu, "2×
// Intel Xeon E5-2690 v4") and its cores, clock and sometimes threads (div.hq-clock, "28 cores, 2.6 GHz"), cells labelled
// (data-label) Memory and Storage holding the size in a b ("128 GB", "2× 800 GB") and its type in a span ("DDR4 ECC",
// "SSD"), IPv4 and Bandwidth cells, the price (div.hq-price, "€204/mo") and an order link (a.hq-buy). A schema.org
// Service in a JSON-LD script lists the same plans as an OfferCatalog: each Offer's url is the plan's order link and its
// priceSpecification states the price, its currency and its unit, MON (per month).
//
// The FAQ page (www.hqserv.co.il/faq) answers each question in a div.hq-qa, the question in an h3, the answer in a p.
const (
	classCPU    = "hq-cpu"
	classClock  = "hq-clock"
	classPrice  = "hq-price"
	classBuy    = "hq-buy"
	classQA     = "hq-qa"
	labelMemory = "Memory"
	labelDisk   = "Storage"
	ldScript    = "application/ld+json"
	monthUnit   = "MON"
	taxQuestion = "Are taxes included?"
)

// plan is one row of the plan table, as the page states it.
type plan struct {
	cpu      string
	clock    string
	memory   string
	storage  string
	diskType string
	price    string
	href     string
}

// catalog is the JSON-LD Service that lists the plans.
type catalog struct {
	Type    string `json:"@type"`
	Catalog struct {
		Offers []catalogOffer `json:"itemListElement"`
	} `json:"hasOfferCatalog"`
}

type catalogOffer struct {
	URL   string `json:"url"`
	Price struct {
		Price    json.Number `json:"price"`
		Currency string      `json:"priceCurrency"`
		UnitCode string      `json:"unitCode"`
	} `json:"priceSpecification"`
}

// parseHTML parses a page, failing with decode_error when it is not HTML.
func parseHTML(page []byte) (*html.Node, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	return doc, nil
}

// plans returns the rows of the plan table in page order, failing with format_changed when a row does not parse or the
// offer catalog does not list exactly the table's plans at the same monthly prices in EUR.
func plans(page []byte) ([]plan, error) {
	doc, pErr := parseHTML(page)

	if pErr != nil {
		return nil, pErr
	}

	var out []plan

	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.DataAtom != atom.Tr || find(n, classCPU) == nil {
			continue
		}

		p := readRow(n)

		if p.cpu == "" || p.clock == "" || p.memory == "" || p.storage == "" || p.price == "" || p.href == "" {
			return nil, collector.Fail(collector.ClassFormat)
		}

		out = append(out, p)
	}

	listed, cErr := catalogOffers(doc)

	if cErr != nil {
		return nil, cErr
	}

	if !matches(out, listed) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// readRow reads a row of the plan table; a missing cell leaves its field empty.
func readRow(n *html.Node) plan {
	disk := labelled(n, labelDisk)

	return plan{
		cpu:      text(find(n, classCPU)),
		clock:    text(find(n, classClock)),
		memory:   text(element(labelled(n, labelMemory), atom.B)),
		storage:  text(element(disk, atom.B)),
		diskType: text(element(disk, atom.Span)),
		price:    text(find(n, classPrice)),
		href:     attr(find(n, classBuy), "href"),
	}
}

// catalogOffers returns the offers of the page's JSON-LD offer catalog, failing with decode_error when a JSON-LD script
// does not decode and with format_changed when the page has no catalog.
func catalogOffers(doc *html.Node) ([]catalogOffer, error) {
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.DataAtom != atom.Script || attr(n, "type") != ldScript {
			continue
		}

		var c catalog

		if err := json.Unmarshal([]byte(text(n)), &c); err != nil {
			return nil, collector.Fail(collector.ClassDecode)
		}

		if c.Type == "Service" && len(c.Catalog.Offers) > 0 {
			return c.Catalog.Offers, nil
		}
	}

	return nil, collector.Fail(collector.ClassFormat)
}

// matches reports whether listed holds exactly the plans of rows, each by its order link (resolved against the page) at the
// row's price, in EUR per month.
func matches(rows []plan, listed []catalogOffer) bool {
	if len(rows) != len(listed) {
		return false
	}

	base, _ := url.Parse(pageURL)

	for _, p := range rows {
		ref, rErr := url.Parse(p.href)

		if rErr != nil {
			return false
		}

		link := base.ResolveReference(ref).String()
		i := slices.IndexFunc(listed, func(o catalogOffer) bool { return o.URL == link })

		if i < 0 || !samePrice(listed[i], strings.ReplaceAll(collector.FirstSubmatch(priceText, p.price), ",", "")) {
			return false
		}
	}

	return true
}

// samePrice reports whether o states the amount stated in EUR per month.
func samePrice(o catalogOffer, stated string) bool {
	a, aErr := decimal.Parse(stated)
	b, bErr := decimal.Parse(o.Price.Price.String())

	return aErr == nil && bErr == nil && a.Cmp(b) == 0 && o.Price.Currency == currency && o.Price.UnitCode == monthUnit
}

// taxIncluded checks that the FAQ still answers "Are taxes included?" with prices that include all taxes for customers
// outside Israel, failing with format_changed when it does not.
func taxIncluded(page []byte) error {
	doc, pErr := parseHTML(page)

	if pErr != nil {
		return pErr
	}

	for n := range doc.Descendants() {
		if hasClass(n, classQA) && text(element(n, atom.H3)) == taxQuestion && taxText.MatchString(text(element(n, atom.P))) {
			return nil
		}
	}

	return collector.Fail(collector.ClassFormat)
}

// labelled returns the first descendant cell of n whose data-label is label, or nil.
func labelled(n *html.Node, label string) *html.Node {
	for d := range n.Descendants() {
		if d.Type == html.ElementNode && d.DataAtom == atom.Td && attr(d, "data-label") == label {
			return d
		}
	}

	return nil
}

// find returns the first descendant of n with class, or nil.
func find(n *html.Node, class string) *html.Node {
	for d := range n.Descendants() {
		if hasClass(d, class) {
			return d
		}
	}

	return nil
}

// element returns the first descendant element of n of type a, or nil.
func element(n *html.Node, a atom.Atom) *html.Node {
	if n == nil {
		return nil
	}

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
