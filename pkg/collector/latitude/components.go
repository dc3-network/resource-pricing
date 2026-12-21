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

package latitude

import (
	"bytes"
	"encoding/json"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Block storage, internet egress and IPv4 addresses are priced on the storage and networking pricing pages, server-rendered
// Next.js pages like the compute pricing page:
//
//   - The storage page embeds the storage plans as the API's GET /plans/storage returns them (plansData.storage, camelCase
//     keys): per plan its type (volume is block storage) and, per region (a country), its USD price per month and the
//     locations that sell it. The plans state no unit; the page's table renders the block storage price "$0.08 / GB per
//     month", which every volume plan's price must equal.
//   - The networking page states the egress overage ("Outbound overage $0.01/GB", for all regions per the bandwidth docs)
//     and the free allowance ("all servers include 20TB free every month"), and a table of IP types with each one's
//     "Monthly IP Cost" and "Minimum quantity" ("1 IP": the price is per address). Bandwidth packages, sold in 10 TB
//     increments per country and billed monthly, are a prepaid commitment and are not published.
//   - The Elastic IPs docs name the locations Elastic IPs are not available in ("Elastic IPs are not available in the
//     **São Paulo (SAO)** location").
const (
	storageURL = "https://www.latitude.sh/pricing/storage"
	networkURL = "https://www.latitude.sh/pricing/networking"
	elasticURL = "https://www.latitude.sh/docs/networking/elastic-ips.md"
	// volumeType is the storage type of a block storage plan; filesystem and object plans are not block storage.
	volumeType = "volume"
	// blockService is the storage table's row of block storage.
	blockService = "block storage"
	// egressSku is the sku of internet egress.
	egressSku = "internet"
	// freeIP is the monthly cost of an IP type that is included at no charge (the management IP).
	freeIP = "free"
	// perAddress is the minimum quantity of an IP type priced per address.
	perAddress = "1 ip"
	// elasticSku is the sku of the IP type sold as Elastic IP, which the Elastic IPs docs limit by location.
	elasticSku = "elastic-ip"
)

// Sanity floors that catch a change of upstream format: today one volume plan is sold in 5 locations, and 2 IP types are
// priced (Additional IP and Elastic IP).
const (
	minVolumeSites = 3
	minIPTypes     = 2
)

var (
	// blockPrice is the storage table's block storage price: "$0.08 / GB per month".
	blockPrice = regexp.MustCompile(`^\$([0-9]+(?:\.[0-9]+)?) / GB per month$`)
	// overage and allowance are the networking page's egress overage price per GB and free monthly allowance per server.
	overage   = regexp.MustCompile(`Outbound overage \$([0-9]+(?:\.[0-9]+)?)/GB`)
	allowance = regexp.MustCompile(`all servers include ([0-9]+ ?[TG]B) free every month`)
	// ipCost is an IP type's monthly cost, of an IPv4 address: "$4", or "$4 (v4) / Free (v6)" where IPv6 is free.
	ipCost = regexp.MustCompile(`^\$([0-9]+(?:\.[0-9]+)?)(?: \(v4\) / Free \(v6\))?$`)
	// elasticExcluded is the docs' sentence naming the locations without Elastic IPs, and siteCode a location in it.
	elasticExcluded = regexp.MustCompile(`Elastic IPs are not available in ([^.]*?) locations?\b`)
	siteCode        = regexp.MustCompile(`\(([A-Z]+[0-9]*)\)`)
	nonWord         = regexp.MustCompile(`[^a-z0-9]+`)
)

// gibPerGB converts a price per GB to one per GiB: a GiB is 1.073741824 GB.
var gibPerGB = big.NewRat(int64(collector.GiB), int64(collector.GB))

// storageData is the storage pricing page's plans prop.
type storageData struct {
	Storage []storagePlan `json:"storage"`
}

type storagePlan struct {
	Attributes struct {
		Name    string          `json:"name"`
		Type    string          `json:"storagePlanStorageType"`
		Regions []storageRegion `json:"regions"`
	} `json:"attributes"`
}

// storageRegion is a country: the plan's price per month by currency and the locations that sell it.
type storageRegion struct {
	Name      string   `json:"name"`
	Locations []string `json:"locations"`
	Pricing   map[string]struct {
		Month *json.Number `json:"month"`
	} `json:"pricing"`
}

// table is an HTML table: its header cells, lowercase, and the text of each body row's cells.
type table struct {
	header []string
	rows   [][]string
}

// components returns the block storage records of the storage page, in the locations each volume plan lists, and the
// egress and IPv4 records of the networking page, in every location of sites, the locations the compute plans list.
func components(storagePage []byte, networkPage []byte, elasticDocs []byte, sites []string) ([]*model.CloudOffer, error) {
	out, vErr := volumes(storagePage)

	if vErr != nil {
		return nil, vErr
	}

	egress, eErr := egressOffer(networkPage)

	if eErr != nil {
		return nil, eErr
	}

	ips, iErr := ipOffers(networkPage)

	if iErr != nil {
		return nil, iErr
	}

	excluded := elasticSites(string(elasticDocs))
	elastic := slices.DeleteFunc(slices.Clone(sites), func(s string) bool { return slices.Contains(excluded, s) })
	out = append(out, collector.ExpandGlobal([]*model.CloudOffer{egress}, sites)...)

	for _, o := range ips {
		if o.GetSku() == elasticSku {
			out = append(out, collector.ExpandGlobal([]*model.CloudOffer{o}, elastic)...)

			continue
		}

		out = append(out, collector.ExpandGlobal([]*model.CloudOffer{o}, sites)...)
	}

	return out, nil
}

// volumes returns one record per volume plan and location: the plan's USD price per GB-month, per GiB, over
// collector.MonthHours; a region without a USD price is skipped. It fails with format_changed when the storage table no
// longer states the block storage price per GB per month, a volume plan's price differs from it or the plan has no name, a
// location slug is malformed or listed twice, or too few locations sell block storage.
func volumes(page []byte) ([]*model.CloudOffer, error) {
	stated, sErr := blockStoragePrice(page)

	if sErr != nil {
		return nil, sErr
	}

	var data storageData

	if err := decodeProp(page, &data); err != nil {
		return nil, err
	}

	var out []*model.CloudOffer
	seen := map[string]bool{}

	for _, p := range data.Storage {
		if p.Attributes.Type != volumeType {
			continue
		}

		for _, r := range p.Attributes.Regions {
			month := r.Pricing[currency].Month

			if month == nil {
				continue
			}

			if !sameDecimal(month.String(), stated) || p.Attributes.Name == "" {
				return nil, collector.Fail(collector.ClassFormat)
			}

			attrs := map[string]string{"storage_type": "block", "stated_price": month.String(), "stated_unit": "GB-month", "country": r.Name}
			amount := collector.MonthlyToHourly(new(big.Rat).Mul(stated, gibPerGB))

			for _, site := range r.Locations {
				o := component(strings.ToLower(site), p.Attributes.Name, "storage_gib", model.Component_COMPONENT_STORAGE_GIB, amount, attrs)

				if !sitePattern.MatchString(site) || seen[o.GetId()] {
					return nil, collector.Fail(collector.ClassFormat)
				}

				seen[o.GetId()] = true
				out = append(out, o)
			}
		}
	}

	if len(out) < minVolumeSites {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// blockStoragePrice returns the storage table's block storage price per GB-month.
func blockStoragePrice(page []byte) (*big.Rat, error) {
	ts, tErr := tables(page)

	if tErr != nil {
		return nil, tErr
	}

	for _, t := range ts {
		service, storage := t.column("service"), t.column("storage")

		if service < 0 || storage < 0 {
			continue
		}

		for _, row := range t.rows {
			if strings.ToLower(collector.Cell(row, service)) == blockService {
				return positive(collector.FirstSubmatch(blockPrice, collector.Cell(row, storage)))
			}
		}
	}

	return nil, collector.Fail(collector.ClassFormat)
}

// egressOffer returns the global internet egress record: the overage price per GB, per GiB, with the free allowance per
// server.
func egressOffer(page []byte) (*model.CloudOffer, error) {
	prose, tErr := pageText(page)

	if tErr != nil {
		return nil, tErr
	}

	stated := collector.FirstSubmatch(overage, prose)
	free := collector.FirstSubmatch(allowance, prose)
	rate, pErr := positive(stated)

	if pErr != nil || free == "" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	amount, fErr := decimal.Format(rate.Mul(rate, gibPerGB), stated)

	if fErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	attrs := map[string]string{"stated_price": stated, "stated_unit": "GB", "free_allowance": free + " per server per month"}
	o := component(collector.Global, egressSku, "egress_gib", model.Component_COMPONENT_EGRESS_GIB, amount, attrs)
	o.GetPrice().Unit = model.PriceUnit_PRICE_UNIT_GIB

	return o, nil
}

// ipOffers returns a global record per IP type the networking page prices per address per month, at that price over
// collector.MonthHours; a type that costs nothing a month is included, not sold, and left out. It fails with format_changed
// when the IP table is missing, a priced type is not sold per address or its cost does not read, or too few types are
// priced.
func ipOffers(page []byte) ([]*model.CloudOffer, error) {
	ts, tErr := tables(page)

	if tErr != nil {
		return nil, tErr
	}

	var out []*model.CloudOffer

	for _, t := range ts {
		kind, cost, minimum := t.column("ip type"), t.column("monthly ip cost"), t.column("minimum quantity")

		if kind < 0 || cost < 0 || minimum < 0 {
			continue
		}

		for _, row := range t.rows {
			monthly := collector.Cell(row, cost)

			if strings.EqualFold(monthly, freeIP) {
				continue
			}

			stated := collector.FirstSubmatch(ipCost, monthly)
			rate, pErr := positive(stated)
			sku := strings.Trim(nonWord.ReplaceAllString(strings.ToLower(collector.Cell(row, kind)), "-"), "-")

			if pErr != nil || !strings.EqualFold(collector.Cell(row, minimum), perAddress) || sku == "" || slices.ContainsFunc(out, func(o *model.CloudOffer) bool { return o.GetSku() == sku }) {
				return nil, collector.Fail(collector.ClassFormat)
			}

			out = append(out, component(collector.Global, sku, "ipv4", model.Component_COMPONENT_IPV4, collector.MonthlyToHourly(rate), map[string]string{"stated_price": stated, "stated_unit": "month"}))
		}
	}

	if len(out) < minIPTypes {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// elasticSites returns the locations, lowercased, that the Elastic IPs docs say have no Elastic IPs; none when the docs no
// longer say so.
func elasticSites(docs string) []string {
	var out []string

	for _, m := range siteCode.FindAllStringSubmatch(collector.FirstSubmatch(elasticExcluded, strings.Join(strings.Fields(docs), " ")), -1) {
		out = append(out, strings.ToLower(m[1]))
	}

	return out
}

// component builds a bare metal component record of an amount per hour (egressOffer makes its own per GiB).
func component(region string, sku string, qualifier string, part model.Component, amount string, attrs map[string]string) *model.CloudOffer {
	o := &model.CloudOffer{
		Id:        provider + ":" + region + ":" + sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_BAREMETAL,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: amount}},
		Attrs:     map[string]string{},
		Source:    ID,
	}

	for k, v := range attrs {
		o.Attrs[k] = v
	}

	return o
}

// positive parses a positive stated price, failing with format_changed when it is missing or not positive.
func positive(s string) (*big.Rat, error) {
	r, pErr := decimal.Parse(s)

	if pErr != nil || r.Sign() <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return r, nil
}

// sameDecimal reports whether the decimal s equals r.
func sameDecimal(s string, r *big.Rat) bool {
	v, pErr := decimal.Parse(s)

	return pErr == nil && v.Cmp(r) == 0
}

// tables returns the tables of an HTML page. Each cell's text has its white space collapsed and leaves out the label the
// page repeats inside it for narrow screens, its column's header ("Service Block Storage" is "Block Storage").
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
		var headers []string

		for tr := range n.Descendants() {
			if tr.Type != html.ElementNode || tr.DataAtom != atom.Tr {
				continue
			}

			var cells []string

			for c := range tr.ChildNodes() {
				if c.Type == html.ElementNode && (c.DataAtom == atom.Th || c.DataAtom == atom.Td) {
					cells = append(cells, nodeText(c))
				}
			}

			if headers == nil {
				headers = cells

				continue
			}

			for i, c := range cells {
				if i < len(headers) {
					cells[i] = strings.TrimSpace(strings.TrimPrefix(c, headers[i]))
				}
			}

			t.rows = append(t.rows, cells)
		}

		for _, h := range headers {
			t.header = append(t.header, strings.ToLower(h))
		}

		out = append(out, t)
	}

	return out, nil
}

// column returns the index of the header cell equal to name (lowercase), or -1.
func (t table) column(name string) int {
	return slices.Index(t.header, name)
}

// pageText returns the text of an HTML page outside scripts and styles, its white space collapsed.
func pageText(page []byte) (string, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return "", collector.Fail(collector.ClassDecode)
	}

	return nodeText(doc), nil
}

// nodeText is the text of n outside scripts and styles, with runs of white space collapsed.
func nodeText(n *html.Node) string {
	var b strings.Builder

	var walk func(*html.Node)

	walk = func(m *html.Node) {
		for c := range m.ChildNodes() {
			switch {
			case c.Type == html.TextNode:
				b.WriteString(c.Data + " ")
			case c.Type == html.ElementNode && c.DataAtom != atom.Script && c.DataAtom != atom.Style:
				walk(c)
			}
		}
	}

	walk(n)

	return strings.Join(strings.Fields(b.String()), " ")
}
