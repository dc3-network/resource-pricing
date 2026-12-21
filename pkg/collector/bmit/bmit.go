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

// Package bmit collects BMIT dedicated server list prices from the cost calculator of BMIT's public dedicated servers page
// (www.bmit.com.mt/service/dedicated-servers/), which embeds every server configuration it offers, with its specs and its
// monthly price on a 12-month and a 24-month commitment, in a script (see page.go). BMIT sells them only per month, with
// a commitment, and states no VAT treatment; BMIT Cloud, the other compute it sells, has no public prices.
package bmit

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
	ID           = "bmit"
	provider     = "bmit"
	pageURL      = "https://www.bmit.com.mt/service/dedicated-servers/"
	currency     = "EUR"
	maxPageBytes = 4 << 20
	// commitmentMonths is the shortest commitment a server is sold on: its price12, "Total cost per month, 12 months
	// commitment" as the calculator's summary states it (price24 is the 24-month commitment).
	commitmentMonths = "12"
	// taxUnknown is attrs.tax_included of a price whose VAT treatment neither the page nor BMIT's terms state.
	taxUnknown = "unknown"
)

// Sanity floor that catches a change of upstream format: today the calculator offers 2 servers.
const minServers = 2

// regions are BMIT's DC3 Latency Atlas regions, its three Maltese data centres. The page prices each server once, for
// whichever data centre hosts it, so every server is published in each.
var regions = []string{"mt-handaq", "mt-smartcity", "mt-zejtun"}

var (
	// processorText is a server's processor as the calculator states it: an optional socket count, the model, its clock,
	// its cores per socket and its power, "2x Intel Xeon 6515P 2.3GHz 16-core 150W Processor".
	processorText = regexp.MustCompile(`^(?:([0-9]+)x )?(.+?) [0-9.]+GHz ([0-9]+)-core\b`)
	// sizeText is a size as the calculator states it, an optional count, then a figure and its unit within the text: "32GB",
	// "2x HPE 240GB SATA Read Intensive SSD".
	sizeText = regexp.MustCompile(`^(?:([0-9]+)x )?\D*?([0-9]+(?:\.[0-9]+)?) ?([MGT]i?B)\b`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for BMIT.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a BMIT collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// Collect emits one on-demand record per server the calculator offers, in each of BMIT's regions.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	page, gErr := c.client.GetBytes(ctx, pageURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	list, sErr := servers(page)

	if sErr != nil {
		return nil, sErr
	}

	return offers(list)
}

// offers builds the records of list, failing with format_changed when too few servers are offered, a server does not
// resolve, or two servers share a name.
func offers(list []server) (*collector.Result, error) {
	if len(list) < minServers {
		return nil, collector.Fail(collector.ClassFormat)
	}

	out := make([]*model.CloudOffer, 0, len(list))
	seen := map[string]bool{}

	for _, s := range list {
		o, oErr := offer(s)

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

// offer returns the global record of s, failing with format_changed when its name, specs or price do not parse. The sku is
// the name as the page states it with its spaces as hyphens, "Standard-Server".
func offer(s server) (*model.CloudOffer, error) {
	sku := strings.Join(strings.Fields(s.Name), "-")
	res, ok := resources(s.Details)
	stated, sErr := decimal.Normalize(s.Price12.String())

	if sku == "" || !ok || sErr != nil || !decimal.Positive(stated) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	monthly, _ := decimal.Parse(stated)

	return &model.CloudOffer{
		Id:        provider + ":" + collector.Global + ":" + sku + ":on_demand",
		Provider:  provider,
		Region:    collector.Global,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_BAREMETAL,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: hourly(monthly)},
		Attrs:     map[string]string{"stated_price": stated, "stated_unit": "month", "min_commitment_months": commitmentMonths, "cpu": s.Details.Processor, "tax_included": taxUnknown},
		Source:    ID,
	}, nil
}

// hourly returns the on-demand price per hour of a monthly amount, over collector.MonthHours.
func hourly(monthly *big.Rat) *model.Price {
	return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: collector.MonthlyToHourly(monthly)}
}

// resources returns the specs of a server, or false when its processor, RAM or local storage do not parse. vCPUs are the
// cores the page states, per processor times the processors ("2x ... 16-core" is 32): the page states no threads. RAM and
// storage are taken in the unit the page states ("32GB"; GB is 10^9 bytes), storage as its count times its size ("2x HPE
// 240GB SATA ..." is 480 GB).
func resources(d details) (*model.Resources, bool) {
	p := processorText.FindStringSubmatch(d.Processor)
	memory, mOk := size(d.RAM)
	storage, sOk := size(d.LocalStorage)

	if p == nil || !mOk || !sOk {
		return nil, false
	}

	sockets, cores := count(p[1]), collector.Number(p[3])

	if cores <= 0 {
		return nil, false
	}

	return &model.Resources{Vcpu: sockets * cores, MemoryGib: memory.unit.GiB(memory.n), StorageGb: storage.unit.GB(storage.n)}, true
}

// amount is a size as the page states it: n of unit.
type amount struct {
	n    float64
	unit collector.Unit
}

// size parses a size, its count times its figure in its unit, or reports false.
func size(s string) (amount, bool) {
	m := sizeText.FindStringSubmatch(strings.TrimSpace(s))

	if m == nil {
		return amount{}, false
	}

	u, ok := collector.ParseUnit(m[3])
	n := count(m[1]) * collector.Number(m[2])

	return amount{n: n, unit: u}, ok && n > 0
}

// count is an optional count prefix, "2" in "2x": 1 when absent.
func count(s string) float64 {
	if s == "" {
		return 1
	}

	return collector.Number(s)
}
