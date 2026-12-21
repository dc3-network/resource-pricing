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

package vultr

import (
	"context"
	"net/url"
	"regexp"
	"strconv"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Vultr states the price of a reserved IP only in its docs: the Reserved IPs FAQ answers "Are reserved IPS free?" with "No,
// reserved IPs are not free and cost $3 per month", and its front matter repeats the figure ("costs $3 per month"). Docs
// pages are served as Markdown at their URL plus .md. The price is the same everywhere, so it is published in every region
// GET /v2/regions (unauthenticated) lists. Block Storage and bandwidth overage prices are stated only on www.vultr.com/pricing,
// which answers automated clients with a challenge page, and by GET /v2/blocks/tiers, which needs an API key, so they are not
// published.
const (
	reservedFAQURL = "https://docs.vultr.com/products/network/reserved-ips/faq.md"
	reservedSKU    = "reserved-ip"
	maxDocBytes    = 1 << 20
)

// minRegions catches a change of the regions listing: today it lists 33 regions.
const minRegions = 25

// monthlyPrice finds the monthly price of a reserved IP in the FAQ; its group is the amount in dollars.
var monthlyPrice = regexp.MustCompile(`(?i)\bcosts? \$([0-9]+(?:\.[0-9]+)?) per month\b`)

// regionsPage is the envelope of GET /regions, paginated by cursor like the plans.
type regionsPage struct {
	Regions []struct {
		ID string `json:"id"`
	} `json:"regions"`
	Meta struct {
		Links struct {
			Next string `json:"next"`
		} `json:"links"`
	} `json:"meta"`
}

// fetchRegions returns the ids of every listed region.
func fetchRegions(ctx context.Context, client *collector.HTTPClient) ([]string, error) {
	var out []string

	cursor := ""

	for n := 1; n <= maxPages; n++ {
		var p regionsPage

		q := url.Values{"per_page": {strconv.Itoa(pageSize)}}

		if cursor != "" {
			q.Set("cursor", cursor)
		}

		if err := client.GetJSON(ctx, baseURL+"/regions?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}

		for _, r := range p.Regions {
			out = append(out, r.ID)
		}

		cursor = p.Meta.Links.Next

		if cursor == "" || client.PageCapReached(n) {
			return out, nil
		}
	}

	return nil, collector.Fail(collector.ClassParse)
}

// reservedIP fetches the regions and the Reserved IPs FAQ and returns the reserved IP's records (see reservedIPOffers).
func reservedIP(ctx context.Context, client *collector.HTTPClient) ([]*model.CloudOffer, error) {
	regions, rErr := fetchRegions(ctx, client)

	if rErr != nil {
		return nil, rErr
	}

	faq, fErr := client.GetBytes(ctx, reservedFAQURL, nil, maxDocBytes)

	if fErr != nil {
		return nil, fErr
	}

	return reservedIPOffers(faq, regions)
}

// reservedIPOffers returns a reserved IP's price per hour, its monthly price over collector.MonthHours, in each region. It
// fails with format_changed when the FAQ states no monthly price or two different ones, or fewer than minRegions regions are
// listed.
func reservedIPOffers(faq []byte, regions []string) ([]*model.CloudOffer, error) {
	stated := ""

	for _, m := range monthlyPrice.FindAllSubmatch(faq, -1) {
		if stated != "" && string(m[1]) != stated {
			return nil, collector.Fail(collector.ClassFormat)
		}

		stated = string(m[1])
	}

	monthly, pErr := decimal.Parse(stated)

	if stated == "" || pErr != nil || monthly.Sign() <= 0 || len(regions) < minRegions {
		return nil, collector.Fail(collector.ClassFormat)
	}

	o := &model.CloudOffer{
		Id:        provider + ":" + collector.Global + ":" + reservedSKU + ":on_demand:ipv4",
		Provider:  provider,
		Region:    collector.Global,
		Sku:       reservedSKU,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: model.Component_COMPONENT_IPV4,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: collector.MonthlyToHourly(monthly)}},
		Attrs:     map[string]string{"stated_price": stated, "stated_unit": "month"},
		Source:    ID,
	}

	return collector.ExpandGlobal([]*model.CloudOffer{o}, regions), nil
}
