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

// Package hetzner collects Hetzner Cloud server list prices from Hetzner's public website, without the Cloud API, which
// needs a token. The cloud overview page (www.hetzner.com/cloud/) links the category pages (cost-optimized,
// regular-performance, general-purpose), which list every server type with its specs and the locations it is sold in (see
// page.go). Prices come from the price list those pages load, live_data_prices.json, which gives each price-list product's
// hourly and monthly price per datacenter, net of VAT, in EUR and USD. The block storage page names the Volumes product,
// and the category pages the primary IPv4 and additional traffic products (see components.go).
package hetzner

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID           = "hetzner"
	provider     = "hetzner"
	host         = "www.hetzner.com"
	overviewURL  = "https://" + host + "/cloud/"
	storageURL   = overviewURL + "block-storage/"
	pricesURL    = "https://" + host + "/_resources/app/data/app/live_data_prices.json"
	currency     = "EUR"
	maxPageBytes = 8 << 20
	// allLocations is the datacenter of a price-list product priced the same everywhere, such as the primary IPv4.
	allLocations = "ALL"
	// cloudProduct prefixes the price-list ids of cloud products; the others are dedicated servers and add-ons.
	cloudProduct = "CLOUD_"
)

// Sanity floors that catch a change of upstream format: today the overview links 3 category pages with 26 server types,
// which yield 79 records in 6 locations.
const (
	minCategories = 3
	minTypes      = 20
	minOffers     = 50
	minRegions    = 5
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Hetzner Cloud.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Hetzner Cloud collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// priceList is live_data_prices.json: price-list products by id ("CLOUD_132"), each priced per datacenter ("NBG1", or
// "ALL" for a product priced the same everywhere). Amounts are decimal strings, net of VAT.
type priceList struct {
	Products map[string]product `json:"products"`
}

type product struct {
	Locations []productLocation `json:"locations"`
}

type productLocation struct {
	Datacenter string  `json:"datacenter"`
	Active     bool    `json:"active"`
	Prices     amounts `json:"prices"`
}

// amounts are a product's prices in a location by currency ("EUR", "USD"); the setup fee is not read.
type amounts struct {
	Hourly  map[string]string `json:"hourly"`
	Monthly map[string]string `json:"monthly"`
}

// Collect emits one on-demand record per server type and location its category page sells it in, and the Volumes, traffic
// and primary IPv4 components of every such location.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	overview, oErr := c.client.GetBytes(ctx, overviewURL, nil, maxPageBytes)

	if oErr != nil {
		return nil, oErr
	}

	slugs, sErr := categories(overview)

	if sErr != nil {
		return nil, sErr
	}

	var types []serverType

	listed := 0

	for _, slug := range slugs {
		page, gErr := c.client.GetBytes(ctx, overviewURL+slug+"/", nil, maxPageBytes)

		if gErr != nil {
			return nil, gErr
		}

		rows, rErr := serverTypes(page, slug)

		if rErr != nil {
			return nil, rErr
		}

		// The overview also links pages without server types, such as load-balancer.
		if len(rows) > 0 {
			listed++
		}

		types = append(types, rows...)
	}

	if !plausible(listed, len(types)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	storage, bErr := c.client.GetBytes(ctx, storageURL, nil, maxPageBytes)

	if bErr != nil {
		return nil, bErr
	}

	v, vErr := volumePrice(storage)

	if vErr != nil {
		return nil, vErr
	}

	var prices priceList

	if err := c.client.GetJSON(ctx, pricesURL, nil, &prices); err != nil {
		return nil, err
	}

	res, cErr := offers(types, prices)

	if cErr != nil {
		return nil, cErr
	}

	parts, pErr := components(types, v, prices)

	if pErr != nil {
		return nil, pErr
	}

	res.Offers = append(res.Offers, parts...)

	return res, nil
}

// plausible reports whether enough category pages listed enough server types.
func plausible(pages int, types int) bool {
	return pages >= minCategories && types >= minTypes
}

// offers builds the records of types, failing with format_changed when a type does not resolve, two types share a server
// product, or too few records or locations result. A type listed on two pages keeps its first listing.
func offers(types []serverType, prices priceList) (*collector.Result, error) {
	var out []*model.CloudOffer

	seen, owners, regions := map[string]bool{}, map[string]string{}, map[string]bool{}

	for _, t := range types {
		sku := strings.ToLower(t.name)

		if seen[sku] {
			continue
		}

		seen[sku] = true

		for _, b := range t.boxes {
			// The first product of a box's price is the server type; the same in every box of a type and no other type's.
			if owner, ok := owners[b.products[0]]; ok && owner != sku {
				return nil, collector.Fail(collector.ClassFormat)
			}

			owners[b.products[0]] = sku

			for _, l := range b.locations {
				o, oErr := offer(t, b, l, prices)

				if oErr != nil {
					return nil, oErr
				}

				out = append(out, o)
				regions[o.GetRegion()] = true
			}
		}
	}

	if len(out) < minOffers || len(regions) < minRegions {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: out}, nil
}

// offer returns the record of server type t in location l of box b, failing with format_changed when the type's specs do
// not parse or its price does not resolve.
func offer(t serverType, b box, l string, prices priceList) (*model.CloudOffer, error) {
	res, ok := resources(t)

	if !ok {
		return nil, collector.Fail(collector.ClassFormat)
	}

	pr, pErr := boxPrice(b, l, prices)

	if pErr != nil {
		return nil, pErr
	}

	sku, region := strings.ToLower(t.name), strings.ToLower(l)
	o := &model.CloudOffer{
		Id:        provider + ":" + region + ":" + sku + ":on_demand",
		Provider:  provider,
		Region:    region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     map[string]string{"plan_category": t.category},
		Source:    ID,
	}

	if t.cpu != "" {
		o.Attrs["cpu"] = t.cpu
	}

	if t.driveType != "" {
		o.Attrs["disk_type"] = t.driveType
	}

	if tb, tOk := traffic(b.traffic); tOk {
		o.Attrs["traffic_tb"] = tb
	}

	if t.unavailable {
		o.Attrs["available"] = "false"
	}

	return o, nil
}

// resources returns the specs of t, or false when the vCPUs, RAM or drive do not parse. RAM and drive are taken in the unit
// the page states ("4 GB", "40 GB"; GB is 10^9 bytes): 4 GB is 3.725290298461914 GiB.
func resources(t serverType) (*model.Resources, bool) {
	vcpu := collector.Number(t.vcpu)
	memory, mUnit, mOk := size(t.memory)
	drive, dUnit, dOk := size(t.drive)

	if vcpu <= 0 || !mOk || !dOk {
		return nil, false
	}

	return &model.Resources{Vcpu: vcpu, MemoryGib: mUnit.GiB(memory), StorageGb: dUnit.GB(drive)}, true
}

// size parses a positive size and its unit, "4 GB".
func size(s string) (float64, collector.Unit, bool) {
	f := strings.Fields(s)

	if len(f) != 2 {
		return 0, 0, false
	}

	n := collector.Number(f[0])
	u, ok := collector.ParseUnit(f[1])

	return n, u, ok && n > 0
}

// traffic returns the included traffic of a box in TB, "20 TB" as "20", or false when the box does not state it in TB.
func traffic(s string) (string, bool) {
	n, unit, ok := strings.Cut(s, " ")

	if !ok || unit != "TB" {
		return "", false
	}

	tb, nErr := decimal.Normalize(n)

	if nErr != nil || !decimal.Positive(tb) {
		return "", false
	}

	return tb, true
}

// boxPrice returns the price of a box's server type in location l: the server product's hourly price there, with its
// monthly price as monthly_cap ("Your server's bill will never exceed its monthly price cap", as the category pages state). The box states the monthly sum of
// all its products, the server and the primary IPv4, which is checked against the price list; the record prices the server
// alone, as the Cloud API prices a server type, since a server can be created without a primary IPv4. It fails with
// format_changed when a product is not priced in l, the sum does not match, or the server has no hourly price.
func boxPrice(b box, l string, prices priceList) (*model.Price, error) {
	stated, sErr := decimal.Parse(b.monthly)

	if sErr != nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	sum := new(big.Rat)

	var hourly, monthly string

	for i, id := range b.products {
		a, ok := prices.at(id, l)
		r, rErr := decimal.Parse(a.Monthly[currency])

		if !ok || rErr != nil {
			return nil, collector.Fail(collector.ClassFormat)
		}

		sum.Add(sum, r)

		if i == 0 {
			hourly, monthly = a.Hourly[currency], a.Monthly[currency]
		}
	}

	if sum.Cmp(stated) != 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	pr, pErr := collector.OnDemandPrice(hourly, monthly, currency)

	if pErr != nil {
		return nil, pErr
	}

	if pr == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return pr, nil
}

// at returns the prices of a product in datacenter l or else, for a product priced the same everywhere, in all locations;
// false when it has neither, active.
func (p priceList) at(id string, l string) (amounts, bool) {
	var fallback *amounts

	for _, pl := range p.Products[id].Locations {
		switch {
		case !pl.Active:
		case pl.Datacenter == l:
			return pl.Prices, true
		case pl.Datacenter == allLocations && fallback == nil:
			fallback = &pl.Prices
		}
	}

	if fallback == nil {
		return amounts{}, false
	}

	return *fallback, true
}

// TrimFixture keeps only what the collector reads: the category links and server type rows of the pages, and the cloud
// products of the price list, which also prices dedicated servers.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req.URL.String() != pricesURL {
		return trimPage(body)
	}

	var list struct {
		Products map[string]json.RawMessage `json:"products"`
	}

	if err := json.Unmarshal(body, &list); err != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	kept := map[string]json.RawMessage{}

	for id, p := range list.Products {
		if strings.HasPrefix(id, cloudProduct) {
			kept[id] = p
		}
	}

	return json.Marshal(map[string]any{"products": kept})
}
