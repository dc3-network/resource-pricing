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

package digitalocean

import (
	"context"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

// The catalog prices the add-ons of a Droplet in groups of their own, one SKU each today: volume-volumes holds Volumes
// (1-SP-BLOCK-VOLUM, per GiB-hour with a monthly cap per GiB), bandwidth the outbound transfer beyond the team's pooled
// allowance (1-DR-DROPL-BANDW, "Droplet DOKS LBaaS Bandwidth", per GiB) and reserved-ips Reserved IPs (1-NW-0FLIP-00RES, per
// hour with a monthly cap). The droplets group's Public IPv4 SKU, a Droplet's own address, is priced at 0 and left out. Each
// price is published in the unit the catalog states it in, so none is converted.
const (
	volumesGroup   = "volume-volumes"
	bandwidthGroup = "bandwidth"
	reservedGroup  = "reserved-ips"
	perGiBHour     = "GIB_PER_HOUR"
	perGiB         = "GIB"
	perHour        = "ITEM_PER_HOUR"
	// The skus of the add-on records: the availability page's name of the volume type, the catalog's name of the transfer
	// group, and the address product, whose IPv4 addresses alone are charged.
	volumeSKU    = "standard-volumes"
	bandwidthSKU = "bandwidth"
	reservedSKU  = "reserved-ipv4"
	// volumesRow is the availability page's row of the volumes the catalog prices; High Performance volumes, free during
	// their private preview, have a row of their own.
	volumesRow = "Standard Volumes"
	// freeAllowance and unassigned quote the docs (https://docs.digitalocean.com/products/droplets/details/pricing/,
	// https://docs.digitalocean.com/products/networking/reserved-ips/details/pricing/): a plan's own allowance is its
	// transfer_gib, and a reserved IPv4 address is "free when assigned to a Droplet".
	freeAllowance = "Each Droplet plan includes an amount of free outbound data transfer"
	unassigned    = "reserved but not assigned to a Droplet"
)

// addOns are the catalog SKUs of the add-ons.
type addOns struct {
	volumes   []sku
	bandwidth []sku
	reserved  []sku
}

// fetchAddOns fetches the add-on groups of the catalog.
func (c *Collector) fetchAddOns(ctx context.Context) (*addOns, error) {
	volumes, vErr := c.fetchGroup(ctx, volumesGroup)

	if vErr != nil {
		return nil, vErr
	}

	bandwidth, bErr := c.fetchGroup(ctx, bandwidthGroup)

	if bErr != nil {
		return nil, bErr
	}

	reserved, rErr := c.fetchGroup(ctx, reservedGroup)

	if rErr != nil {
		return nil, rErr
	}

	return &addOns{volumes: volumes, bandwidth: bandwidth, reserved: reserved}, nil
}

// components returns the COMPONENT records of the add-ons, priced the same everywhere ("There are no regional variations on
// bandwidth pricing"): Volumes in each region the availability page offers Standard Volumes in, transfer and reserved IPv4
// addresses in each region that offers Droplets. It fails with format_changed when a group does not hold exactly one SKU
// priced in its unit and in USD, or when fewer than minRegions regions offer volumes or Droplets (16 offer both today), and
// with parse_error on an amount that is not a decimal.
func components(in *addOns, volumeRegions []string, dropletRegions []string) ([]*model.CloudOffer, error) {
	if len(volumeRegions) < minRegions || len(dropletRegions) < minRegions {
		return nil, collector.Fail(collector.ClassFormat)
	}

	volume, vErr := addOn(in.volumes, volumesGroup, perGiBHour)

	if vErr != nil {
		return nil, vErr
	}

	bandwidth, bErr := addOn(in.bandwidth, bandwidthGroup, perGiB)

	if bErr != nil {
		return nil, bErr
	}

	reserved, rErr := addOn(in.reserved, reservedGroup, perHour)

	if rErr != nil {
		return nil, rErr
	}

	vp, vpErr := collector.OnDemandPrice(volume.Prices[0].Rate, volume.Prices[0].MonthlyCap, currency)
	rp, rpErr := collector.OnDemandPrice(reserved.Prices[0].Rate, reserved.Prices[0].MonthlyCap, currency)
	bp, bpErr := perGiBPrice(bandwidth.Prices[0].Rate)

	if vpErr != nil || rpErr != nil || bpErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	var out []*model.CloudOffer

	if vp != nil {
		out = placeComponent(out, component(volume, volumeSKU, model.Component_COMPONENT_STORAGE_GIB, vp, map[string]string{"storage_type": "block"}), "storage_gib", volumeRegions)
	}

	if bp != nil {
		out = placeComponent(out, component(bandwidth, bandwidthSKU, model.Component_COMPONENT_EGRESS_GIB, bp, map[string]string{"free_allowance": freeAllowance}), "egress_gib", dropletRegions)
	}

	if rp != nil {
		out = placeComponent(out, component(reserved, reservedSKU, model.Component_COMPONENT_IPV4, rp, map[string]string{"charged_when": unassigned}), "ipv4", dropletRegions)
	}

	return out, nil
}

// addOn returns the only SKU of a group, failing with format_changed when the group does not hold exactly one, or it is
// listed under another group or not priced exactly one way, per unit and in USD.
func addOn(skus []sku, group string, unit string) (sku, error) {
	if len(skus) != 1 || skus[0].Group.ID != group || len(skus[0].Prices) != 1 || skus[0].Prices[0].Unit != unit || skus[0].Prices[0].Currency != currency {
		return sku{}, collector.Fail(collector.ClassFormat)
	}

	return skus[0], nil
}

// perGiBPrice returns the price per GiB transferred of a rate, or nil for a rate that is not positive.
func perGiBPrice(rate string) (*model.Price, error) {
	amount, nErr := decimal.Normalize(rate)

	if nErr != nil {
		return nil, nErr
	}

	if !decimal.Positive(amount) {
		return nil, nil
	}

	return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_GIB, Currency: currency, Amount: amount}, nil
}

// component builds the record of an add-on without a region. Add-ons serve Droplets, so they are classed RESOURCE_CLASS_VM.
func component(s sku, name string, part model.Component, pr *model.Price, attrs map[string]string) *model.CloudOffer {
	attrs["catalog_sku"], attrs[attrPriceSource], attrs[collector.AttrPriceScope] = s.SKU, fromCatalog, collector.Global

	return &model.CloudOffer{
		Provider:  provider,
		Sku:       name,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     attrs,
		Source:    ID,
	}
}

// placeComponent appends a copy of template per region, with qualifier ending its id.
func placeComponent(offers []*model.CloudOffer, template *model.CloudOffer, qualifier string, regions []string) []*model.CloudOffer {
	for _, region := range regions {
		o := proto.CloneOf(template)
		o.Region = region
		o.Id = provider + ":" + region + ":" + o.GetSku() + ":on_demand:" + qualifier
		offers = append(offers, o)
	}

	return offers
}
