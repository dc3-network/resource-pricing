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

// Package digitalocean collects DigitalOcean Droplet and on-demand GPU Droplet list prices from the unauthenticated Product
// Catalog API (public preview, see catalog.go), in the regions the public regional availability page lists each plan type
// in (see availability.go). Prices are the same in every region.
package digitalocean

import (
	"context"
	"maps"
	"net/http"
	"regexp"
	"slices"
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
	docsHost        = "docs.digitalocean.com"
	availabilityURL = "https://" + docsHost + "/platform/regional-availability/"
	currency        = "USD"
	maxPageBytes    = 8 << 20
	// gpuGroupPrefix starts the id of every GPU Droplet group; spotGroup is the spot one.
	gpuGroupPrefix = "gpu-droplet-"
	spotGroup      = "gpu-droplet-spot"
)

// Sanity floors that catch a change of upstream format. Today the droplets group has 267 size SKUs, 138 of them with a size
// slug (the 129 v5 configurations have none), the GPU group 11 sizes, the availability tables 16 regions and 7 on-demand GPU
// models, and every GPU size has a model the table lists.
const (
	minDropletSKUs  = 200
	minDropletSizes = 100
	minGPUSizes     = 8
	minRegions      = 10
	minGPUModels    = 4
	minGPUCoverage  = 0.5
)

// categories maps a plan category to its row of the availability page's Droplets table.
var categories = map[string]string{basic: "Basic", "generalPurpose": "General Purpose", "cpuOptimized": "CPU-Optimized", "memoryOptimized": "Memory-Optimized", "storageOptimized": "Storage-Optimized", v5: "v5"}

var slugPattern = regexp.MustCompile(`^[^:\s]+$`)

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

// Collect emits one on-demand per-second record per size and region the availability page offers its plan type in.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	droplets, dErr := c.fetchGroup(ctx, dropletsGroup)

	if dErr != nil {
		return nil, dErr
	}

	gpus, gErr := c.fetchGroup(ctx, gpuGroup)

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

// availabilities parses the Droplets and on-demand GPU tables, failing with format_changed when either is missing or too small
// or the Droplets table lacks a category's row. GPU rows are keyed by gpuKey.
func availabilities(page []byte) (*availability, *availability, error) {
	all, tErr := tables(page)

	if tErr != nil {
		return nil, nil, tErr
	}

	// A missing table parses to no regions, which the floor below rejects.
	dropletAvail, dErr := all[dropletTable].parse()

	if dErr != nil {
		return nil, nil, dErr
	}

	gpuAvail, gErr := all[gpuTable].parse()

	if gErr != nil {
		return nil, nil, gErr
	}

	// Rows of one model ("NVIDIA B300, air-cooled" and "NVIDIA B300, liquid-cooled") merge, in label order.
	byModel, names := map[string]map[string]string{}, map[string]string{}

	for _, label := range slices.Sorted(maps.Keys(gpuAvail.rows)) {
		name := gpuModel(label)
		key := gpuKey(name)

		if key == "" {
			continue
		}

		if byModel[key] == nil {
			byModel[key], names[key] = map[string]string{}, name
		}

		for region, note := range gpuAvail.rows[label] {
			if _, ok := byModel[key][region]; !ok {
				byModel[key][region] = note
			}
		}
	}

	gpuAvail.rows, gpuAvail.names = byModel, names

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

// build turns catalog SKUs into offers, failing with format_changed when the catalog yields implausibly few sizes or too few
// GPU sizes match an availability row. A slug listed twice keeps its first listing.
func build(droplets []sku, gpus []sku, dropletAvail *availability, gpuAvail *availability) (*collector.Result, error) {
	var offers []*model.CloudOffer

	seen := map[string]bool{}
	dropletSKUs, dropletSizes, gpuSizes, gpuOffered := 0, 0, 0, 0

	for _, s := range droplets {
		template, category, option, oErr := dropletOffer(s)

		if oErr != nil {
			return nil, oErr
		}

		if category != "" {
			dropletSKUs++
		}

		if template == nil || seen[template.GetSku()] {
			continue
		}

		seen[template.GetSku()] = true
		dropletSizes++
		offers = place(offers, template, dropletAvail.regionsFor(categories[category], option))
	}

	for _, s := range gpus {
		template, key, oErr := gpuOffer(s)

		if oErr != nil {
			return nil, oErr
		}

		if template == nil || seen[template.GetSku()] {
			continue
		}

		seen[template.GetSku()] = true
		gpuSizes++
		name, listed := gpuAvail.names[key]

		if !listed {
			continue
		}

		template.Resources.Gpu.Model = name
		regions := gpuAvail.regionsFor(key, "")
		gpuOffered += min(len(regions), 1)
		offers = place(offers, template, regions)
	}

	if dropletSKUs < minDropletSKUs || dropletSizes < minDropletSizes || gpuSizes < minGPUSizes || float64(gpuOffered) < minGPUCoverage*float64(gpuSizes) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: offers}, nil
}

// place appends a copy of template per region.
func place(offers []*model.CloudOffer, template *model.CloudOffer, regions []string) []*model.CloudOffer {
	for _, region := range regions {
		o := proto.CloneOf(template)
		o.Region = region
		o.Id = provider + ":" + region + ":" + o.GetSku() + ":on_demand"
		offers = append(offers, o)
	}

	return offers
}

// dropletOffer converts a SKU of the droplets group into an offer without a region, with its category and CPU option. A SKU
// that is not a size (Public IPv4, Custom Images) has no category; a v5 configuration, which the catalog gives no size
// slug, and a size without a positive price have a category but no offer. A size outside the known groups, without a
// required attribute, of an unknown plan or, v5 aside, without a size slug fails with format_changed.
func dropletOffer(s sku) (*model.CloudOffer, string, string, error) {
	a := s.attrs()

	if !isSize(a) {
		return nil, "", "", nil
	}

	if !dropletGroups[s.Group.ID] {
		return nil, "", "", collector.Fail(collector.ClassFormat)
	}

	category, option, cErr := classify(s, a)

	if cErr != nil {
		return nil, "", "", cErr
	}

	slug := a[attrSlug].Value

	if slug == "" && category == v5 {
		return nil, category, option, nil
	}

	o, oErr := sizeOffer(s, a, slug, category)

	if oErr != nil || o == nil {
		return nil, category, option, oErr
	}

	if option != "" {
		o.Attrs["cpu_option"] = option
	}

	return o, category, option, nil
}

// gpuOffer converts a SKU of the on-demand GPU group into an offer without a region or GPU model name, with the gpuKey of
// its model. A SKU that is not a size, or has no positive price, has no offer. A spot or unknown group, a missing attribute
// or a GPU count that is not whole fails with format_changed.
func gpuOffer(s sku) (*model.CloudOffer, string, error) {
	a := s.attrs()

	if !isSize(a) {
		return nil, "", nil
	}

	if !strings.HasPrefix(s.Group.ID, gpuGroupPrefix) || s.Group.ID == spotGroup {
		return nil, "", collector.Fail(collector.ClassFormat)
	}

	count, cErr := quantity(a, attrGPUCount, "")

	if cErr != nil {
		return nil, "", cErr
	}

	if count != float64(int32(count)) {
		return nil, "", collector.Fail(collector.ClassFormat)
	}

	gpuName, nErr := textAttr(a, attrGPUModel)

	if nErr != nil {
		return nil, "", nErr
	}

	// gpu_vram_gb is the memory of all of a size's GPUs: 640 for eight H100s.
	vram, vErr := quantity(a, attrGPUVRAM, gib)

	if vErr != nil {
		return nil, "", vErr
	}

	o, oErr := sizeOffer(s, a, a[attrSlug].Value, gpuClass)

	if oErr != nil || o == nil {
		return nil, "", oErr
	}

	o.Class = model.ResourceClass_RESOURCE_CLASS_GPU
	o.Resources.Gpu = &model.Gpu{Count: int32(count), VramGib: vram / count}

	return o, gpuKey(gpuName), nil
}

// sizeOffer builds the offer of a size without a region, or returns nil when its list price is not positive. A size slug
// that cannot be part of an id, a missing vCPU, memory or disk attribute, or an unknown price fails with format_changed.
func sizeOffer(s sku, a map[string]attribute, slug string, category string) (*model.CloudOffer, error) {
	if !slugPattern.MatchString(slug) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	vcpu, vErr := quantity(a, attrVCPU, "")

	if vErr != nil {
		return nil, vErr
	}

	memory, mErr := quantity(a, attrMemory, gib)

	if mErr != nil {
		return nil, mErr
	}

	disk, dErr := quantity(a, attrDisk, gib)

	if dErr != nil {
		return nil, dErr
	}

	amount, monthlyCap, pErr := listPrice(s)

	if pErr != nil || !decimal.Positive(amount) {
		return nil, pErr
	}

	o := &model.CloudOffer{
		Provider:  provider,
		Sku:       slug,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: &model.Resources{Vcpu: vcpu, MemoryGib: memory, StorageGib: disk},
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_SECOND, Currency: currency, Amount: amount, MonthlyCap: monthlyCap}},
		Attrs:     map[string]string{"plan_category": category, "catalog_sku": s.SKU, collector.AttrPriceScope: collector.Global},
		Source:    ID,
	}

	if q := transfer(s); q != "" {
		o.Attrs["transfer_gib"] = q
	}

	return o, nil
}

// TrimFixture keeps only the availability page's Droplets and on-demand GPU tables; catalog pages are recorded whole.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req.URL.Host == docsHost {
		return trimAvailability(body)
	}

	return body, nil
}
