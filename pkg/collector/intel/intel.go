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

// Package intel collects Intel's Recommended Customer Price (RCP) of every Xeon processor that Intel's product
// specification database, ARK (www.intel.com/content/www/us/en/ark.html), prices. The ARK home page links the Xeon
// family's series pages, which list its products (see page.go); the RCP of up to 100 products at a time comes from the
// JSON endpoint ARK's compare page loads (/libs/apps/intel/support/ark/recommendedCustomerPrice), which returns each
// product's price as the specifications page displays it, "$13955.00", or a range, "$2057.00-$2061.00" (the boxed and tray
// parts' prices differ). The specifications come from the compare page, 100 products at a time. A full collection is about
// 43 requests: the home page, 25 series pages, 10 price and 7 compare requests (measured 2026-12-20).
package intel

import (
	"context"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID           = "intel-ark"
	vendor       = "intel"
	host         = "https://www.intel.com"
	homePath     = "/content/www/us/en/ark.html"
	seriesPath   = "/content/www/us/en/ark/products/series/"
	comparePath  = "/content/www/us/en/products/compare.html"
	rcpPath      = "/libs/apps/intel/support/ark/recommendedCustomerPrice"
	currency     = "USD"
	maxPageBytes = 8 << 20
	// batch is the products per price or compare request; ARK's own compare page asks for the prices of all its products at
	// once, and both answer 100 (measured 2026-12-20).
	batch = 100
	// notFoundAttempts bounds the requests for one batch of prices: one of the servers behind www.intel.com answers the price
	// endpoint with 404 to about one request in four that the others answer (x-dispatcher dispatcher6uswest1-b86, measured
	// 2026-12-20), so a 404 is retried, through the client's rate limit, before it fails the source.
	notFoundAttempts = 6
)

// Sanity floors that catch a change of upstream format: today the ARK home page's Xeon panel links 25 series pages listing
// 950 products, 603 of them with an RCP, and the compare pages state the cores and threads of every one of those.
const (
	minSeries       = 20
	minProducts     = 700
	minPriced       = 450
	minSpecCoverage = 0.9
)

var (
	// header names the collector by collector.LinkedUserAgent: www.intel.com answers collector.UserAgent with 403.
	header = http.Header{"User-Agent": {collector.LinkedUserAgent}}
	// rcpPattern is an RCP as ARK displays it: a price, "$13955.00", or a range, "$2057.00-$2061.00".
	rcpPattern = regexp.MustCompile(`^\$([0-9]+(?:\.[0-9]+)?)(?:\s*-\s*\$([0-9]+(?:\.[0-9]+)?))?$`)
	// count is a count as the compare page states it: "128".
	count = regexp.MustCompile(`^[0-9]+$`)
	// measure is a figure and its unit as the compare page states them, possibly followed by a description: "2.00 GHz",
	// "504 MB", "35 MB Intel® Smart Cache", "500 W".
	measure = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) (GHz|MHz|MB|KB|W)(?:\s|$)`)
	// processorWord is the word ARK adds to a product's name: "Intel® Xeon® 6980P Processor", "Intel® Xeon® Processor E5-2690 v4".
	processorWord = regexp.MustCompile(`(?i)\bprocessor\b`)
	marks         = strings.NewReplacer("®", "", "™", "")
)

// specKeys maps the compare page's keys to the published spec names; a measure's spec name gets its unit ("tdp_w").
var specKeys = map[string]string{"CoreCount": "cores", "ThreadCount": "threads", "ClockSpeed": "base_frequency", "ClockSpeedMax": "max_turbo_frequency", "Cache": "cache", "MaxTDP": "tdp", "ProcessorBasePower": "processor_base_power"}

// countKeys are the compare page's keys whose values are counts.
var countKeys = []string{"CoreCount", "ThreadCount"}

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Intel ARK.
type Collector struct {
	client *collector.HTTPClient
}

// New returns an Intel ARK collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_HARDWARE }
func (c *Collector) Provider() string           { return vendor }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// rcpItem is one product's entry in the price endpoint's response, an array in the order of the requested ids with null
// for a product without an RCP. Its mmid and orderingCode are empty for every Xeon (2026-12-20), so they are not read.
type rcpItem struct {
	ID           string `json:"id"`
	DisplayPrice string `json:"displayPrice"`
}

// Collect emits one record per Xeon processor with an RCP.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	home, hErr := c.client.GetBytes(ctx, host+homePath, header, maxPageBytes)

	if hErr != nil {
		return nil, hErr
	}

	series, sErr := xeonSeries(home)

	if sErr != nil {
		return nil, sErr
	}

	products, capped, pErr := c.products(ctx, series)

	if pErr != nil {
		return nil, pErr
	}

	prices, rErr := c.prices(ctx, products)

	if rErr != nil {
		return nil, rErr
	}

	specs, cErr := c.specs(ctx, products, prices)

	if cErr != nil {
		return nil, cErr
	}

	return records(products, prices, specs, capped)
}

// products returns the products of the series pages, each once (a product listed in two series keeps its first listing),
// and whether the client's page cap stopped the walk early (fixture recording and replay).
func (c *Collector) products(ctx context.Context, series []string) ([]product, bool, error) {
	var out []product

	seen := map[string]bool{}

	for i, path := range series {
		page, gErr := c.client.GetBytes(ctx, host+path, header, maxPageBytes)

		if gErr != nil {
			return nil, false, gErr
		}

		rows, rErr := seriesProducts(page)

		if rErr != nil {
			return nil, false, rErr
		}

		for _, p := range rows {
			if !seen[p.id] {
				seen[p.id] = true
				out = append(out, p)
			}
		}

		if c.client.PageCapReached(i + 1) {
			return out, i+1 < len(series), nil
		}
	}

	return out, false, nil
}

// prices returns the RCP of each product that has one, by product id.
func (c *Collector) prices(ctx context.Context, products []product) (map[string]*model.ListPrice, error) {
	out := map[string]*model.ListPrice{}

	for ids := range slices.Chunk(productIDs(products), batch) {
		items, gErr := c.rcp(ctx, ids)

		if gErr != nil {
			return nil, gErr
		}

		priced, pErr := batchPrices(ids, items)

		if pErr != nil {
			return nil, pErr
		}

		maps.Copy(out, priced)
	}

	return out, nil
}

// rcp requests the prices of ids, retrying a 404 (see notFoundAttempts).
func (c *Collector) rcp(ctx context.Context, ids []string) ([]*rcpItem, error) {
	var lastErr error

	for range notFoundAttempts {
		var items []*rcpItem

		lastErr = c.client.GetJSON(ctx, host+rcpPath+"?ids="+strings.Join(ids, ",")+"&siteName=ark", header, &items)

		if e, ok := lastErr.(*collector.Error); !ok || e.Class != collector.ClassHTTP || e.Status != http.StatusNotFound {
			return items, lastErr
		}
	}

	return nil, lastErr
}

// batchPrices returns the prices of one response by product id, failing with format_changed when the response does not
// hold one entry per requested id, names a product it was not asked for or twice, or displays a price that does not parse.
func batchPrices(ids []string, items []*rcpItem) (map[string]*model.ListPrice, error) {
	if len(items) != len(ids) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	out := map[string]*model.ListPrice{}
	seen := map[string]bool{}

	for _, it := range items {
		if it == nil {
			continue
		}

		if !slices.Contains(ids, it.ID) || seen[it.ID] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[it.ID] = true
		p, pErr := listPrice(it.DisplayPrice)

		if pErr != nil {
			return nil, pErr
		}

		if p != nil {
			out[it.ID] = p
		}
	}

	return out, nil
}

// listPrice returns the RCP that ARK displays, nil when it displays none (or zero), failing with format_changed on a price
// that does not parse or a range whose upper bound is below its lower. A range sets amount_max. ARK's footnote states no
// quantity the price applies to ("Recommended Customer Price (RCP) is pricing guidance only for Intel products, and is
// subject to change without notice. Listing of RCP does not constitute a formal pricing offer from Intel.", 2026-12-20), so
// quantity_basis is left unset.
func listPrice(display string) (*model.ListPrice, error) {
	if display == "" {
		return nil, nil
	}

	m := rcpPattern.FindStringSubmatch(display)

	if m == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	low, lErr := decimal.Normalize(m[1])

	if lErr != nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	if !decimal.Positive(low) {
		return nil, nil
	}

	p := &model.ListPrice{Type: model.ListPriceType_LIST_PRICE_TYPE_RCP, Currency: currency, Amount: low}

	if m[2] == "" {
		return p, nil
	}

	high, hErr := decimal.Normalize(m[2])
	lo, loErr := decimal.Parse(low)
	hi, hiErr := decimal.Parse(high)

	if hErr != nil || loErr != nil || hiErr != nil || hi.Cmp(lo) < 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	if hi.Cmp(lo) > 0 {
		p.AmountMax = high
	}

	return p, nil
}

// specs returns the published specs of each priced product, by product id, from the compare pages. It fails with
// format_changed when fewer than minSpecCoverage of the priced products have their cores and threads stated.
func (c *Collector) specs(ctx context.Context, products []product, prices map[string]*model.ListPrice) (map[string]map[string]string, error) {
	var priced []string

	for _, id := range productIDs(products) {
		if prices[id] != nil {
			priced = append(priced, id)
		}
	}

	out := map[string]map[string]string{}

	for ids := range slices.Chunk(priced, batch) {
		stated, sErr := c.compare(ctx, ids)

		if sErr != nil {
			return nil, sErr
		}

		for _, id := range ids {
			if s := publishedSpecs(stated[id]); len(s) > 0 {
				out[id] = s
			}
		}
	}

	if !covered(priced, out) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// covered reports whether specs states the cores and threads of at least minSpecCoverage of the products ids.
func covered(ids []string, specs map[string]map[string]string) bool {
	n := 0

	for _, id := range ids {
		if specs[id]["cores"] != "" && specs[id]["threads"] != "" {
			n++
		}
	}

	return float64(n) >= minSpecCoverage*float64(len(ids))
}

// compare returns the stated specs of ids from their compare page.
func (c *Collector) compare(ctx context.Context, ids []string) (map[string]map[string]string, error) {
	resp, gErr := c.client.Get(ctx, host+comparePath+"?productIds="+strings.Join(ids, ","), header)

	if gErr != nil {
		return nil, gErr
	}

	defer resp.Body.Close()

	return compareSpecs(resp.Body, specKeys)
}

// publishedSpecs maps a product's stated specs to published ones, each as ARK states it: a count as is ("cores": "128"), a
// measure's figure under a name carrying its unit ("tdp_w": "500", "base_frequency_ghz": "2.00", "cache_mb": "504" from
// "504 MB" or "35 MB Intel® Smart Cache"). A value in another form, such as a cache stated without a unit ("10240"), is left
// out.
func publishedSpecs(stated map[string]string) map[string]string {
	out := map[string]string{}

	for key, v := range stated {
		name := specKeys[key]

		if slices.Contains(countKeys, key) {
			if count.MatchString(v) {
				out[name] = v
			}

			continue
		}

		if m := measure.FindStringSubmatch(v); m != nil {
			out[name+"_"+strings.ToLower(m[2])] = m[1]
		}
	}

	return out
}

// records builds the record of each priced product, failing with format_changed when a name yields no model, two products
// share an id or, unless capped, implausibly few products or prices were read.
func records(products []product, prices map[string]*model.ListPrice, specs map[string]map[string]string, capped bool) (*collector.Result, error) {
	var out []*model.HardwarePrice

	seen := map[string]bool{}

	for _, p := range products {
		price := prices[p.id]

		if price == nil {
			continue
		}

		name := modelName(p.name)
		id := vendor + ":cpu:" + strings.ToLower(strings.ReplaceAll(name, " ", "-"))

		if name == "" || seen[id] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[id] = true
		out = append(out, &model.HardwarePrice{Id: id, Vendor: vendor, Category: model.HardwareCategory_HARDWARE_CATEGORY_CPU, Model: name, Specs: specs[p.id], Price: price, Source: ID})
	}

	if !capped && (len(products) < minProducts || len(out) < minPriced) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Prices: out}, nil
}

// modelName is a product's name as ARK writes it without the trademark signs, the company name and the word "Processor":
// "Intel® Xeon® 6980P Processor" is "Xeon 6980P", "Intel® Xeon® Processor E5-2690 v4" is "Xeon E5-2690 v4".
func modelName(name string) string {
	words := strings.Fields(processorWord.ReplaceAllString(marks.Replace(name), ""))

	if len(words) > 0 && words[0] == "Intel" {
		words = words[1:]
	}

	return strings.Join(words, " ")
}

func productIDs(products []product) []string {
	out := make([]string, len(products))

	for i, p := range products {
		out[i] = p.id
	}

	return out
}

// TrimFixture keeps only what the collector reads of the pages: the Xeon panel of the home page, the product rows of a
// series page and the read cells of a compare page (some 14 MB for 100 products). Price responses are kept whole.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	switch path := req.URL.Path; {
	case path == homePath:
		return trimHome(body)
	case strings.HasPrefix(path, seriesPath):
		return trimSeries(body)
	case path == comparePath:
		return trimCompare(body)
	}

	return body, nil
}
