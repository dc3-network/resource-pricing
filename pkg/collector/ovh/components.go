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

package ovh

import (
	"maps"
	"regexp"
	"strconv"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Components are priced as instances are: a page price group of a component (a block storage volume type, a public or
// floating IPv4 address, outgoing public traffic) selects the catalog's hourly pricing of its planCode at that price, whose
// exact amount is published in each region of the group. A group priced 0 (traffic the page shows as "included") is left
// out, as is a group no catalog pricing matches.
//
// The catalog states each price per hour, as published: a volume per GiB per hour (unit "GiB*h"; the page writes "Go"), an
// address per hour ("price for one hour"), and traffic per GiB (unit "GiB"). Traffic is tiered: the Asia-Pacific regions'
// first tier, 1 to 1024 GiB, is priced 0 (the page: "1 To/mois de trafic public sortant est inclus pour chaque projet
// Public Cloud"), which is published as the free allowance of the paid tier.

const (
	// volumeUnit and trafficUnit are the units the catalog states a volume's and the traffic's price per.
	volumeUnit  = "GiB*h"
	trafficUnit = "GiB"
	// attrFreeAllowance is the egress allowance the catalog prices 0 before the paid tier; attrStorageType is a volume's
	// storage type, network block storage.
	attrFreeAllowance = "free_allowance"
	attrStorageType   = "storage_type"
	blockStorage      = "block"
)

// partCode is a component planCode that can be a sku: unlike a flavor's, it can hold underscores ("bandwidth_instance_out").
var partCode = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// qualifiers are the id qualifiers of the components.
var qualifiers = map[model.Component]string{model.Component_COMPONENT_STORAGE_GIB: "storage_gib", model.Component_COMPONENT_IPV4: "ipv4", model.Component_COMPONENT_EGRESS_GIB: "egress_gib"}

// components builds a subsidiary's component offers: one per component, region and paid price group of the page. It fails
// with format_changed when a planCode cannot be part of an id, a matched pricing states another unit or several paid tiers,
// or the page yields fewer volume, address or egress records than the subsidiary's floors.
func (s subsidiary) components(cat *catalog, parts []part) ([]*model.CloudOffer, error) {
	addons := cat.parts()
	counts := map[model.Component]int{}

	var out []*model.CloudOffer

	for _, p := range parts {
		if !partCode.MatchString(p.PlanCode) {
			return nil, collector.Fail(collector.ClassFormat)
		}

		for _, g := range p.Prices {
			price := g.microCents()

			if price <= 0 || len(g.Regions) == 0 {
				continue
			}

			a, ok := priced(addons[p.PlanCode], p.PlanCode, price)

			if !ok {
				continue
			}

			offers, oErr := s.partGroup(p, g, a)

			if oErr != nil {
				return nil, oErr
			}

			counts[p.component] += len(offers)
			out = append(out, offers...)
		}
	}

	if counts[model.Component_COMPONENT_STORAGE_GIB] < s.minVolumes || counts[model.Component_COMPONENT_IPV4] < s.minAddresses || counts[model.Component_COMPONENT_EGRESS_GIB] < s.minEgress {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// partGroup returns the offers of one component price group priced by addon a.
func (s subsidiary) partGroup(p part, g pagePrice, a addon) ([]*model.CloudOffer, error) {
	attrs, aErr := partAttrs(p.component, a)

	if aErr != nil {
		return nil, aErr
	}

	amt, mErr := amount(a.rate())

	if mErr != nil {
		return nil, mErr
	}

	regions, rErr := g.regions()

	if rErr != nil {
		return nil, rErr
	}

	unit := model.PriceUnit_PRICE_UNIT_HOUR

	if p.component == model.Component_COMPONENT_EGRESS_GIB {
		unit = model.PriceUnit_PRICE_UNIT_GIB
	}

	out := make([]*model.CloudOffer, 0, len(regions))

	for _, region := range regions {
		recordAttrs := map[string]string{attrSubsidiary: s.code, attrCategory: p.category}
		maps.Copy(recordAttrs, attrs)

		out = append(out, &model.CloudOffer{
			Id:        provider + ":" + region + ":" + p.PlanCode + ":on_demand:" + qualifiers[p.component],
			Provider:  provider,
			Region:    region,
			Sku:       p.PlanCode,
			Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
			Class:     model.ResourceClass_RESOURCE_CLASS_VM,
			Component: p.component,
			Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: unit, Currency: s.currency, Amount: amt}},
			Attrs:     recordAttrs,
			Source:    ID,
		})
	}

	return out, nil
}

// partAttrs checks that addon a prices the component in the unit it is published in, and returns the attributes that
// follow: a volume's storage type, block; an egress tier's free allowance, the GiB its first paid tier starts after. It
// fails with format_changed when a volume is not priced per GiB per hour, traffic not per GiB, or traffic has more than one
// paid tier.
func partAttrs(component model.Component, a addon) (map[string]string, error) {
	switch component {
	case model.Component_COMPONENT_STORAGE_GIB:
		if a.unit() != volumeUnit {
			return nil, collector.Fail(collector.ClassFormat)
		}

		return map[string]string{attrStorageType: blockStorage}, nil
	case model.Component_COMPONENT_EGRESS_GIB:
		paid := a.paid()

		if a.unit() != trafficUnit || len(paid) != 1 {
			return nil, collector.Fail(collector.ClassFormat)
		}

		if free := paid[0].Quantity.Min - 1; free > 0 {
			return map[string]string{attrFreeAllowance: strconv.FormatInt(free, 10) + " " + trafficUnit}, nil
		}
	}

	return nil, nil
}
