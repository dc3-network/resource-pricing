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

// Package azure collects Linux on-demand virtual machine prices from the unauthenticated Azure Retail Prices API, with the
// vCPUs, memory and GPUs of each size from Microsoft's public documentation (see docs.go). Sizes without specs are left out.
// Block storage, internet egress and public IPv4 component prices come from the same API (see components.go).
package azure

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID       = "azure"
	provider = "azure"
	host     = "prices.azure.com"
	endpoint = "https://" + host + "/api/retail/prices"
	hourly   = "1 Hour"
	// maxPages bounds pagination; the filtered listing is about 90 pages of 1,000 rows.
	maxPages = 500
	// fetchWidth is how many price pages, or documentation pages, are requested at once; the client's per-host rate limit
	// still paces them. Each request takes about 0.5 s (prices) or 0.15 s (docs), so one at a time leaves the rate limit idle.
	fetchWidth = 4
)

// skipParam is the offset parameter of a next-page link.
var skipParam = regexp.MustCompile(`([?&]\$skip=)([0-9]+)`)

// excluded rows: Windows, classic Cloud Services roles, dedicated hosts, spot and low-priority meters. The same list builds the
// upstream $filter and is applied again to every row, so a filter the API stops honouring cannot leak rows into the file.
var excluded = []struct{ field, text string }{
	{"productName", " Win"},
	{"productName", "Cloud Services"},
	{"productName", "CloudServices"},
	{"productName", "Dedicated Host"},
	{"productName", "DedicatedHost"},
	{"meterName", "Spot"},
	{"meterName", "Low Priority"},
}

// gpuSku matches the GPU families: NC, ND, NG and NV. NP (FPGA) and NM (media accelerator) are not GPUs.
var gpuSku = regexp.MustCompile(`^Standard_N[CDGV]`)

func init() {
	collector.Register(ID, New)
}

type Collector struct {
	client *collector.HTTPClient
}

func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

type page struct {
	Items        []item `json:"Items"`
	NextPageLink string `json:"NextPageLink"`
}

type item struct {
	CurrencyCode         string      `json:"currencyCode"`
	RetailPrice          json.Number `json:"retailPrice"`
	TierMinimumUnits     json.Number `json:"tierMinimumUnits"`
	ArmRegionName        string      `json:"armRegionName"`
	ArmSkuName           string      `json:"armSkuName"`
	ProductName          string      `json:"productName"`
	MeterName            string      `json:"meterName"`
	UnitOfMeasure        string      `json:"unitOfMeasure"`
	Type                 string      `json:"type"`
	IsPrimaryMeterRegion bool        `json:"isPrimaryMeterRegion"`
	EffectiveStartDate   string      `json:"effectiveStartDate"`
}

func (it item) field(name string) string {
	if name == "meterName" {
		return it.MeterName
	}

	return it.ProductName
}

// candidate is a kept row and the offer it becomes.
type candidate struct {
	it    item
	offer *model.CloudOffer
}

// Collect pages through the VM price list while it reads the specs, since they come from other hosts, and the components'
// price list (see components.go). The first failure cancels the other request chains and is the one returned.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var offers []*model.CloudOffer
	var rows []item
	var sizes *specs
	var first error
	var once sync.Once
	var wg sync.WaitGroup

	fail := func(e error) {
		once.Do(func() {
			first = e
			cancel()
		})
	}

	wg.Go(func() {
		o, pErr := c.prices(runCtx)

		if pErr != nil {
			fail(pErr)

			return
		}

		offers = o
	})

	wg.Go(func() {
		s, sErr := c.fetchSpecs(runCtx)

		if sErr != nil {
			fail(sErr)

			return
		}

		sizes = s
	})

	wg.Go(func() {
		r, cErr := c.componentRows(runCtx)

		if cErr != nil {
			fail(cErr)

			return
		}

		rows = r
	})

	wg.Wait()

	if first != nil {
		return nil, first
	}

	withSpecs, rErr := withResources(offers, sizes)

	if rErr != nil {
		return nil, rErr
	}

	parts, pErr := components(rows, regionsOf(offers), time.Now().UTC().Format(time.RFC3339))

	if pErr != nil {
		return nil, pErr
	}

	return &collector.Result{Offers: append(withSpecs, parts...)}, nil
}

// prices pages through the VM price list and returns one offer per id, with global rows resolved by collector.ExpandGlobal.
func (c *Collector) prices(ctx context.Context) ([]*model.CloudOffer, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	byID := map[string]candidate{}

	if err := c.walk(ctx, firstPage(), func(p page) error { return addRows(p, byID, now) }); err != nil {
		return nil, err
	}

	offers := make([]*model.CloudOffer, 0, len(byID))

	for _, cand := range byID {
		offers = append(offers, cand.offer)
	}

	// The VM price list itself is Azure's region list: every region that sells a virtual machine appears in it.
	return collector.ExpandGlobal(offers, regionsOf(offers)), nil
}

// regionsOf returns the sorted regions of offers, without Global.
func regionsOf(offers []*model.CloudOffer) []string {
	regions := map[string]bool{}

	for _, o := range offers {
		if r := o.GetRegion(); r != collector.Global {
			regions[r] = true
		}
	}

	return slices.Sorted(maps.Keys(regions))
}

// walk pages through a listing from its first page's URL and hands each page to add, in order. Pages are read in order, as a
// sequential walk of the next-page links would, but fetched fetchWidth at a time: page n's link is page 1's with its $skip
// offset scaled by n, and each page's own next link must be the one predicted. Up to fetchWidth-1 requests past the last page
// are made and dropped.
func (c *Collector) walk(ctx context.Context, firstURL string, add func(p page) error) error {
	var first page

	if err := c.client.GetJSON(ctx, firstURL, nil, &first); err != nil {
		return err
	}

	if err := add(first); err != nil {
		return err
	}

	next, lErr := nextPage(first.NextPageLink)

	if lErr != nil {
		return lErr
	}

	if next == "" || c.client.PageCapReached(1) {
		return nil
	}

	pageURL, pErr := pager(next)

	if pErr != nil {
		return pErr
	}

	ended := false

	// Index i is page i+2 (1-based).
	oErr := collector.Ordered(ctx, c.client.PageLimit(maxPages)-1, fetchWidth, func(pageCtx context.Context, i int) (page, error) {
		var p page
		gErr := c.client.GetJSON(pageCtx, pageURL(i+1), nil, &p)

		return p, gErr
	}, func(i int, p page) (bool, error) {
		if err := add(p); err != nil {
			return false, err
		}

		if p.NextPageLink != "" && p.NextPageLink != pageURL(i+2) {
			return false, collector.Fail(collector.ClassFormat)
		}

		ended = p.NextPageLink == "" || c.client.PageCapReached(i+2)

		return ended, nil
	})

	if oErr != nil {
		return oErr
	}

	if !ended {
		return collector.Fail(collector.ClassParse)
	}

	return nil
}

// addRows keeps the preferred row of each offer id in byID.
func addRows(p page, byID map[string]candidate, now string) error {
	for _, it := range p.Items {
		o, oErr := offer(it)

		if oErr != nil {
			return oErr
		}

		if o == nil {
			continue
		}

		cand := candidate{it: it, offer: o}

		if prev, seen := byID[o.GetId()]; seen && !preferred(cand.it, prev.it, now) {
			continue
		}

		byID[o.GetId()] = cand
	}

	return nil
}

// pager returns the URL of the page at a 0-based index from the first next-page link, which must carry one positive $skip
// offset: the page size. It fails with format_changed otherwise.
func pager(next string) (func(i int) string, error) {
	m := skipParam.FindAllStringSubmatchIndex(next, -1)

	if len(m) != 1 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	size, aErr := strconv.Atoi(next[m[0][4]:m[0][5]])

	if aErr != nil || size <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return func(i int) string {
		return next[:m[0][4]] + strconv.Itoa(i*size) + next[m[0][5]:]
	}, nil
}

// firstPage is the URL of the first page of the filtered price list.
func firstPage() string {
	return endpoint + "?" + url.Values{"$filter": {filter()}}.Encode()
}

// filter is the OData filter for Linux on-demand virtual machine meters. Values are case sensitive.
func filter() string {
	clauses := []string{"serviceName eq 'Virtual Machines'", "priceType eq 'Consumption'"}

	for _, x := range excluded {
		clauses = append(clauses, "contains("+x.field+", '"+x.text+"') eq false")
	}

	return strings.Join(clauses, " and ")
}

// nextPage accepts only a next link that stays on the API host, since it is followed as given.
func nextPage(next string) (string, error) {
	if next == "" {
		return "", nil
	}

	u, pErr := url.Parse(next)

	if pErr != nil || u.Scheme != "https" || u.Hostname() != host {
		return "", collector.Fail(collector.ClassParse)
	}

	return next, nil
}

// offer converts a row, or returns nil for a row outside the dataset: excluded, not hourly, unpriced or without a sku or region.
func offer(it item) (*model.CloudOffer, error) {
	for _, x := range excluded {
		if strings.Contains(it.field(x.field), x.text) {
			return nil, nil
		}
	}

	sku := strings.TrimSpace(it.ArmSkuName)
	// The API spells its few global rows "Global"; region codes are otherwise lowercase. ExpandGlobal resolves them.
	region := strings.ToLower(strings.TrimSpace(it.ArmRegionName))

	if it.Type != "Consumption" || it.UnitOfMeasure != hourly || sku == "" || region == "" {
		return nil, nil
	}

	amount, aErr := decimal.Normalize(it.RetailPrice.String())

	if aErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	if !decimal.Positive(amount) {
		return nil, nil
	}

	o := &model.CloudOffer{
		Id:       provider + ":" + region + ":" + sku + ":on_demand",
		Provider: provider,
		Region:   region,
		Sku:      sku,
		Kind:     model.OfferKind_OFFER_KIND_INSTANCE,
		Class:    model.ResourceClass_RESOURCE_CLASS_VM,
		Pricing:  &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: it.CurrencyCode, Amount: amount}},
		Attrs:    map[string]string{"product": it.ProductName},
		Source:   ID,
	}

	if gpuSku.MatchString(sku) {
		o.Class = model.ResourceClass_RESOURCE_CLASS_GPU
	}

	return o, nil
}

// preferred reports whether row a should replace row b, a row for the same record. The order is total, so the kept row never
// depends on row order: a primary meter region first, then the latest price in effect at now (RFC 3339, as the API spells dates)
// or else the earliest future one, then the lower amount, then the product name. Both amounts parse: rows are compared only
// after their conversion read them.
func preferred(a item, b item, now string) bool {
	aStart, bStart := a.EffectiveStartDate, b.EffectiveStartDate

	switch {
	case a.IsPrimaryMeterRegion != b.IsPrimaryMeterRegion:
		return a.IsPrimaryMeterRegion
	case (aStart <= now) != (bStart <= now):
		return aStart <= now
	case aStart != bStart:
		return (aStart > bStart) == (aStart <= now)
	}

	aAmount, _ := decimal.Parse(a.RetailPrice.String())
	bAmount, _ := decimal.Parse(b.RetailPrice.String())

	if c := aAmount.Cmp(bAmount); c != 0 {
		return c < 0
	}

	return a.ProductName < b.ProductName
}
