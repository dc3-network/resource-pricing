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

// Package cl8 collects CL8 (Cloudlayer8) miCloud VPS list prices from its public miCloud VPS page
// (www.cl8.com/cloud/cloud-vps/), whose pricing table states each package's monthly price in EUR and its RAM, CPUs and disk
// (see page.go). CL8 sells them per month or per year; its General Terms and Conditions state that fees are confirmed
// inclusive of VAT, and the page states no net price.
package cl8

import (
	"context"
	"math/big"
	"regexp"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID           = "cl8"
	provider     = "cl8"
	pageURL      = "https://www.cl8.com/cloud/cloud-vps/"
	currency     = "EUR"
	maxPageBytes = 4 << 20
)

// Sanity floor that catches a change of upstream format: today the monthly table lists 12 packages.
const minPlans = 10

// regions is CL8's DC3 Latency Atlas region, its Limassol data centre. The page prices the packages for its cloud "in
// Cyprus", so every package is published there.
var regions = []string{"cy-limassol-cl8"}

var (
	// priceText is a package's price as the monthly table states it, in EUR: "€9.50 / month", "€24 / month".
	priceText = regexp.MustCompile(`^€\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*/\s*month$`)
	// sizeText is a size as the table states it: "1GB", "350GB".
	sizeText = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*([MGT]i?B)$`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for CL8.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a CL8 collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// Collect emits one on-demand record per package of the monthly pricing table.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	page, gErr := c.client.GetBytes(ctx, pageURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	list, pErr := packages(page)

	if pErr != nil {
		return nil, pErr
	}

	return offers(list)
}

// offers builds the records of list, failing with format_changed when too few packages are listed, a package does not
// resolve, or two packages share a name.
func offers(list []vps) (*collector.Result, error) {
	if len(list) < minPlans {
		return nil, collector.Fail(collector.ClassFormat)
	}

	out := make([]*model.CloudOffer, 0, len(list))
	seen := map[string]bool{}

	for _, v := range list {
		o, oErr := offer(v)

		if oErr != nil {
			return nil, oErr
		}

		if seen[o.GetSku()] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[o.GetSku()] = true
		out = append(out, o)
	}

	return &collector.Result{Offers: collector.ExpandGlobal(out, regions)}, nil
}

// offer returns the global record of v, failing with format_changed when its name, specs or price do not parse. The sku is
// the package name as stated, "VPS-1".
func offer(v vps) (*model.CloudOffer, error) {
	sku := strings.Join(strings.Fields(v.name), "-")
	res, ok := resources(v)
	stated := strings.ReplaceAll(collector.FirstSubmatch(priceText, v.price), ",", "")
	monthly, mErr := decimal.Parse(stated)

	if sku == "" || !ok || mErr != nil || monthly.Sign() <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &model.CloudOffer{
		Id:        provider + ":" + collector.Global + ":" + sku + ":on_demand",
		Provider:  provider,
		Region:    collector.Global,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: hourly(monthly)},
		Attrs:     map[string]string{"stated_price": stated, "stated_unit": "month", "tax_included": "true"},
		Source:    ID,
	}, nil
}

// hourly returns the on-demand price per hour of a monthly amount, over collector.MonthHours.
func hourly(monthly *big.Rat) *model.Price {
	return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: collector.MonthlyToHourly(monthly)}
}

// resources returns the specs of v, or false when its CPUs, RAM or disk do not parse. vCPUs are the table's CPU count; RAM
// and disk are taken in the unit the table states ("1GB", "20GB"; GB is 10^9 bytes).
func resources(v vps) (*model.Resources, bool) {
	vcpu := collector.Number(v.cpu)
	memory := sizeText.FindStringSubmatch(v.ram)
	disk := sizeText.FindStringSubmatch(v.disk)

	if vcpu <= 0 || memory == nil || disk == nil {
		return nil, false
	}

	mUnit, mOk := collector.ParseUnit(memory[2])
	dUnit, dOk := collector.ParseUnit(disk[2])
	res := &model.Resources{Vcpu: vcpu, MemoryGib: mUnit.GiB(collector.Number(memory[1])), StorageGb: dUnit.GB(collector.Number(disk[1]))}

	return res, mOk && dOk && res.GetMemoryGib() > 0 && res.GetStorageGb() > 0
}
