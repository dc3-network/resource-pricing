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

// Package digitalocean collects DigitalOcean droplet and GPU droplet list prices from the public pricing pages (see
// pricing.go), in the regions the public regional availability page lists each plan type in (see availability.go). Prices
// are the same in every region. No API token is used.
package digitalocean

import (
	"context"
	"maps"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const (
	// ID is the source registry id.
	ID              = "digitalocean"
	provider        = "digitalocean"
	wwwHost         = "www.digitalocean.com"
	docsHost        = "docs.digitalocean.com"
	dropletsURL     = "https://" + wwwHost + "/pricing/droplets"
	gpuDropletsURL  = "https://" + wwwHost + "/pricing/gpu-droplets"
	availabilityURL = "https://" + docsHost + "/platform/regional-availability/"
	currency        = "USD"
	maxPageBytes    = 8 << 20
	// capHours separates a monthly cap from a monthly estimate. Classic droplets bill by the hour up to 672 hours (four
	// weeks), so their monthly price caps the month; v5 and GPU droplets bill every hour, and their monthly price is 744
	// hours (31 days). A monthly price below capHours hourly charges is a cap.
	capHours = 700
)

// Sanity floors that catch a change of upstream format: today the droplets page lists 292 sizes, the GPU droplets page 14,
// the availability tables have 16 regions, the on-demand GPU table 7 models, and 10 of the 14 GPU sizes have a model the
// table lists (B300 and MI350X are listed only as spot and contract).
const (
	minDropletSizes = 200
	minGPUSizes     = 8
	minRegions      = 10
	minGPUModels    = 4
	minGPUCoverage  = 0.5
)

var sku = regexp.MustCompile(`^[^:\s]+$`)

func init() {
	collector.Register(ID, New)
}

type Collector struct {
	client *collector.HTTPClient
}

func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// Collect emits one on-demand hourly record per size and region the availability page offers its plan type in. Sizes
// without vCPUs, memory or an hourly price, and GPU sizes whose GPU is unknown, are left out.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	droplets, dErr := c.fetch(ctx, dropletsURL, dropletPlans)

	if dErr != nil {
		return nil, dErr
	}

	gpus, gErr := c.fetch(ctx, gpuDropletsURL, gpuDropletPlans)

	if gErr != nil {
		return nil, gErr
	}

	page, pErr := c.client.GetBytes(ctx, availabilityURL, nil, maxPageBytes)

	if pErr != nil {
		return nil, pErr
	}

	dropletAvail, gpuAvail, aErr := availabilities(page)

	if aErr != nil {
		return nil, aErr
	}

	return build(droplets, gpus, dropletAvail, gpuAvail)
}

func (c *Collector) fetch(ctx context.Context, rawURL string, parse func([]byte) ([]plan, error)) ([]plan, error) {
	page, gErr := c.client.GetBytes(ctx, rawURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	return parse(page)
}

// availabilities parses the Droplets and on-demand GPU tables, failing with format_changed when either is missing or too small
// or the Droplets table lacks a category's row. GPU rows are keyed by model, as gpuModel spells it.
func availabilities(page []byte) (*availability, *availability, error) {
	all, tErr := tables(page)

	if tErr != nil {
		return nil, nil, tErr
	}

	// A missing table parses to no regions, which the floor below rejects.
	droplets, gpus := all[dropletTable], all[gpuTable]
	dropletAvail, dErr := droplets.parse()

	if dErr != nil {
		return nil, nil, dErr
	}

	gpuAvail, gErr := gpus.parse()

	if gErr != nil {
		return nil, nil, gErr
	}

	// Rows of one model ("NVIDIA B300, air-cooled" and "NVIDIA B300, liquid-cooled") merge, in label order.
	byModel := map[string]map[string]string{}

	for _, label := range slices.Sorted(maps.Keys(gpuAvail.rows)) {
		m := strings.ToLower(gpuModel(label))

		if m == "" {
			continue
		}

		if byModel[m] == nil {
			byModel[m] = map[string]string{}
		}

		for region, note := range gpuAvail.rows[label] {
			if _, ok := byModel[m][region]; !ok {
				byModel[m][region] = note
			}
		}
	}

	gpuAvail.rows = byModel

	if len(dropletAvail.regions) < minRegions || len(gpuAvail.regions) < minRegions || len(gpuAvail.rows) < minGPUModels {
		return nil, nil, collector.Fail(collector.ClassFormat)
	}

	for _, row := range categories {
		if _, ok := dropletAvail.rows[row]; !ok {
			return nil, nil, collector.Fail(collector.ClassFormat)
		}
	}

	return dropletAvail, gpuAvail, nil
}

// build turns plans into offers, failing with format_changed when the pages yield implausibly few sizes or too few GPU sizes
// match an availability row. A slug listed twice keeps its first listing.
func build(droplets []plan, gpus []plan, dropletAvail *availability, gpuAvail *availability) (*collector.Result, error) {
	var offers []*model.CloudOffer

	seen := map[string]bool{}
	dropletSizes, gpuSizes, gpuOffered := 0, 0, 0

	for _, p := range slices.Concat(droplets, gpus) {
		template, tErr := offer(p)

		if tErr != nil {
			return nil, tErr
		}

		if template == nil || seen[p.Slug] {
			continue
		}

		seen[p.Slug] = true
		regions := dropletAvail.regionsFor(categories[p.category], p.cpuOption)

		if p.category != gpuClass {
			dropletSizes++
		} else {
			gpuSizes++
			regions = gpuAvail.regionsFor(strings.ToLower(template.GetResources().GetGpu().GetModel()), "")
			gpuOffered += min(len(regions), 1)
		}

		for _, region := range regions {
			o := proto.CloneOf(template)
			o.Region = region
			o.Id = provider + ":" + region + ":" + o.GetSku() + ":on_demand"
			offers = append(offers, o)
		}
	}

	if dropletSizes < minDropletSizes || gpuSizes < minGPUSizes || float64(gpuOffered) < minGPUCoverage*float64(gpuSizes) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: offers}, nil
}

// offer converts a plan into an offer without a region, or returns nil for a size outside the dataset: no usable slug,
// vCPUs, memory or hourly price, or a GPU size without a GPU model and count.
func offer(p plan) (*model.CloudOffer, error) {
	vcpu, memory, storage := number(p.CPUs.String()), number(p.Memory.String()), number(p.Disk.Boot.String())

	if !sku.MatchString(p.Slug) || vcpu <= 0 || memory <= 0 || p.Price.Hourly == "" {
		return nil, nil
	}

	pr, pErr := toPrice(p.Price)

	if pErr != nil || pr == nil {
		return nil, pErr
	}

	o := &model.CloudOffer{
		Provider:  provider,
		Sku:       p.Slug,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: &model.Resources{Vcpu: vcpu, MemoryGib: memory, StorageGib: storage},
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     map[string]string{"plan_category": p.category, collector.AttrPriceScope: collector.Global},
		Source:    ID,
	}

	if p.cpuOption != "" {
		o.Attrs["cpu_option"] = p.cpuOption
	}

	if p.API {
		o.Attrs["api_only"] = "true"
	}

	if q := number(p.Price.TransferQuota.String()); q > 0 {
		o.Attrs["transfer_gib"] = strconv.FormatFloat(q, 'f', -1, 64)
	}

	if p.category != gpuClass {
		return o, nil
	}

	g := gpu(p)

	if g == nil {
		return nil, nil
	}

	o.Class = model.ResourceClass_RESOURCE_CLASS_GPU
	o.Resources.Gpu = g

	return o, nil
}

// gpu returns the GPUs of a GPU size, or nil when the model or a whole count is unknown.
func gpu(p plan) *model.Gpu {
	name := gpuModel(p.Description)

	if p.GPU == nil || name == "" {
		return nil
	}

	count := 1.0

	if p.GPU.Variant != "" {
		count = number(p.GPU.Variant.String())
	}

	if count < 1 || count != float64(int32(count)) {
		return nil
	}

	return &model.Gpu{Model: name, Count: int32(count), VramGib: number(p.GPU.Memory.String()) / count}
}

// toPrice returns the hourly price with the monthly price as its cap when the monthly price is one (see capHours), or nil
// for a size without a positive hourly price.
func toPrice(p price) (*model.Price, error) {
	hourly, hErr := decimal.Normalize(p.Hourly.String())

	if hErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	if !decimal.Positive(hourly) {
		return nil, nil
	}

	pr := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: hourly}

	if p.Monthly == "" {
		return pr, nil
	}

	monthly, mErr := decimal.Normalize(p.Monthly.String())

	if mErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	if isCap(hourly, monthly) {
		pr.MonthlyCap = monthly
	}

	return pr, nil
}

// isCap reports whether monthly is below capHours charges of hourly. Both are normalized decimals.
func isCap(hourly string, monthly string) bool {
	h, _ := decimal.Parse(hourly)
	m, _ := decimal.Parse(monthly)

	return m.Sign() > 0 && m.Cmp(new(big.Rat).Mul(h, big.NewRat(capHours, 1))) < 0
}

// number parses a page number such as "0.5" or "25"; anything else is 0.
func number(s string) float64 {
	f, pErr := strconv.ParseFloat(s, 64)

	if pErr != nil || f < 0 {
		return 0
	}

	return f
}

// TrimFixture keeps only what the collector reads, so the pages fit in fixtures: the payload scripts of a pricing page
// and the Droplets and on-demand GPU tables of the availability page.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	switch req.URL.Host {
	case wwwHost:
		return trimPage(body), nil
	case docsHost:
		return trimAvailability(body)
	}

	return body, nil
}
