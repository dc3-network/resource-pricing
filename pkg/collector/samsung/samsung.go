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

// Package samsung collects the Comp. Value (msrpPrice) of every internal SSD, SATA and NVMe, that Samsung's US store sells.
// The store's memory sitemap (www.samsung.com/us/memory-sitemap.xml, listed by /us/sitemap.xml through b2c-sitemap.xml) lists
// one product page per SKU; the internal SSDs are those under /us/memory-storage/nvme-ssd/ and /us/memory-storage/sata-ssd/
// (portable SSDs, memory cards and USB drives are under other paths). Each product page embeds, in its Next.js page data
// (__NEXT_DATA__), every SKU of its product family with its modelCode, attributes, msrpPrice and currentPrice, so a page is
// fetched only for a listed SKU no page read yet embeds: about 9 requests, the sitemap and 8 product pages (measured
// 2026-12-20).
package samsung

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID           = "samsung"
	vendor       = "samsung"
	host         = "https://www.samsung.com"
	sitemapPath  = "/us/memory-sitemap.xml"
	currency     = "USD"
	maxPageBytes = 8 << 20
	// quantityBasis is the units a store price applies to.
	quantityBasis = 1
	// compValue is the label the page gives msrpPrice ("msrpPrefix"): its price overlay defines the Comparable Value ("Comp.
	// Value") as "also referred to as the Manufacturer's Suggested Retail Price, or MSRP".
	compValue = "Comp. Value"
	// maxPages bounds the product pages read: today 8 pages embed all 31 listed SKUs, as each embeds its whole family.
	maxPages = 40
)

// Sanity floors that catch a change of upstream format: today the sitemap lists 31 internal SSD product pages (25 NVMe, 6
// SATA), whose pages embed 31 SKUs, every one with a msrpPrice and its interface stated in its title.
const (
	minListed = 25
	minPriced = 25
	minNVMe   = 20
	minSATA   = 4
)

// The interfaces and form factors a product title states ("990 PRO 1 TB SSD NVMe™ M.2", "870 EVO 1 TB SSD SATA 2.5 inch").
const (
	nvme      = "NVMe"
	sata      = "SATA"
	m2        = "M.2"
	twoFive   = "2.5 inch"
	modelAttr = "Model"
	storeAttr = "Storage"
)

var (
	// productURL is a sitemap entry of an internal SSD's product page; its groups are the page's path and category.
	productURL = regexp.MustCompile(`^https://www\.samsung\.com(/us/memory-storage/(nvme|sata)-ssd/[a-z0-9-]+-sku-[a-z0-9-]+)/$`)
	// productPath is the path of an internal SSD's product page, as a SKU's pagePath states it; its group is the category.
	productPath = regexp.MustCompile(`^/us/memory-storage/(nvme|sata)-ssd/[a-z0-9-]+$`)
	nextData    = regexp.MustCompile(`(?s)<script id="__NEXT_DATA__" type="application/json"[^>]*>(.*?)</script>`)
	ldJSON      = regexp.MustCompile(`(?s)<script type="application/ld\+json"[^>]*>(.*?)</script>`)
	// modelCode is a SKU's model code: "MZ-V9P2T0B/AM", "MZ-V9P1T0CW".
	modelCode = regexp.MustCompile(`^[A-Z0-9]+-[A-Z0-9]+(?:/[A-Z0-9]+)?$`)
	// storage is a capacity as the Storage attribute states it: "1 TB", "500GB".
	storage = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) ?(GB|TB)$`)
	// productName is Samsung's product name in a title, a number and its line: "990 PRO w/ Heatsink", "990 EVO Plus", "990".
	productName = regexp.MustCompile(`(?:^|\s)([0-9]{3,4}(?: (?:PRO|EVO|QVO)(?: Plus)?)?(?: w/ Heatsink)?)(?:\s|$)`)
	// capacityUnit starts the rest of a title after a capacity rather than a product name ("250 GB SSD").
	capacityUnit = regexp.MustCompile(`^\s*[GT]B\b`)
	// categoryInterface is the interface the sitemap's category of a product page names.
	categoryInterface = map[string]string{"nvme": nvme, "sata": sata}
	slug              = regexp.MustCompile(`[^a-z0-9]+`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Samsung's internal SSDs.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Samsung collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_HARDWARE }
func (c *Collector) Provider() string           { return vendor }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// sitemap is the memory sitemap: one url per page.
type sitemap struct {
	URLs []struct {
		Loc string `xml:"loc"`
	} `xml:"url"`
}

// page is the part of a product page's __NEXT_DATA__ the collector reads.
type page struct {
	Props struct {
		PageProps struct {
			ProductData productData `json:"productData"`
			StaticData  struct {
				Offer struct {
					MsrpPrefix string `json:"msrpPrefix"`
				} `json:"offer"`
			} `json:"staticData"`
		} `json:"pageProps"`
	} `json:"props"`
}

// productData is the page's product family: the page's own SKU and every SKU of the family.
type productData struct {
	ModelCode string     `json:"modelCode"`
	Products  []*product `json:"products"`
}

// product is one SKU as the page states it. msrpPrice is a JSON number (319.99), absent or null for a SKU without one.
type product struct {
	ModelCode    string            `json:"modelCode"`
	ProductTitle string            `json:"productTitle"`
	PagePath     string            `json:"pagePath"`
	Attributes   map[string]string `json:"attributes,omitempty"`
	MsrpPrice    *json.Number      `json:"msrpPrice,omitempty"`
}

// offer is the page's schema.org Product, which states the currency of the page's own SKU.
type offer struct {
	Type   string `json:"@type"`
	SKU    string `json:"sku"`
	Offers struct {
		PriceCurrency string `json:"priceCurrency"`
	} `json:"offers"`
}

// Collect emits one record per internal SSD SKU with a msrpPrice.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	b, gErr := c.client.GetBytes(ctx, host+sitemapPath, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	listed, lErr := listedPages(b)

	if lErr != nil {
		return nil, lErr
	}

	products, capped, pErr := c.products(ctx, listed)

	if pErr != nil {
		return nil, pErr
	}

	return records(products, capped)
}

// products returns the SKUs the listed pages embed, reading a page only when no page read so far embeds its SKU, and whether
// the client's page cap stopped the walk early (fixture recording and replay). It fails with format_changed when more than
// maxPages pages would be read.
func (c *Collector) products(ctx context.Context, listed []string) ([]*product, bool, error) {
	var out []*product

	covered := map[string]bool{}
	read := 0

	for _, p := range listed {
		if covered[p] {
			continue
		}

		if c.client.PageCapReached(read) {
			return out, true, nil
		}

		if read == maxPages {
			return nil, false, collector.Fail(collector.ClassFormat)
		}

		b, gErr := c.client.GetBytes(ctx, host+p+"/", nil, maxPageBytes)

		if gErr != nil {
			return nil, false, gErr
		}

		embedded, eErr := pageProducts(b)

		if eErr != nil {
			return nil, false, eErr
		}

		read++
		covered[p] = true

		for _, e := range embedded {
			covered[e.PagePath] = true
		}

		out = append(out, embedded...)
	}

	return out, false, nil
}

// TrimFixture keeps a product page's read parts only (a page is about 0.6 MB): the schema.org Product and the page data's
// product family and Comp. Value label. The sitemap is kept as is.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req != nil && req.URL.Path == sitemapPath {
		return body, nil
	}

	pg, pErr := parsePage(body)

	if pErr != nil {
		return nil, pErr
	}

	o, oErr := pageOffer(body)

	if oErr != nil {
		return nil, oErr
	}

	data, dErr := json.Marshal(pg)

	if dErr != nil {
		return nil, dErr
	}

	ld, mErr := json.Marshal(o)

	if mErr != nil {
		return nil, mErr
	}

	return []byte(`<!doctype html><html><head><script type="application/ld+json">` + string(ld) + `</script></head><body><script id="__NEXT_DATA__" type="application/json">` + string(data) + `</script></body></html>` + "\n"), nil
}

// listedPages returns the paths of the internal SSD product pages the sitemap lists, each once, in order of their last path
// segment (so a run capped to a few pages reads both SATA and NVMe pages), failing with decode_error when the sitemap is not
// XML and format_changed when it lists implausibly few.
func listedPages(b []byte) ([]string, error) {
	var sm sitemap

	if xml.Unmarshal(b, &sm) != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	var out []string

	for _, u := range sm.URLs {
		if m := productURL.FindStringSubmatch(strings.TrimSpace(u.Loc)); m != nil && !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}

	if len(out) < minListed {
		return nil, collector.Fail(collector.ClassFormat)
	}

	slices.SortFunc(out, func(x, y string) int {
		return cmp.Or(cmp.Compare(path.Base(x), path.Base(y)), cmp.Compare(x, y))
	})

	return out, nil
}

// pageProducts returns the SKUs a product page embeds, failing with format_changed when the page has no page data or
// schema.org Product, the page's own SKU is not among the embedded ones, the Product states another currency than USD, or
// the page labels msrpPrice other than "Comp. Value".
func pageProducts(b []byte) ([]*product, error) {
	pg, pErr := parsePage(b)

	if pErr != nil {
		return nil, pErr
	}

	o, oErr := pageOffer(b)

	if oErr != nil {
		return nil, oErr
	}

	pd := pg.Props.PageProps.ProductData
	own := slices.ContainsFunc(pd.Products, func(p *product) bool { return p != nil && p.ModelCode == pd.ModelCode })

	if !own || o.SKU != pd.ModelCode || o.Offers.PriceCurrency != currency || pg.Props.PageProps.StaticData.Offer.MsrpPrefix != compValue {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return pd.Products, nil
}

// parsePage returns a product page's page data, failing with format_changed when it has none or it does not decode.
func parsePage(b []byte) (*page, error) {
	m := nextData.FindSubmatch(b)

	if m == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var pg page

	if json.Unmarshal(m[1], &pg) != nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &pg, nil
}

// pageOffer returns a product page's schema.org Product, failing with format_changed when it has none. Its other
// structured data (breadcrumbs, offers catalog, reviews) is skipped.
func pageOffer(b []byte) (*offer, error) {
	for _, m := range ldJSON.FindAllSubmatch(b, -1) {
		var o offer

		if json.Unmarshal(m[1], &o) == nil && o.Type == "Product" {
			return &o, nil
		}
	}

	return nil, collector.Fail(collector.ClassFormat)
}

// records builds the record of each internal SSD SKU with a msrpPrice, once per model code, failing with format_changed
// when two pages state different prices for one SKU, a SKU does not parse, or implausibly few records or SKUs of each
// interface result. A capped run (fixture recording and replay) reads a few pages only, so it is not held to the floors.
func records(products []*product, capped bool) (*collector.Result, error) {
	var out []*model.HardwarePrice

	byCode := map[string]*model.HardwarePrice{}
	interfaces := map[string]int{}

	for _, p := range products {
		r, rErr := record(p)

		if rErr != nil {
			return nil, rErr
		}

		if r == nil {
			continue
		}

		if prev := byCode[r.GetMpn()]; prev != nil {
			if prev.GetPrice().GetAmount() != r.GetPrice().GetAmount() {
				return nil, collector.Fail(collector.ClassFormat)
			}

			continue
		}

		byCode[r.GetMpn()] = r
		interfaces[r.GetSpecs()["interface"]]++
		out = append(out, r)
	}

	if !capped && (len(out) < minPriced || interfaces[nvme] < minNVMe || interfaces[sata] < minSATA) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Prices: out}, nil
}

// record returns the record of one SKU, nil for one that is not an internal SSD (its page is not under nvme-ssd or
// sata-ssd) or has no msrpPrice. Its mpn is the model code, its model Samsung's product name and the capacity as stated
// ("990 PRO w/ Heatsink 1 TB", "870 EVO 500GB"): the name is the Model attribute where the page states one, else the
// product name in the title. It fails with format_changed when the model code, capacity, title or price does not parse,
// or the interface the title states is not the one of the SKU's category.
func record(p *product) (*model.HardwarePrice, error) {
	if p == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	category := productPath.FindStringSubmatch(p.PagePath)

	if category == nil || p.MsrpPrice == nil {
		return nil, nil
	}

	price, pErr := decimal.Normalize(p.MsrpPrice.String())

	if pErr != nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	if !decimal.Positive(price) {
		return nil, nil
	}

	capacity := storage.FindStringSubmatch(p.Attributes[storeAttr])
	name := p.Attributes[modelAttr]

	if name == "" {
		name = titleName(p.ProductTitle)
	}

	specs, sErr := titleSpecs(p.ProductTitle)

	if sErr != nil {
		return nil, sErr
	}

	if !modelCode.MatchString(p.ModelCode) || capacity == nil || name == "" || specs["interface"] != categoryInterface[category[1]] {
		return nil, collector.Fail(collector.ClassFormat)
	}

	specs["capacity_"+strings.ToLower(capacity[2])] = capacity[1]

	return &model.HardwarePrice{
		Id:       vendor + ":ssd:" + strings.Trim(slug.ReplaceAllString(strings.ToLower(p.ModelCode), "-"), "-"),
		Vendor:   vendor,
		Category: model.HardwareCategory_HARDWARE_CATEGORY_SSD,
		Model:    name + " " + p.Attributes[storeAttr],
		Mpn:      p.ModelCode,
		Specs:    specs,
		Price:    &model.ListPrice{Type: model.ListPriceType_LIST_PRICE_TYPE_MSRP, QuantityBasis: quantityBasis, Currency: currency, Amount: price},
		Source:   ID,
	}, nil
}

// titleName returns the product name a title states, the first number of three or four digits with its line that is not
// a capacity ("870 EVO" in "250 GB 870 EVO SSD"), or "".
func titleName(title string) string {
	for _, m := range productName.FindAllStringSubmatchIndex(title, -1) {
		if !capacityUnit.MatchString(title[m[3]:]) {
			return title[m[2]:m[3]]
		}
	}

	return ""
}

// titleSpecs returns the interface (NVMe or SATA) and form factor (M.2 or 2.5 inch) a product title states, as it states
// them ("990 PRO 1 TB SSD NVMe™ M.2", "870 EVO 1 TB SSD SATA 2.5 inch"). One the title does not state is left out; a title
// stating both of a pair fails with format_changed.
func titleSpecs(title string) (map[string]string, error) {
	out := map[string]string{}

	for key, pair := range map[string][2]string{"interface": {nvme, sata}, "form_factor": {m2, twoFive}} {
		a, b := strings.Contains(title, pair[0]), strings.Contains(title, pair[1])

		switch {
		case a && b:
			return nil, collector.Fail(collector.ClassFormat)
		case a:
			out[key] = pair[0]
		case b:
			out[key] = pair[1]
		}
	}

	return out, nil
}
