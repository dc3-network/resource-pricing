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

// Package hqserv collects HQserv's Cyprus dedicated server list prices from its public Cyprus dedicated servers page
// (www.hqserv.co.il/cyprus-dedicated-servers; hqserv.com is a parked domain), whose plan table states each server's specs
// and monthly price in EUR, and whose schema.org offer catalog repeats each price per month (see page.go). HQserv sells
// them per month (or per year, 10% cheaper); its FAQ states that prices include all taxes for customers outside Israel.
package hqserv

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
	ID           = "hqserv"
	provider     = "hqserv"
	host         = "https://www.hqserv.co.il"
	pageURL      = host + "/cyprus-dedicated-servers"
	faqURL       = host + "/faq"
	currency     = "EUR"
	maxPageBytes = 4 << 20
)

// Sanity floor that catches a change of upstream format: today the page lists 4 plans.
const minPlans = 3

// regions is HQserv's DC3 Latency Atlas region in Cyprus. The page prices its plans for Cyprus without naming a site, so
// every plan is published there.
var regions = []string{"cy-nicosia-hqserv"}

var (
	// clockText is a plan's processor line: its cores in total, its clock and, for some plans, its threads, "4 cores, 3.5
	// GHz" or "28 cores, 2.2 GHz, 56 threads".
	clockText = regexp.MustCompile(`^([0-9]+) cores?, [0-9.]+ GHz(?:, ([0-9]+) threads)?$`)
	// sizeText is a size as the table states it, with an optional count: "32 GB", "1 TB", "2× 800 GB".
	sizeText = regexp.MustCompile(`^(?:([0-9]+)× )?([0-9]+(?:\.[0-9]+)?) ([MGT]i?B)$`)
	// priceText is a plan's price as the table states it, in EUR per month: "€150/mo".
	priceText = regexp.MustCompile(`^€\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*/mo$`)
	// taxText opens the FAQ's answer to "Are taxes included?": "For customers outside Israel, prices include all taxes and no
	// VAT is added. Customers in Israel are charged VAT on top of the listed price."
	taxText = regexp.MustCompile(`^For customers outside Israel, prices include all taxes\b`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for HQserv.
type Collector struct {
	client *collector.HTTPClient
}

// New returns an HQserv collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// Collect emits one on-demand record per plan of the Cyprus page, after checking that the FAQ still states its prices
// include all taxes.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	faq, fErr := c.client.GetBytes(ctx, faqURL, nil, maxPageBytes)

	if fErr != nil {
		return nil, fErr
	}

	if tErr := taxIncluded(faq); tErr != nil {
		return nil, tErr
	}

	page, gErr := c.client.GetBytes(ctx, pageURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	list, pErr := plans(page)

	if pErr != nil {
		return nil, pErr
	}

	return offers(list)
}

// offers builds the records of list, failing with format_changed when too few plans are listed, a plan does not resolve,
// or two plans share a sku.
func offers(list []plan) (*collector.Result, error) {
	if len(list) < minPlans {
		return nil, collector.Fail(collector.ClassFormat)
	}

	out := make([]*model.CloudOffer, 0, len(list))
	seen := map[string]bool{}

	for _, p := range list {
		o, oErr := offer(p)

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

// offer returns the global record of p, failing with format_changed when its specs or price do not parse. The page names
// a plan by its processor, so the sku is the processor as stated with its spaces as hyphens and "×" as "x",
// "2x-Intel-Xeon-E5-2690-v4".
func offer(p plan) (*model.CloudOffer, error) {
	sku := strings.Join(strings.Fields(strings.ReplaceAll(p.cpu, "×", "x")), "-")
	res, threads, ok := resources(p)
	stated := strings.ReplaceAll(collector.FirstSubmatch(priceText, p.price), ",", "")
	monthly, mErr := decimal.Parse(stated)

	if sku == "" || !ok || mErr != nil || monthly.Sign() <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	o := &model.CloudOffer{
		Id:        provider + ":" + collector.Global + ":" + sku + ":on_demand",
		Provider:  provider,
		Region:    collector.Global,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_BAREMETAL,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: hourly(monthly)},
		Attrs:     map[string]string{"stated_price": stated, "stated_unit": "month", "tax_included": "true", "cpu": p.cpu},
		Source:    ID,
	}

	if threads != "" {
		o.Attrs["cpu_threads"] = threads
	}

	if p.diskType != "" {
		o.Attrs["disk_type"] = p.diskType
	}

	return o, nil
}

// hourly returns the on-demand price per hour of a monthly amount, over collector.MonthHours.
func hourly(monthly *big.Rat) *model.Price {
	return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: collector.MonthlyToHourly(monthly)}
}

// resources returns the specs of p and the threads it states ("" when none), or false when its processor line, memory or
// storage do not parse. vCPUs are the cores the page states, in total ("2× Intel Xeon E5-2690 v4", "28 cores"): it states
// threads for only some plans, which are kept as cpu_threads. Memory and storage are taken in the unit the page states
// ("32 GB"; GB is 10^9 bytes), storage as its count times its size ("2× 800 GB" is 1600 GB).
func resources(p plan) (*model.Resources, string, bool) {
	clock := clockText.FindStringSubmatch(p.clock)
	memory, mOk := size(p.memory)
	storage, sOk := size(p.storage)

	if clock == nil || !mOk || !sOk {
		return nil, "", false
	}

	cores := collector.Number(clock[1])

	if cores <= 0 {
		return nil, "", false
	}

	return &model.Resources{Vcpu: cores, MemoryGib: memory.unit.GiB(memory.n), StorageGb: storage.unit.GB(storage.n)}, clock[2], true
}

// amount is a size as the page states it: n of unit.
type amount struct {
	n    float64
	unit collector.Unit
}

// size parses a size, its count times its figure in its unit, or reports false.
func size(s string) (amount, bool) {
	m := sizeText.FindStringSubmatch(s)

	if m == nil {
		return amount{}, false
	}

	u, ok := collector.ParseUnit(m[3])
	n := collector.Number(m[2])

	if m[1] != "" {
		n *= collector.Number(m[1])
	}

	return amount{n: n, unit: u}, ok && n > 0
}
