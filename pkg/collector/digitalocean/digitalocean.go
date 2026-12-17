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
// Catalog API (public preview, see catalog.go) and, for sizes the catalog lacks, from the public pricing pages (see
// pricing.go), in the regions the public regional availability page lists each plan type in (see availability.go). Prices
// are the same in every region.
//
// The catalog is the primary source: a size it lists comes from it alone. A pricing page size is a fallback, emitted only
// when the catalog has no size of the same slug and, for a GPU size, no size of the same GPU model and count (the catalog
// renamed three GPU slugs: the page's gpu-rtx4000x1-20gb is the catalog's gpu-4000adax1-20gb). Each record keeps its
// source's stated figures, per second from the catalog and per hour from the pages, and names its source in the
// price_source attribute. Both sources are required: if either fails or changes format, the whole source fails rather than
// publish a partial dataset.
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
	wwwHost         = "www.digitalocean.com"
	availabilityURL = "https://" + docsHost + "/platform/regional-availability/"
	dropletsURL     = "https://" + wwwHost + "/pricing/droplets"
	gpuDropletsURL  = "https://" + wwwHost + "/pricing/gpu-droplets"
	currency        = "USD"
	maxPageBytes    = 8 << 20
	// gpuGroupPrefix starts the id of every GPU Droplet group; spotGroup is the spot one.
	gpuGroupPrefix = "gpu-droplet-"
	spotGroup      = "gpu-droplet-spot"
	// attrPriceSource names the source of a record's price and specs: fromCatalog or fromPage.
	attrPriceSource = "price_source"
	fromCatalog     = "catalog"
	fromPage        = "pricing_page"
)

// Sanity floors that catch a change of upstream format, applied to each source as it lists sizes, not to what it adds to
// the dataset. Today the catalog's droplets group has 267 size SKUs, 138 of them with a size slug (the 129 v5
// configurations have none), and its GPU group 11 sizes, every one of a model the availability table lists; the droplets
// page lists 292 sizes and the GPU droplets page 10 on-demand sizes with a known GPU, all of a listed model; the
// availability tables have 16 regions and 7 on-demand GPU models.
const (
	minDropletSKUs      = 200
	minDropletSizes     = 100
	minGPUSizes         = 8
	minPageDropletSizes = 200
	minPageGPUSizes     = 8
	minRegions          = 10
	minGPUModels        = 4
	minGPUCoverage      = 0.5
)

// categories maps a plan category to its row of the availability page's Droplets table. The droplets page names its
// categories the same way.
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

// sources are the sizes both sources list: the catalog's droplets and GPU groups and the pricing pages' plans.
type sources struct {
	droplets     []sku
	gpus         []sku
	pageDroplets []plan
	pageGPUs     []plan
}

// gpuSize identifies a GPU size across sources: its GPU model, as gpuKey reduces it, and count.
type gpuSize struct {
	key   string
	count int32
}

// Collect emits one on-demand record per size and region the availability page offers its plan type in.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	droplets, dErr := c.fetchGroup(ctx, dropletsGroup)

	if dErr != nil {
		return nil, dErr
	}

	gpus, gErr := c.fetchGroup(ctx, gpuGroup)

	if gErr != nil {
		return nil, gErr
	}

	pageDroplets, pdErr := c.fetchPage(ctx, dropletsURL, dropletPlans)

	if pdErr != nil {
		return nil, pdErr
	}

	pageGPUs, pgErr := c.fetchPage(ctx, gpuDropletsURL, gpuDropletPlans)

	if pgErr != nil {
		return nil, pgErr
	}

	body, bErr := c.client.GetBytes(ctx, availabilityURL, nil, maxPageBytes)

	if bErr != nil {
		return nil, bErr
	}

	dropletAvail, gpuAvail, aErr := availabilities(body)

	if aErr != nil {
		return nil, aErr
	}

	return build(sources{droplets: droplets, gpus: gpus, pageDroplets: pageDroplets, pageGPUs: pageGPUs}, dropletAvail, gpuAvail)
}

func (c *Collector) fetchPage(ctx context.Context, rawURL string, parse func([]byte) ([]plan, error)) ([]plan, error) {
	body, gErr := c.client.GetBytes(ctx, rawURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	return parse(body)
}

// availabilities parses the Droplets and on-demand GPU tables, failing with format_changed when either is missing or too small
// or the Droplets table lacks a category's row. GPU rows are keyed by gpuKey.
func availabilities(body []byte) (*availability, *availability, error) {
	all, tErr := tables(body)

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

// build turns the catalog's sizes, then the pricing pages' sizes the catalog lacks, into offers. It fails with
// format_changed when a source lists implausibly few sizes, too few of a source's GPU sizes are of a model the availability
// table lists, or the catalog lists two GPU sizes of one model and count, which would leave the pages' GPU sizes ambiguous.
// A slug listed twice keeps its first listing.
func build(in sources, dropletAvail *availability, gpuAvail *availability) (*collector.Result, error) {
	var offers []*model.CloudOffer

	seen, seenGPU := map[string]bool{}, map[gpuSize]bool{}
	dropletSKUs, dropletSizes, gpuSizes, gpuOffered := 0, 0, 0, 0

	for _, s := range in.droplets {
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

	for _, s := range in.gpus {
		template, key, oErr := gpuOffer(s)

		if oErr != nil {
			return nil, oErr
		}

		if template == nil || seen[template.GetSku()] {
			continue
		}

		id := gpuSize{key: key, count: template.GetResources().GetGpu().GetCount()}

		if seenGPU[id] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[template.GetSku()], seenGPU[id] = true, true
		gpuSizes++
		gpuOffered += min(placeGPU(&offers, template, key, gpuAvail), 1)
	}

	if dropletSKUs < minDropletSKUs || dropletSizes < minDropletSizes || gpuSizes < minGPUSizes || float64(gpuOffered) < minGPUCoverage*float64(gpuSizes) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	pageDropletSizes, pageGPUSizes, pageGPUListed := 0, 0, 0

	for _, p := range in.pageDroplets {
		template, oErr := pageOffer(p)

		if oErr != nil {
			return nil, oErr
		}

		if template == nil {
			continue
		}

		pageDropletSizes++

		if seen[p.Slug] {
			continue
		}

		seen[p.Slug] = true
		offers = place(offers, template, dropletAvail.regionsFor(categories[p.category], p.cpuOption))
	}

	for _, p := range in.pageGPUs {
		template, oErr := pageOffer(p)

		if oErr != nil {
			return nil, oErr
		}

		if template == nil {
			continue
		}

		pageGPUSizes++
		key := gpuKey(template.GetResources().GetGpu().GetModel())

		if _, listed := gpuAvail.names[key]; listed {
			pageGPUListed++
		}

		id := gpuSize{key: key, count: template.GetResources().GetGpu().GetCount()}

		if seen[p.Slug] || seenGPU[id] {
			continue
		}

		seen[p.Slug], seenGPU[id] = true, true
		placeGPU(&offers, template, key, gpuAvail)
	}

	if pageDropletSizes < minPageDropletSizes || pageGPUSizes < minPageGPUSizes || float64(pageGPUListed) < minGPUCoverage*float64(pageGPUSizes) {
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

// placeGPU names a GPU size's model as the availability table spells it and appends a copy per region the table offers the
// model in, returning the number of regions. A model the table does not list is offered nowhere.
func placeGPU(offers *[]*model.CloudOffer, template *model.CloudOffer, key string, gpuAvail *availability) int {
	name, listed := gpuAvail.names[key]

	if !listed {
		return 0
	}

	template.Resources.Gpu.Model = name
	regions := gpuAvail.regionsFor(key, "")
	*offers = place(*offers, template, regions)

	return len(regions)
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

// sizeOffer builds the offer of a catalog size without a region, or returns nil when its list price is not positive. A size
// slug that cannot be part of an id, a missing vCPU, memory or disk attribute, or an unknown price fails with
// format_changed.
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
		Attrs:     map[string]string{"plan_category": category, "catalog_sku": s.SKU, attrPriceSource: fromCatalog, collector.AttrPriceScope: collector.Global},
		Source:    ID,
	}

	if q := transfer(s); q != "" {
		o.Attrs["transfer_gib"] = q
	}

	return o, nil
}

// TrimFixture keeps only what the collector reads: the payload scripts of a pricing page and the Droplets and on-demand GPU
// tables of the availability page. Catalog pages are recorded whole.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	switch req.URL.Host {
	case wwwHost:
		return trimPage(body), nil
	case docsHost:
		return trimAvailability(body)
	}

	return body, nil
}
