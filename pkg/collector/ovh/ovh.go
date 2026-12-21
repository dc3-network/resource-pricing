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

// Package ovh collects OVHcloud Public Cloud instance list prices from the public, unauthenticated order catalog API (see
// catalog.go), in the regions the public pricing pages list each flavor in (see page.go).
//
// OVHcloud sells Public Cloud through subsidiaries, each with its own catalog, currency and pricing page. OVH SAS, the FR
// subsidiary, sells every region outside the United States in EUR; the US regions are sold only by OVH US, in USD, from a
// separate API (api.us.ovhcloud.com) and site (us.ovhcloud.com). Each region is published in the currency of the first
// subsidiary below whose pricing page lists it: FR, then US. The catalog has no regions, and the API that lists a flavor's
// regions needs a project and credentials, so availability comes from the product catalog the pricing page embeds, which
// lists per flavor and OS the regions of each price. A page price group selects the catalog's hourly pricing of the flavor
// at that price: the base "b3-8.consumption", or a variant for a group of regions ("b3-8.consumption.LZ.EU", ".3AZ") or one
// region (".US-EAST-LZ-DAL-A"). The amount is the catalog's, exact in micro-cents. Block storage, IPv4 addresses and
// outgoing traffic are priced the same way, as components (see components.go).
package ovh

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const (
	// ID is the source registry id.
	ID           = "ovh"
	provider     = "ovh"
	frAPI        = "https://eu.api.ovh.com/1.0"
	usAPI        = "https://api.us.ovhcloud.com/1.0"
	catalogPath  = "/order/catalog/public/cloud?ovhSubsidiary="
	maxPageBytes = 16 << 20
	// attrSubsidiary is the subsidiary that sells a record's flavor in its region; attrCategory the pricing page category
	// the flavor is listed under (general-purpose, cloud-gpu, metal, ...).
	attrSubsidiary = "subsidiary"
	attrCategory   = "category"
)

// Sanity floors that catch a change of upstream format, from today's counts: the FR catalog prices 107 instance flavors
// hourly (142 addons with the region-group variants) and its pricing page lists 80 instance flavors in 40 regions; the US
// catalog prices 56 flavors and its page lists 54 in 15 regions. Every page price group with regions resolves to a catalog
// price and specs (the Rubin flavor, announced without regions or a catalog price, has no group), and they yield 1,144
// offers. The per-subsidiary floors are in subsidiaries.
const (
	minOffers   = 800
	minCoverage = 0.9
)

var (
	regionCode = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	planCode   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
)

// subsidiary is an OVHcloud subsidiary: its catalog, its pricing page, the currency its catalog must state, and floors,
// of which minVolumes, minAddresses and minEgress count component records (see components.go).
type subsidiary struct {
	code         string
	currency     string
	catalogURL   string
	pageURL      string
	minFlavors   int
	minListings  int
	minRegions   int
	minVolumes   int
	minAddresses int
	minEgress    int
}

// The component floors, from today's counts: the FR page prices 3 volume types in 39, 39 and 38 regions (116 records), the
// public IPv4 in 40 regions and the floating IPv4 in 20 (60), and outgoing traffic in the 3 Asia-Pacific regions; the US
// page prices 3 volume types in 15 regions (45), but neither address at a price its catalog has, and no traffic.
var subsidiaries = []subsidiary{
	{code: "FR", currency: "EUR", catalogURL: frAPI + catalogPath + "FR", pageURL: "https://www.ovhcloud.com/fr/public-cloud/prices/", minFlavors: 70, minListings: 50, minRegions: 25, minVolumes: 80, minAddresses: 40, minEgress: 2},
	{code: "US", currency: "USD", catalogURL: usAPI + catalogPath + "US", pageURL: "https://us.ovhcloud.com/public-cloud/prices/", minFlavors: 35, minListings: 30, minRegions: 10, minVolumes: 30},
}

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for OVHcloud.
type Collector struct {
	client *collector.HTTPClient
}

// New returns an OVHcloud collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// Collect emits one on-demand Linux record per flavor and region a subsidiary's pricing page lists it in, and the
// component records of components.go. A region is published from the first subsidiary that lists it, and a flavor or
// component listed twice in a region keeps its first listing. Either subsidiary failing fails the whole source.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	var out []*model.CloudOffer

	owners, seen := map[string]string{}, map[string]bool{}
	instances := 0

	for _, s := range subsidiaries {
		offers, oErr := c.collect(ctx, s)

		if oErr != nil {
			return nil, oErr
		}

		for _, o := range offers {
			if owner, ok := owners[o.GetRegion()]; (ok && owner != s.code) || seen[o.GetId()] {
				continue
			}

			seen[o.GetId()] = true
			out = append(out, o)

			if o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE {
				instances++
			}
		}

		for _, o := range offers {
			if _, ok := owners[o.GetRegion()]; !ok {
				owners[o.GetRegion()] = s.code
			}
		}
	}

	if instances < minOffers {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: out}, nil
}

// collect fetches one subsidiary's catalog and pricing page and builds its instance and component offers.
func (c *Collector) collect(ctx context.Context, s subsidiary) ([]*model.CloudOffer, error) {
	var cat catalog

	if err := c.client.GetJSON(ctx, s.catalogURL, nil, &cat); err != nil {
		return nil, err
	}

	body, gErr := c.client.GetBytes(ctx, s.pageURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	listings, parts, pErr := parsePage(body)

	if pErr != nil {
		return nil, pErr
	}

	offers, oErr := s.offers(&cat, listings)

	if oErr != nil {
		return nil, oErr
	}

	components, cErr := s.components(&cat, parts)

	if cErr != nil {
		return nil, cErr
	}

	return append(offers, components...), nil
}

// offers builds a subsidiary's offers, one per flavor and region of each Linux price group of the page, priced by the
// catalog addon of the flavor whose hourly price equals the group's. It fails with format_changed when the catalog states
// another currency or subsidiary, the catalog or page lists implausibly few flavors or regions, fewer than minCoverage of
// the page's price groups resolve to a catalog price and specs, or a region or planCode cannot be part of an id.
func (s subsidiary) offers(cat *catalog, listings []listing) ([]*model.CloudOffer, error) {
	flavors := cat.flavors()

	if cat.Locale.CurrencyCode != s.currency || cat.Locale.Subsidiary != s.code || len(flavors) < s.minFlavors || len(listings) < s.minListings {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var out []*model.CloudOffer

	regions := map[string]bool{}
	groups, resolved := 0, 0

	for _, l := range listings {
		if !planCode.MatchString(l.PlanCode) {
			return nil, collector.Fail(collector.ClassFormat)
		}

		for _, g := range l.Prices {
			if g.OS != linux || len(g.Regions) == 0 {
				continue
			}

			groups++
			offers, oErr := s.group(l, g, flavors[l.PlanCode])

			if oErr != nil {
				return nil, oErr
			}

			if len(offers) == 0 {
				continue
			}

			resolved++

			for _, o := range offers {
				regions[o.GetRegion()] = true
			}

			out = append(out, offers...)
		}
	}

	if len(regions) < s.minRegions || float64(resolved) < minCoverage*float64(groups) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// group returns the offers of one price group, none when no hourly pricing of the flavor has the group's price or the
// flavor lacks resources. A region listed twice in a group is emitted once.
func (s subsidiary) group(l listing, g pagePrice, addons []addon) ([]*model.CloudOffer, error) {
	a, ok := priced(addons, l.PlanCode, g.microCents())

	if !ok {
		return nil, nil
	}

	res, class := a.Blobs.Technical.resources(l.metal)

	if res == nil {
		return nil, nil
	}

	amt, aErr := amount(a.rate())

	if aErr != nil {
		return nil, aErr
	}

	regions, rErr := g.regions()

	if rErr != nil {
		return nil, rErr
	}

	out := make([]*model.CloudOffer, 0, len(regions))

	for _, region := range regions {
		out = append(out, &model.CloudOffer{
			Id:        provider + ":" + region + ":" + l.PlanCode + ":on_demand",
			Provider:  provider,
			Region:    region,
			Sku:       l.PlanCode,
			Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
			Class:     class,
			Resources: proto.CloneOf(res),
			Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: s.currency, Amount: amt}},
			Attrs:     map[string]string{attrSubsidiary: s.code, attrCategory: l.category},
			Source:    ID,
		})
	}

	return out, nil
}

// regions returns the group's regions lowercased, each once, failing with format_changed when one cannot be part of an id.
func (p pagePrice) regions() ([]string, error) {
	out := make([]string, 0, len(p.Regions))
	seen := map[string]bool{}

	for _, raw := range p.Regions {
		region := strings.ToLower(raw)

		if !regionCode.MatchString(region) {
			return nil, collector.Fail(collector.ClassFormat)
		}

		if seen[region] {
			continue
		}

		seen[region] = true
		out = append(out, region)
	}

	return out, nil
}

// priced returns the hourly pricing of code at price, in micro-cents: the base pricing ("b3-8.consumption",
// "publicip.ip.hour.consumption"), else the matching variant first by planCode. Variants at one price differ only in name
// and the regions they are sold in, which the page gives.
func priced(addons []addon, code string, price int64) (addon, bool) {
	var best addon

	found := false

	for _, a := range addons {
		if a.rate() != price {
			continue
		}

		if base, variant := baseCode(a.PlanCode); base == code && variant == "" {
			return a, true
		}

		if !found || a.PlanCode < best.PlanCode {
			best, found = a, true
		}
	}

	return best, found
}

// TrimFixture keeps only what the collector reads: the catalog's currency, hourly Linux flavor addons and component addons,
// and the compute and component categories of a pricing page's product catalog.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if strings.HasPrefix(req.URL.Path, "/1.0/order/catalog/") {
		return trimCatalog(body)
	}

	return trimPage(body)
}
