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

package hetzner

import (
	"math/big"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

// Component skus, after the products the pages name: Volumes, the traffic beyond a server's included traffic, and the
// primary IPv4 every server is created with by default (the pages' "Price incl. IPv4").
const (
	skuVolume  = "volume"
	skuTraffic = "traffic"
	skuIPv4    = "primary-ipv4"
)

// componentsPerLocation is the Volumes, traffic and primary IPv4 records of a location. Every location a category page
// sells servers in has all three, today 18 records in 6 locations; one missing means a page or the price list changed.
const componentsPerLocation = 3

var (
	// perGB converts an amount per GB (10^9 bytes) to per GiB (2^30 bytes).
	perGB = big.NewRat(int64(collector.GiB), int64(collector.GB))
	// perTB converts an amount per TB (10^12 bytes) to per GiB.
	perTB = big.NewRat(int64(collector.GiB), int64(collector.TB))
)

// components returns the Volumes, traffic and primary IPv4 records of every location the category pages sell servers in,
// failing with format_changed when a price does not resolve, two boxes of a location disagree, or a location lacks one.
func components(types []serverType, v volume, prices priceList) ([]*model.CloudOffer, error) {
	var out []*model.CloudOffer

	byID, regions := map[string]*model.CloudOffer{}, map[string]bool{}

	for _, t := range types {
		for _, b := range t.boxes {
			for _, l := range b.locations {
				parts, pErr := boxComponents(b, l, v, prices)

				if pErr != nil {
					return nil, pErr
				}

				regions[strings.ToLower(l)] = true

				for _, o := range parts {
					prev, ok := byID[o.GetId()]

					switch {
					case !ok:
						byID[o.GetId()] = o
						out = append(out, o)
					case !proto.Equal(prev, o):
						return nil, collector.Fail(collector.ClassFormat)
					}
				}
			}
		}
	}

	if len(out) != componentsPerLocation*len(regions) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// boxComponents returns the component records of location l of box b: Volumes; the traffic beyond the included traffic,
// when the box's tooltip prices it; and the primary IPv4, when the box's price adds it to the server's. It fails with
// format_changed when the price list does not price a product in l or disagrees with the price a page states.
func boxComponents(b box, l string, v volume, prices priceList) ([]*model.CloudOffer, error) {
	storage, sErr := volumeOffer(v, l, prices)

	if sErr != nil {
		return nil, sErr
	}

	out := []*model.CloudOffer{storage}

	if b.overage != nil {
		egress, eErr := trafficOffer(*b.overage, l, prices)

		if eErr != nil {
			return nil, eErr
		}

		out = append(out, egress)
	}

	if len(b.products) == 2 {
		ip, iErr := ipv4Offer(b.products[1], l, prices)

		if iErr != nil {
			return nil, iErr
		}

		out = append(out, ip)
	}

	return out, nil
}

// volumeOffer returns the Volumes record of location l: the page's price per GB per month, which the price list must state
// for l, per GiB and divided into collector.MonthHours hours.
func volumeOffer(v volume, l string, prices priceList) (*model.CloudOffer, error) {
	a, ok := prices.at(v.product, l)
	stated, sErr := decimal.Parse(v.amount)

	if !ok || sErr != nil || !same(a.Hourly[currency], stated) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	amount := collector.MonthlyToHourly(new(big.Rat).Mul(stated, perGB))
	pr := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: amount}
	attrs := map[string]string{"storage_type": "block", "stated_price": v.amount, "stated_unit": "GB-month"}

	return component(l, skuVolume, "storage_gib", model.Component_COMPONENT_STORAGE_GIB, pr, attrs, prices.global(v.product, l)), nil
}

// trafficOffer returns the record of the traffic of location l beyond a server's included traffic: the tooltip's price per
// TB, which the price list must state for l, per GiB. The tooltip must price the box's locations or all locations.
func trafficOffer(o overage, l string, prices priceList) (*model.CloudOffer, error) {
	a, ok := prices.at(o.product, l)
	stated, sErr := decimal.Parse(o.amount)

	if !ok || sErr != nil || (o.location != allLocations && o.location != l) || !same(a.Hourly[currency], stated) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	// A price per TB times a GiB over a TB is a terminating decimal; it is published exactly.
	amount, fErr := decimal.Format(new(big.Rat).Mul(stated, perTB), o.amount)

	if fErr != nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	pr := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_GIB, Currency: currency, Amount: amount}
	attrs := map[string]string{"stated_price": o.amount, "stated_unit": "TB", "free_allowance": "at least " + o.included + " TB per server"}

	return component(l, skuTraffic, "egress_gib", model.Component_COMPONENT_EGRESS_GIB, pr, attrs, prices.global(o.product, l)), nil
}

// ipv4Offer returns the primary IPv4 record of location l: the price list's hourly price, with its monthly price as
// monthly_cap, as a server's.
func ipv4Offer(id string, l string, prices priceList) (*model.CloudOffer, error) {
	a, ok := prices.at(id, l)

	if !ok {
		return nil, collector.Fail(collector.ClassFormat)
	}

	pr, pErr := collector.OnDemandPrice(a.Hourly[currency], a.Monthly[currency], currency)

	if pErr != nil {
		return nil, pErr
	}

	if pr == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return component(l, skuIPv4, "ipv4", model.Component_COMPONENT_IPV4, pr, map[string]string{}, prices.global(id, l)), nil
}

// component returns a component record of location l; global marks a price the price list states for all locations.
func component(l string, sku string, qualifier string, part model.Component, pr *model.Price, attrs map[string]string, global bool) *model.CloudOffer {
	region := strings.ToLower(l)

	if global {
		attrs[collector.AttrPriceScope] = collector.Global
	}

	return &model.CloudOffer{
		Id:        provider + ":" + region + ":" + sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     attrs,
		Source:    ID,
	}
}

// same reports whether a price-list amount is the decimal a page states.
func same(listed string, stated *big.Rat) bool {
	r, pErr := decimal.Parse(listed)

	return pErr == nil && r.Cmp(stated) == 0
}

// global reports whether product id's price in datacenter l is its price for all locations: l has no active price of its
// own.
func (p priceList) global(id string, l string) bool {
	for _, pl := range p.Products[id].Locations {
		if pl.Active && pl.Datacenter == l {
			return false
		}
	}

	return true
}
