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

package scaleway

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

// The catalog prices each Block Storage volume type per GB, unit_of_measure gigabyte ("Block Storage Volume Low Latency 5K
// - fr-par-1 (0.000129999€ per GB)"), and each public IPv4 address product per address, unit_of_measure ip ("Zonal Flexible
// IPv4 - fr-par-1 (0.005€ per ip)"), per zone. Neither states a period; both are billed by the hour: "You are billed by the
// hour based on the size of the volume" (https://www.scaleway.com/en/docs/block-storage/faq/), and the public IPv4 an
// Instance is created with "is billed separately at an hourly rate"
// (https://www.scaleway.com/en/docs/instances/reference-content/understanding-instance-pricing/). A price is therefore per
// GB, or per address, per hour. The address products have no product type, so they come from the listing of every type.
const (
	unitGB = "gigabyte"
	unitIP = "ip"
)

// addressClasses are the IPv4 address products sold apart from a server, by catalog product name, with the class of the
// servers they attach to: "An Instance's flexible IPs cannot be attached to an Elastic Metal server and vice versa"
// (https://www.scaleway.com/en/docs/elastic-metal/faq/). The Regional Flexible IPv4, priced per region (fr-par) rather than
// per zone, is left out.
var addressClasses = map[string]model.ResourceClass{"Zonal Flexible IPv4": model.ResourceClass_RESOURCE_CLASS_VM, "Bare Metal Flexible IPv4": model.ResourceClass_RESOURCE_CLASS_BAREMETAL}

// Sanity floors that catch a change of upstream format: today 3 volume types still sold (Low Latency 5K and 15K in 12
// zones, SSD in 9) give 33 records, and each address product is sold in at least 9 zones (Zonal Flexible IPv4 in 10, Bare
// Metal Flexible IPv4 in 9).
const (
	minVolumes   = 25
	minAddresses = 6
)

// perGB converts an amount per GB (10^9 bytes) to per GiB (2^30 bytes).
var perGB = big.NewRat(int64(collector.GiB), int64(collector.GB))

// fetchComponents returns the records of the volume types and address products of the listing of every type.
func fetchComponents(ctx context.Context, client *collector.HTTPClient) ([]*model.CloudOffer, error) {
	products, pErr := fetchAll(ctx, client)

	if pErr != nil {
		return nil, pErr
	}

	return components(products)
}

// components returns the records of the volume types and address products still sold, failing with format_changed when
// too few volume records or records of an address product result, or two share an id.
func components(products []product) ([]*model.CloudOffer, error) {
	var out []*model.CloudOffer

	seen, addresses, volumes := map[string]bool{}, map[string]int{}, 0

	for _, p := range products {
		o, oErr := component(p)

		if oErr != nil {
			return nil, oErr
		}

		if o == nil {
			continue
		}

		if seen[o.GetId()] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[o.GetId()] = true
		out = append(out, o)

		if o.GetComponent() == model.Component_COMPONENT_STORAGE_GIB {
			volumes++
		} else {
			addresses[p.Product]++
		}
	}

	if volumes < minVolumes {
		return nil, collector.Fail(collector.ClassFormat)
	}

	for name := range addressClasses {
		if addresses[name] < minAddresses {
			return nil, collector.Fail(collector.ClassFormat)
		}
	}

	return out, nil
}

// isVolume reports whether a product is a Block Storage volume type (not a snapshot).
func isVolume(p product) bool {
	return p.Properties.BlockStorage != nil && p.Properties.BlockStorage.Volume != nil
}

// component returns the record of a volume type or address product still sold, or nil for any other product or one
// without a positive price: a volume per GiB per hour, its price per GB taken literally (times 1.073741824, exactly), and
// an address per hour as stated. It fails with format_changed when one is priced per another unit, for a size other than
// a positive one, without a currency or outside a zone, and with parse_error when its price does not parse.
func component(p product) (*model.CloudOffer, error) {
	volume := isVolume(p)
	class, address := addressClasses[p.Product]

	if (!volume && !address) || !sellable[p.Status] {
		return nil, nil
	}

	unit, part, qualifier := unitIP, model.Component_COMPONENT_IPV4, "ipv4"

	if volume {
		unit, part, qualifier, class = unitGB, model.Component_COMPONENT_STORAGE_GIB, "storage_gib", model.ResourceClass_RESOURCE_CLASS_VM
	}

	m, u := p.Price.RetailPrice, p.UnitOfMeasure

	if u.Unit != unit || u.Size <= 0 || m.CurrencyCode == "" || p.Locality.Zone == "" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	stated, vErr := value(m)

	if vErr != nil {
		return nil, vErr
	}

	stated.Quo(stated, big.NewRat(u.Size, 1))

	if stated.Sign() <= 0 {
		return nil, nil
	}

	attrs := map[string]string{"status": p.Status}
	amount := stated

	if volume {
		amount = new(big.Rat).Mul(stated, perGB)
		attrs["storage_type"] = "block"
		attrs["stated_unit"] = "GB-hour"
	}

	a, aErr := decimal.Format(amount, "")
	s, sErr := decimal.Format(stated, "")

	if aErr != nil || sErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	if volume {
		attrs["stated_price"] = s
	}

	sku, zone := strings.ReplaceAll(strings.ToLower(strings.Join(strings.Fields(p.Product), " ")), " ", "-"), strings.ToLower(p.Locality.Zone)

	if !skuPattern.MatchString(sku) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &model.CloudOffer{
		Id:        provider + ":" + zone + ":" + sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    zone,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     class,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: m.CurrencyCode, Amount: a}},
		Attrs:     attrs,
		Source:    ID,
	}, nil
}

// TrimFixture keeps, of the listing of every type, only the volume types and address products the collector reads, with
// total_count set to their number so that replay ends the listing there; every other response is kept whole.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req.URL.Query().Has("product_types") || !strings.HasPrefix(req.URL.String(), catalogURL) {
		return body, nil
	}

	var page catalogPage

	if err := json.Unmarshal(body, &page); err != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	var raw struct {
		Products []json.RawMessage `json:"products"`
	}

	if err := json.Unmarshal(body, &raw); err != nil || len(raw.Products) != len(page.Products) {
		return nil, collector.Fail(collector.ClassDecode)
	}

	kept := []json.RawMessage{}

	for i, p := range page.Products {
		if _, address := addressClasses[p.Product]; address || isVolume(p) {
			kept = append(kept, raw.Products[i])
		}
	}

	return json.Marshal(map[string]any{"products": kept, "total_count": len(kept)})
}
