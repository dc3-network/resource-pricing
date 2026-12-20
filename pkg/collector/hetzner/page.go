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

package hetzner

import (
	"bytes"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// A category page (www.hetzner.com/cloud/<category>/) is server-rendered: one div.cloud-matrix-product per server type,
// holding cells with the type's name, vCPUs and CPU badge, RAM ("4 GB"), drive ("40 GB" and a type label, "NVMe"), and a
// details container with one div.location-box per group of locations sold at one price. A box names its locations
// (span.flag-text, "NBG1"), the traffic it includes ("20 TB") and, in div.detail-price, a ho-price-container whose location
// attribute lists the box's locations ("NBG1,HEL1") and whose product-key names the price-list products the price adds up
// ("CLOUD_132+CLOUD_21": the server type and the primary IPv4 every server is created with by default). Its visually hidden
// text states that sum per month, net: "€ 5.99 per month, excl. VAT". A type Hetzner cannot currently deliver has the
// class not-available.
const (
	classRow         = "cloud-matrix-product"
	classUnavailable = "not-available"
	className        = "name-cell"
	classCPU         = "cpu-cell"
	classCPUBadge    = "arch-type-badge"
	classRAM         = "ram-cell"
	classDrive       = "drive-cell"
	classDriveType   = "product-cloud-drive-label"
	classBox         = "location-box"
	classFlag        = "flag-text"
	classTraffic     = "traffic-info-amount"
	classDetailPrice = "detail-price"
	classHidden      = "visually-hidden"
	priceElement     = "ho-price-container"
)

var (
	// categoryLink is a link of the cloud overview page to a category page: /cloud/cost-optimized/.
	categoryLink = regexp.MustCompile(`^(?:https://www\.hetzner\.com)?/cloud/([a-z0-9-]+)/?$`)
	// netMonthly is a box's visually hidden price: the monthly sum in EUR, net of VAT.
	netMonthly = regexp.MustCompile(`^€\s*([0-9][0-9,]*(?:\.[0-9]+)?) per month, excl\. VAT$`)
	// location is a datacenter location as the page writes it: NBG1, HEL1, ASH.
	location = regexp.MustCompile(`^[A-Z]+[0-9]*$`)
)

// serverType is one row of a category page, as the page states it.
type serverType struct {
	name        string
	category    string
	vcpu        string
	cpu         string
	memory      string
	drive       string
	driveType   string
	unavailable bool
	boxes       []box
}

// box is a row's group of locations sold at one price: the locations, the price-list products its price adds up, the
// stated net monthly sum in EUR and the included traffic.
type box struct {
	locations []string
	products  []string
	monthly   string
	traffic   string
}

// parseHTML parses a page, failing with decode_error when it is not HTML.
func parseHTML(page []byte) (*html.Node, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	return doc, nil
}

// categories returns the category slugs the cloud overview page links to, sorted.
func categories(page []byte) ([]string, error) {
	doc, pErr := parseHTML(page)

	if pErr != nil {
		return nil, pErr
	}

	var out []string

	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.DataAtom != atom.A {
			continue
		}

		if slug := collector.FirstSubmatch(categoryLink, attr(n, "href")); slug != "" && !slices.Contains(out, slug) {
			out = append(out, slug)
		}
	}

	slices.Sort(out)

	return out, nil
}

// serverTypes returns the rows of a category page in page order, failing with format_changed on a row that does not parse.
func serverTypes(page []byte, category string) ([]serverType, error) {
	doc, pErr := parseHTML(page)

	if pErr != nil {
		return nil, pErr
	}

	var out []serverType

	for n := range doc.Descendants() {
		if !hasClass(n, classRow) {
			continue
		}

		t, ok := readRow(n, category)

		if !ok {
			return nil, collector.Fail(collector.ClassFormat)
		}

		out = append(out, t)
	}

	return out, nil
}

// readRow reads a row, reporting false when its name, specs or a location box are missing.
func readRow(n *html.Node, category string) (serverType, bool) {
	cpu := strings.Fields(text(find(n, classCPU)))
	t := serverType{
		name:        text(find(n, className)),
		category:    category,
		cpu:         strings.ReplaceAll(text(find(n, classCPUBadge)), "®", ""),
		memory:      text(find(n, classRAM)),
		driveType:   text(find(n, classDriveType)),
		unavailable: hasClass(n, classUnavailable),
	}

	if len(cpu) > 0 {
		t.vcpu = cpu[0]
	}

	// The drive cell holds the size and, after it, the type label.
	if drive := strings.Fields(text(find(n, classDrive))); len(drive) >= 2 {
		t.drive = drive[0] + " " + drive[1]
	}

	for d := range n.Descendants() {
		if !hasClass(d, classBox) {
			continue
		}

		b, ok := readBox(d)

		if !ok {
			return t, false
		}

		t.boxes = append(t.boxes, b)
	}

	return t, t.name != "" && t.vcpu != "" && t.memory != "" && t.drive != "" && len(t.boxes) > 0
}

// readBox reads a location box, reporting false when its locations disagree with its price's or its price is not a net
// monthly sum in EUR.
func readBox(n *html.Node) (box, bool) {
	var b box

	for d := range n.Descendants() {
		if hasClass(d, classFlag) {
			b.locations = append(b.locations, text(d))
		}
	}

	b.traffic = text(find(n, classTraffic))
	price := element(find(n, classDetailPrice), priceElement)
	b.products = strings.Split(attr(price, "product-key"), "+")
	b.monthly = strings.ReplaceAll(collector.FirstSubmatch(netMonthly, text(find(price, classHidden))), ",", "")
	priced := strings.Split(attr(price, "location"), ",")

	for _, l := range b.locations {
		if !location.MatchString(l) {
			return b, false
		}
	}

	return b, len(b.locations) > 0 && slices.Equal(priced, b.locations) && !slices.Contains(b.products, "") && b.monthly != ""
}

// find returns the first descendant of n (or n) with class, or nil.
func find(n *html.Node, class string) *html.Node {
	if n == nil || hasClass(n, class) {
		return n
	}

	for d := range n.Descendants() {
		if hasClass(d, class) {
			return d
		}
	}

	return nil
}

// element returns the first descendant element of n named name, or nil.
func element(n *html.Node, name string) *html.Node {
	if n == nil {
		return nil
	}

	for d := range n.Descendants() {
		if d.Type == html.ElementNode && d.Data == name {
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

// trimPage keeps what the collector reads of a page: the category links of the overview page and the rows of a category
// page, in the shape categories and serverTypes parse.
func trimPage(page []byte) ([]byte, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	var b bytes.Buffer

	b.WriteString("<!doctype html><html><body>\n")

	for n := range doc.Descendants() {
		link := n.Type == html.ElementNode && n.DataAtom == atom.A && categoryLink.MatchString(attr(n, "href"))

		if !link && !hasClass(n, classRow) {
			continue
		}

		if err := html.Render(&b, n); err != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		b.WriteString("\n")
	}

	b.WriteString("</body></html>\n")

	return b.Bytes(), nil
}
