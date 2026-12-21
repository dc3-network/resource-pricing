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

package upcloud

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Components come from the same price list as the plans, in cents per hour: the Block Storage tiers per GiB per hour ("Any
// additional storage devices are billed per GiB per hour", docs: products/block-storage/billing) and an IPv4 address per
// hour ("Additional IPv4 addresses are billed on an hourly basis", docs: products/networking/billing). Starter and Premium
// plans include one public IPv4 address; Cloud Native and GPU plans include none. Egress is not priced: public transfer is
// included in every plan sold ("zero-cost egress" within the Fair Transfer Limit, beyond which bandwidth may be throttled),
// and the price list's public_ipv4_bandwidth_out applies only to Flexible plans, which are not sold to new customers.

const (
	// storageKey prefixes the price of a Block Storage tier in a zone's price list ("storage_maxiops"), and ipv4Key is the
	// price of an IPv4 address.
	storageKey = "storage_"
	ipv4Key    = "ipv4_address"
	// attrStorageType is a volume's storage type, network block storage.
	attrStorageType = "storage_type"
	blockStorage    = "block"
)

// storageTiers are the Block Storage tiers as the API names them: MaxIOPS, Standard and Archive, which the API still calls
// hdd ("For backwards compatibility, hdd continues to be used on the API", docs: products/block-storage/tiers). The price
// list's other storage entries, storage_backup and storage_template, price backups and templates.
var storageTiers = []string{"maxiops", "standard", "hdd"}

// Component floors, from today's counts: every one of the 16 public zones prices the 3 tiers (48 records) and an IPv4
// address (16).
const (
	minVolumes   = 36
	minAddresses = 12
)

// components returns the component records of one zone's price list: a tier or address the list does not price, or
// prices 0, has none.
func components(region string, list map[string]json.RawMessage) ([]*model.CloudOffer, error) {
	var out []*model.CloudOffer

	for _, tier := range storageTiers {
		o, oErr := component(region, tier, "storage_gib", model.Component_COMPONENT_STORAGE_GIB, list[storageKey+tier])

		if oErr != nil {
			return nil, oErr
		}

		if o != nil {
			o.Attrs = map[string]string{attrStorageType: blockStorage}
			out = append(out, o)
		}
	}

	o, oErr := component(region, ipv4Key, "ipv4", model.Component_COMPONENT_IPV4, list[ipv4Key])

	if oErr != nil {
		return nil, oErr
	}

	if o != nil {
		out = append(out, o)
	}

	return out, nil
}

// component returns the record of the price list entry raw under sku, or nil when there is no entry or it is priced 0. An
// entry priced per more than one unit fails with format_changed, one whose price is not a decimal with parse_error.
func component(region string, sku string, qualifier string, part model.Component, raw json.RawMessage) (*model.CloudOffer, error) {
	if raw == nil {
		return nil, nil
	}

	var e price

	if err := json.Unmarshal(raw, &e); err != nil || e.Amount.String() != "1" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	if n, nErr := decimal.Normalize(e.Price.String()); nErr == nil && n == "0" {
		return nil, nil
	}

	pr, pErr := hourly(e.Price.String(), false)

	if pErr != nil {
		return nil, pErr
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
		Source:    ID,
	}, nil
}

// enoughParts reports whether the component records reach the floors.
func enoughParts(parts []*model.CloudOffer) bool {
	counts := map[model.Component]int{}

	for _, o := range parts {
		counts[o.GetComponent()]++
	}

	return counts[model.Component_COMPONENT_STORAGE_GIB] >= minVolumes && counts[model.Component_COMPONENT_IPV4] >= minAddresses
}

// isPartKey reports whether a price list entry prices a component, so that TrimFixture keeps it.
func isPartKey(key string) bool {
	tier, isStorage := strings.CutPrefix(key, storageKey)

	return key == ipv4Key || (isStorage && slices.Contains(storageTiers, tier))
}
