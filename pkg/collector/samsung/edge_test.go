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

package samsung

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func isFormat(err error) bool {
	return err != nil && err.Error() == collector.ClassFormat
}

func msrp(s string) *json.Number {
	n := json.Number(s)

	return &n
}

// ssd is SKU n of an interface's category ("nvme" or "sata"), as a page embeds it.
func ssd(category string, n int) *product {
	code := "MZ-V9P" + strconv.Itoa(n) + "T0B/AM"
	title := "990 PRO " + strconv.Itoa(n) + " TB SSD NVMe™ M.2"

	if category == "sata" {
		code, title = "MZ-77E"+strconv.Itoa(n)+"T0B/AM", "870 EVO "+strconv.Itoa(n)+" TB SSD SATA 2.5 inch"
	}

	return &product{ModelCode: code, ProductTitle: title, PagePath: "/us/memory-storage/" + category + "-ssd/ssd-sku-" + strings.ToLower(strings.ReplaceAll(code, "/", "-")), Attributes: map[string]string{"Color": "Black", storeAttr: strconv.Itoa(n) + " TB"}, MsrpPrice: msrp("319.99")}
}

// family is nvmeN NVMe and sataN SATA SKUs.
func family(nvmeN int, sataN int) []*product {
	var out []*product

	for i := range nvmeN {
		out = append(out, ssd("nvme", i+1))
	}

	for i := range sataN {
		out = append(out, ssd("sata", i+1))
	}

	return out
}

// pageOf is a product page as the store renders it, its own SKU own, embedding products, with the schema.org Product's sku
// and currency and the Comp. Value label given.
func pageOf(own string, products []*product, sku string, cur string, prefix string) []byte {
	pd := map[string]any{"props": map[string]any{"pageProps": map[string]any{"productData": map[string]any{"modelCode": own, "products": products, "relation": []any{}}, "staticData": map[string]any{"offer": map[string]any{"msrpPrefix": prefix}, "currency": "$"}}}}
	data, _ := json.Marshal(pd)
	ld, _ := json.Marshal(map[string]any{"@context": "https://schema.org/", "@type": "Product", "sku": sku, "offers": map[string]any{"@type": "Offer", "priceCurrency": cur, "price": "99.99"}})

	return []byte(`<html><head><script type="application/ld+json" data-next-head="">{"@type":"BreadcrumbList"}</script><script type="application/ld+json" data-next-head="">` + string(ld) + `</script><script type="application/ld+json" data-next-head="">{"offers":[]}</script></head><body><script id="__NEXT_DATA__" type="application/json">` + string(data) + `</script></body></html>`)
}

func goodPage(products []*product) []byte {
	return pageOf(products[0].ModelCode, products, products[0].ModelCode, currency, compValue)
}

// sitemapOf lists the pages of paths, with a portable SSD, a memory card and a category page that are not read.
func sitemapOf(paths []string) []byte {
	var b strings.Builder

	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">`)

	for _, p := range append(paths, "/us/memory-storage/portable-ssd/portable-ssd-t9-sku-mu-pg1t0b-am", "/us/memory-storage/memory-card/pro-plus-sku-mb-md128sa-am", "/us/memory-storage/ssd") {
		b.WriteString("<url>\n<loc>" + host + p + "/</loc>\n<xhtml:link rel=\"alternate\" hreflang=\"en-AU\" href=\"https://www.samsung.com/au" + p + "/\"/></url>")
	}

	return []byte(b.String() + "</urlset>")
}

func TestListedPages(t *testing.T) {
	paths := []string{"/us/memory-storage/sata-ssd/870-evo-sku-mz-77e1t0b-am", "/us/memory-storage/nvme-ssd/990-pro-sku-mz-v9p1t0b-am", "/us/memory-storage/nvme-ssd/9100-pro-sku-mz-vap1t0b-am"}

	for i := len(paths); i < minListed; i++ {
		paths = append(paths, "/us/memory-storage/nvme-ssd/990-evo-sku-mz-v9e"+strconv.Itoa(i)+"t0b-am")
	}

	got, lErr := listedPages(sitemapOf(append(paths, paths[0])))

	// In order of the last path segment, each once, the portable SSD, memory card and category page left out.
	if lErr != nil || len(got) != minListed || got[0] != paths[0] || got[1] != paths[2] || got[minListed-1] != paths[1] {
		t.Fatalf("got %v %v", got, lErr)
	}

	if _, err := listedPages(sitemapOf(paths[:minListed-1])); !isFormat(err) {
		t.Errorf("too few listed: %v", err)
	}

	if _, err := listedPages([]byte("<html><urlset")); err == nil || err.Error() != collector.ClassDecode {
		t.Errorf("not XML: %v", err)
	}
}

func TestPageProducts(t *testing.T) {
	products := family(2, 1)
	got, pErr := pageProducts(goodPage(products))

	if pErr != nil || len(got) != 3 || got[2].ModelCode != "MZ-77E1T0B/AM" || got[0].MsrpPrice.String() != "319.99" {
		t.Fatalf("got %v %v", got, pErr)
	}

	bad := map[string][]byte{
		"no page data":           []byte(`<html><script type="application/ld+json">{"@type":"Product"}</script></html>`),
		"page data not JSON":     []byte(`<script id="__NEXT_DATA__" type="application/json">{props</script>`),
		"no products":            pageOf("MZ-V9P1T0B/AM", nil, "MZ-V9P1T0B/AM", currency, compValue),
		"own SKU not embedded":   pageOf("MZ-V9P9T0B/AM", products, "MZ-V9P9T0B/AM", currency, compValue),
		"Product of another SKU": pageOf(products[0].ModelCode, products, products[1].ModelCode, currency, compValue),
		"currency not USD":       pageOf(products[0].ModelCode, products, products[0].ModelCode, "CAD", compValue),
		"msrpPrice relabelled":   pageOf(products[0].ModelCode, products, products[0].ModelCode, currency, "Was"),
		"no schema.org Product":  []byte(strings.Replace(string(goodPage(products)), `"@type":"Product"`, `"@type":"Thing"`, 1)),
	}

	for name, body := range bad {
		if _, err := pageProducts(body); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRecord(t *testing.T) {
	p := ssd("nvme", 1)
	p.Attributes[modelAttr] = "990 PRO w/ Heatsink"
	r, rErr := record(p)
	want := map[string]string{"capacity_tb": "1", "interface": "NVMe", "form_factor": "M.2"}

	if rErr != nil || r.GetId() != "samsung:ssd:mz-v9p1t0b-am" || r.GetModel() != "990 PRO w/ Heatsink 1 TB" || r.GetMpn() != "MZ-V9P1T0B/AM" || !maps.Equal(r.GetSpecs(), want) || r.GetPrice().GetAmount() != "319.99" || r.GetPrice().GetType() != model.ListPriceType_LIST_PRICE_TYPE_MSRP || r.GetPrice().GetQuantityBasis() != quantityBasis {
		t.Fatalf("got %v %v", r, rErr)
	}

	titles := map[string]string{
		"990  SSD NVMe™ M.2 1TB":                                   "990",
		"8TB SATA 2.5 inch SSD 870 EVO":                            "870 EVO",
		"990 EVO Plus 1 TB SSD Gen4 NVMe™ M.2":                     "990 EVO Plus",
		"990 PRO w/ Heatsink PCIe® 4.0 NVMe™ SSD 1TB PCIe 4.0 M.2": "990 PRO w/ Heatsink",
		"9100 PRO w/ Heatsink 1TB SSD NVMeTM M.2":                  "9100 PRO w/ Heatsink",
		"990 EVO 2 TB SSD NVMeᵀᴹ M.2":                              "990 EVO",
		"870 QVO 1 TB SSD SATA 2.5 inch":                           "870 QVO",
		"PCIe 4.0 NVMe™ M.2 SSD 990 EVO Plus":                      "990 EVO Plus",
		"250 GB SSD SATA 2.5 inch 870 EVO":                         "870 EVO",
		"1000 TB SSD":                                              "",
		"SSD NVMe™ M.2 1TB":                                        "",
	}

	for title, name := range titles {
		if got := titleName(title); got != name {
			t.Errorf("%q: got %q", title, got)
		}
	}

	// The 870 EVO's "500GB" capacity; a SATA SKU's title.
	p = ssd("sata", 1)
	p.Attributes[storeAttr] = "500GB"

	if r, rErr = record(p); rErr != nil || r.GetModel() != "870 EVO 500GB" || !maps.Equal(r.GetSpecs(), map[string]string{"capacity_gb": "500", "interface": "SATA", "form_factor": "2.5 inch"}) {
		t.Fatalf("got %v %v", r, rErr)
	}

	// A title stating no form factor leaves it out.
	p = ssd("nvme", 1)
	p.ProductTitle = "990 PRO 1 TB SSD NVMe"

	if r, rErr = record(p); rErr != nil || maps.Equal(r.GetSpecs(), want) || r.GetSpecs()["form_factor"] != "" {
		t.Fatalf("got %v %v", r, rErr)
	}

	// Left out: no msrpPrice (never the sale price), a zero one, a SKU whose page is not an internal SSD's.
	skipped := map[string]func(p *product){
		"no msrpPrice":  func(p *product) { p.MsrpPrice = nil },
		"zero":          func(p *product) { p.MsrpPrice = msrp("0") },
		"portable SSD":  func(p *product) { p.PagePath = "/us/memory-storage/portable-ssd/portable-ssd-t9-sku-mu-pg1t0b-am" },
		"business page": func(p *product) { p.PagePath = "/us/business/memory-storage/nvme-ssd/990-pro-sku-mz-v9p1t0b-am" },
	}

	for name, change := range skipped {
		p = ssd("nvme", 1)
		change(p)

		if r, rErr = record(p); r != nil || rErr != nil {
			t.Errorf("%s: got %v %v", name, r, rErr)
		}
	}

	bad := map[string]func(p *product){
		"price not a number":       func(p *product) { p.MsrpPrice = msrp("$319.99") },
		"model code of other form": func(p *product) { p.ModelCode = "mz v9p1t0b" },
		"no Storage":               func(p *product) { delete(p.Attributes, storeAttr) },
		"Storage in TiB":           func(p *product) { p.Attributes[storeAttr] = "1 TiB" },
		"no product name":          func(p *product) { p.ProductTitle = "SSD NVMe™ M.2 1TB" },
		"interface not stated":     func(p *product) { p.ProductTitle = "990 PRO 1 TB SSD M.2" },
		"interface of other path":  func(p *product) { p.PagePath = strings.Replace(p.PagePath, "nvme-ssd", "sata-ssd", 1) },
		"both interfaces":          func(p *product) { p.ProductTitle = "990 PRO 1 TB SSD NVMe SATA M.2" },
		"both form factors":        func(p *product) { p.ProductTitle = "990 PRO 1 TB SSD NVMe M.2 2.5 inch" },
	}

	for name, change := range bad {
		p = ssd("nvme", 1)
		change(p)

		if _, err := record(p); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, err := record(nil); !isFormat(err) {
		t.Errorf("null product: %v", err)
	}
}

// TestRecords keeps one record per model code and fails with format_changed when two pages price one SKU differently or
// implausibly few records or SKUs of an interface result.
func TestRecords(t *testing.T) {
	products := family(minNVMe+1, minSATA)
	dup := *products[0]
	res, rErr := records(append(products, &dup), false)

	if rErr != nil || len(res.Prices) != minNVMe+1+minSATA {
		t.Fatalf("got %v", rErr)
	}

	conflict := dup
	conflict.MsrpPrice = msrp("329.99")

	if _, err := records(append(products, &conflict), false); !isFormat(err) {
		t.Errorf("conflicting prices: %v", err)
	}

	floors := map[string][]*product{"too few NVMe": family(minNVMe-1, minPriced), "too few SATA": family(minPriced, minSATA-1), "too few priced": family(minNVMe, minSATA)}

	for name, ps := range floors {
		if _, err := records(ps, false); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}

		// A capped run is not held to the floors.
		if _, err := records(ps, true); err != nil {
			t.Errorf("%s capped: %v", name, err)
		}
	}
}

// counting counts the requests a ReplayTransport serves.
type counting struct {
	collector.ReplayTransport
	paths []string
}

func (c *counting) RoundTrip(req *http.Request) (*http.Response, error) {
	c.paths = append(c.paths, req.URL.Path)

	return c.ReplayTransport.RoundTrip(req)
}

// serve writes pages, by path, as fixtures in a new directory, and returns a client replaying them that counts requests.
func serve(t *testing.T, pages map[string][]byte) (*collector.HTTPClient, *counting) {
	dir := t.TempDir()

	for p, b := range pages {
		req, _ := http.NewRequest(http.MethodGet, host+p, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rt := &counting{ReplayTransport: collector.ReplayTransport{Dirs: []string{dir}}}

	return collector.NewHTTPClient(collector.WithTransport(rt), collector.WithBackoff(time.Millisecond), collector.WithRateLimit(1000)), rt
}

// TestCollectReadsUncoveredPages reads a listed page only when no page read so far embeds its SKU.
func TestCollectReadsUncoveredPages(t *testing.T) {
	nvmeFamily, sataFamily := family(minNVMe, 0), family(0, minSATA+1)
	var listed []string

	for _, p := range append(slices.Clone(nvmeFamily), sataFamily...) {
		listed = append(listed, p.PagePath)
	}

	pages := map[string][]byte{sitemapPath: sitemapOf(listed)}

	for _, f := range [][]*product{nvmeFamily, sataFamily} {
		for _, p := range f {
			pages[p.PagePath+"/"] = goodPage(f)
		}
	}

	client, rt := serve(t, pages)
	res, cErr := New(client).Collect(context.Background())

	if cErr != nil || len(res.Prices) != minNVMe+minSATA+1 || len(rt.paths) != 3 {
		t.Fatalf("got %v, %d requests: %v", cErr, len(rt.paths), rt.paths)
	}

	// The cap on pages read: more than maxPages pages, each embedding its own SKU only.
	listed, pages = nil, map[string][]byte{}

	for i := range maxPages + 1 {
		p := ssd("nvme", i+1)
		listed = append(listed, p.PagePath)
		pages[p.PagePath+"/"] = goodPage([]*product{p})
	}

	pages[sitemapPath] = sitemapOf(listed)
	client, rt = serve(t, pages)

	if _, err := New(client).Collect(context.Background()); !isFormat(err) || len(rt.paths) != maxPages+1 {
		t.Errorf("too many pages: %v, %d requests", err, len(rt.paths))
	}
}

// TestTrimFixture keeps the parts of a product page the collector reads, from which the same SKUs result, and keeps the
// sitemap as is.
func TestTrimFixture(t *testing.T) {
	body := goodPage(family(2, 1))
	c := New(nil).(*Collector)
	trimmed, tErr := c.TrimFixture(nil, body)

	if tErr != nil || strings.Contains(string(trimmed), "relation") || strings.Contains(string(trimmed), "BreadcrumbList") || len(trimmed) >= len(body) {
		t.Fatalf("trimmed %s: %v", trimmed, tErr)
	}

	want, _ := pageProducts(body)
	got, gErr := pageProducts(trimmed)

	if gErr != nil || len(got) != len(want) {
		t.Fatalf("got %v", gErr)
	}

	for i := range want {
		a, _ := json.Marshal(want[i])
		b, _ := json.Marshal(got[i])

		if string(a) != string(b) {
			t.Errorf("%s != %s", b, a)
		}
	}

	req, _ := http.NewRequest(http.MethodGet, host+sitemapPath, nil)
	sm := sitemapOf(nil)

	if kept, err := c.TrimFixture(req, sm); err != nil || string(kept) != string(sm) {
		t.Errorf("sitemap: %v", err)
	}

	for name, bad := range map[string][]byte{"no page data": []byte("<html></html>"), "no Product": []byte(strings.Replace(string(body), `"@type":"Product"`, `"@type":"Thing"`, 1))} {
		if _, err := c.TrimFixture(nil, bad); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
