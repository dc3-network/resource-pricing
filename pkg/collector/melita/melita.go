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

// Package melita collects Melita Business Smart Cloud VPS list prices from its public Cloud VPS page
// (www.melitabusiness.com/hosting-cloud/cloud-vps/), which is server-rendered: one pricing card per server (Server A to F)
// listing its specs and a "from" price per month for Linux and for Windows. Melita sells monthly, in EUR, and states no VAT
// treatment, so every record is published as stated with attrs.tax_included unknown. Only the Linux prices are read.
package melita

import (
	"bytes"
	"context"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	// ID is the source registry id.
	ID           = "melita"
	provider     = "melita"
	pageURL      = "https://www.melitabusiness.com/hosting-cloud/cloud-vps/"
	currency     = "EUR"
	maxPageBytes = 8 << 20
	// linux is the data-os of a card's Linux price; its Windows price (data-os Windows) includes a licence and is not read.
	linux = "Linux"
	// taxUnknown is attrs.tax_included of a price whose VAT treatment the page does not state.
	taxUnknown = "unknown"
)

// A pricing card (div.card) holds an h4.pricing-table-title naming the server after a span.os ("<span class="os">Linux</span>
// Server A"), a ul of li.check-icon specs ("1 CPU Core", "1GB RAM", "50GB Encrypted Disk Capacity", "0.5TB Monthly
// Bandwidth", "1 Public IP", ...), and a div.price-container with p.price-from ("from"), an h4.price with one span per
// operating system (data-os="Linux": "€58"), and a p stating "per month".
const (
	classTitle     = "pricing-table-title"
	classOS        = "os"
	classSpec      = "check-icon"
	classContainer = "price-container"
	classFrom      = "price-from"
	classPrice     = "price"
	perMonth       = "per month"
)

// Sanity floor that catches a change of upstream format: today the page offers 6 servers.
const minServers = 5

// regions are Melita's DC3 Latency Atlas regions: its one data centre, which the page names only as in Malta.
var regions = []string{"mt-madliena"}

var (
	cpuText  = regexp.MustCompile(`^([0-9]+) CPU Cores?$`)
	ramText  = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) ?([MGT]i?B) RAM$`)
	diskText = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) ?([MGT]i?B) Encrypted Disk Capacity$`)
	euroText = regexp.MustCompile(`^€\s*([0-9]+(?:\.[0-9]+)?)$`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Melita.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Melita collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// server is a pricing card as the page states it: the name, its spec lines, whether its price is a "from" price per month,
// and its Linux price.
type server struct {
	name     string
	specs    []string
	from     bool
	perMonth bool
	price    string
}

// Collect emits one on-demand record per server, at its Linux price, in Melita's region.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	page, gErr := c.client.GetBytes(ctx, pageURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	list, sErr := servers(page)

	if sErr != nil {
		return nil, sErr
	}

	return offers(list)
}

// servers returns the pricing cards of the page in page order.
func servers(page []byte) ([]server, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	var out []server

	for n := range doc.Descendants() {
		if !hasClass(n, classTitle) {
			continue
		}

		// The title's grandparent is the card: div.card > div.card-details > h4.
		card := n.Parent

		if card != nil {
			card = card.Parent
		}

		out = append(out, readCard(n, card))
	}

	return out, nil
}

// readCard reads the card holding title.
func readCard(title *html.Node, card *html.Node) server {
	s := server{name: strings.TrimSpace(strings.TrimPrefix(text(title), text(find(title, classOS))))}

	if card == nil {
		return s
	}

	for d := range card.Descendants() {
		if hasClass(d, classSpec) {
			s.specs = append(s.specs, text(d))
		}
	}

	container := find(card, classContainer)
	s.from = text(find(container, classFrom)) == "from"
	s.perMonth = strings.Contains(text(container), perMonth)

	for d := range descendants(find(container, classPrice)) {
		if d.Type == html.ElementNode && d.DataAtom == atom.Span && attr(d, "data-os") == linux {
			s.price = text(d)
		}
	}

	return s
}

// offers builds the records of list, failing with format_changed when too few servers are offered, a server does not
// parse, or two servers share a name.
func offers(list []server) (*collector.Result, error) {
	if len(list) < minServers {
		return nil, collector.Fail(collector.ClassFormat)
	}

	out := make([]*model.CloudOffer, 0, len(list))
	seen := map[string]bool{}

	for _, s := range list {
		o, oErr := offer(s)

		if oErr != nil {
			return nil, oErr
		}

		if seen[o.GetSku()] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[o.GetSku()] = true
		out = append(out, o)
	}

	return &collector.Result{Offers: collector.ExpandGlobal(out, regions)}, nil
}

// offer returns the global record of s at its Linux price per month over collector.MonthHours, failing with format_changed
// when its name, specs or price do not parse, or the price is not a "from" price per month. The sku is the name with its
// spaces as hyphens, "Server-A".
func offer(s server) (*model.CloudOffer, error) {
	sku := strings.Join(strings.Fields(s.name), "-")
	res, ok := resources(s.specs)
	stated, sErr := decimal.Normalize(collector.FirstSubmatch(euroText, s.price))

	if sku == "" || !ok || !s.from || !s.perMonth || sErr != nil || !decimal.Positive(stated) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	monthly, _ := new(big.Rat).SetString(stated)

	return &model.CloudOffer{
		Id:        provider + ":" + collector.Global + ":" + sku + ":on_demand",
		Provider:  provider,
		Region:    collector.Global,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: collector.MonthlyToHourly(monthly)}},
		Attrs:     map[string]string{"stated_price": stated, "stated_unit": "month", "tax_included": taxUnknown},
		Source:    ID,
	}, nil
}

// resources returns the specs a card lists, or false when it does not list exactly one CPU, RAM and disk line that parse.
// CPU cores are the server's vCPUs; RAM and disk are taken in the unit stated ("1GB RAM"; GB is 10^9 bytes): 1 GB is
// 0.931322574615478515625 GiB.
func resources(specs []string) (*model.Resources, bool) {
	var cpus, rams, disks []string

	for _, line := range specs {
		switch {
		case cpuText.MatchString(line):
			cpus = append(cpus, line)
		case ramText.MatchString(line):
			rams = append(rams, line)
		case diskText.MatchString(line):
			disks = append(disks, line)
		}
	}

	if len(cpus) != 1 || len(rams) != 1 || len(disks) != 1 {
		return nil, false
	}

	memory, mUnit := size(ramText, rams[0])
	disk, dUnit := size(diskText, disks[0])
	res := &model.Resources{Vcpu: collector.Number(collector.FirstSubmatch(cpuText, cpus[0])), MemoryGib: mUnit.GiB(memory), StorageGb: dUnit.GB(disk)}

	return res, res.GetVcpu() > 0 && res.GetMemoryGib() > 0 && res.GetStorageGb() > 0
}

// size returns the figure and unit of a line matched by re; the regular expressions admit only known units.
func size(re *regexp.Regexp, line string) (float64, collector.Unit) {
	m := re.FindStringSubmatch(line)
	u, _ := collector.ParseUnit(m[2])

	return collector.Number(m[1]), u
}

// descendants returns n's descendants, or none for nil.
func descendants(n *html.Node) func(func(*html.Node) bool) {
	if n == nil {
		return func(func(*html.Node) bool) {}
	}

	return n.Descendants()
}

// find returns the first descendant of n (or n) with class, or nil.
func find(n *html.Node, class string) *html.Node {
	for d := range descendants(n) {
		if hasClass(d, class) {
			return d
		}
	}

	return nil
}

func hasClass(n *html.Node, class string) bool {
	return n != nil && n.Type == html.ElementNode && slices.Contains(strings.Fields(attr(n, "class")), class)
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}

	return ""
}

// text is the text of n with runs of white space collapsed, or "" for nil.
func text(n *html.Node) string {
	var b strings.Builder

	for d := range descendants(n) {
		if d.Type == html.TextNode {
			b.WriteString(d.Data + " ")
		}
	}

	return strings.Join(strings.Fields(b.String()), " ")
}

// TrimFixture keeps what the collector reads of the page: its pricing cards.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	doc, pErr := html.Parse(bytes.NewReader(body))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	var b bytes.Buffer

	b.WriteString("<!doctype html><html><body>\n")

	for n := range doc.Descendants() {
		if !hasClass(n, classTitle) || n.Parent == nil || n.Parent.Parent == nil {
			continue
		}

		if err := html.Render(&b, n.Parent.Parent); err != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		b.WriteString("\n")
	}

	b.WriteString("</body></html>\n")

	return b.Bytes(), nil
}
