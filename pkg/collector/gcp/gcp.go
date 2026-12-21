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

// Package gcp collects Google Compute Engine on-demand (Linux) machine type prices for every region from Google's public
// pricing pages, without an API key: the pricing overview links one page per machine family category, and each page embeds
// its price tables for every region (see page.go). Custom machine types are priced per vCPU and GiB of memory and are
// published as COMPONENT records, as are block storage, internet egress and IPv4 addresses, from the disk and network pricing
// pages (see components.go). GPU memory comes from Google's GPU documentation (see docs.go).
package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const (
	// ID is the source registry id.
	ID           = "gcp"
	provider     = "gcp"
	currency     = "USD"
	site         = "https://cloud.google.com"
	overviewPath = "/products/compute/pricing"
	overviewURL  = site + overviewPath
	// maxPageBytes bounds one page with headroom; the general-purpose page is about 35 MB, the others 3 to 5 MB.
	maxPageBytes = 128 << 20
	// maxOverviewBytes bounds the overview with headroom; it is about 640 KB.
	maxOverviewBytes = 8 << 20
	// fixtureRegion is kept in fixtures for every table, besides the region the page renders.
	fixtureRegion = "europe-west1"
)

// Sanity floors that catch a change of upstream format. Today the overview links the 6 known category pages, which yield 549
// machine types in 46 regions, 547 of them priced in the rendered region (us-central1), and custom machine types of 7
// families; the rendered tables show every price read for their region. In those 46 regions the disk page yields 533 block
// storage prices of the 12 known disk types, and the network page 913 egress tiers in 44 regions and one global IPv4 price,
// published in each region.
const (
	minMachineTypes  = 400
	minRegions       = 40
	minShown         = 400
	minFamilies      = 5
	minRenderedMatch = 0.95
	minStorage       = 450
	minEgress        = 750
	minEgressRegions = 40
)

// categoryLink matches the overview's links to category pages, such as /products/compute/pricing/general-purpose#e2.
var categoryLink = regexp.MustCompile(`href="` + regexp.QuoteMeta(overviewURL) + `/([a-z0-9-]+)(?:#[^"]*)?"`)

// knownCategories are the category pages the overview links today, as of December 2026; each must be linked and yield
// machine types. Another linked page is read too, and skipped when it has none.
var knownCategories = []string{"accelerator-optimized", "compute-optimized", "general-purpose", "memory-optimized", "network-optimized", "storage-optimized"}

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Google Compute Engine.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a GCP collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	categories, cErr := c.categories(ctx)

	if cErr != nil {
		return nil, cErr
	}

	md, mErr := c.client.GetBytes(ctx, gpuDocsURL, nil, maxDocBytes)

	if mErr != nil {
		return nil, mErr
	}

	docs, dErr := parseGPUDocs(md)

	if dErr != nil {
		return nil, dErr
	}

	ds := newDataset()

	// Pages are read one at a time, so only one is held in memory.
	for _, category := range categories {
		body, gErr := c.client.GetBytes(ctx, overviewURL+"/"+category, nil, maxPageBytes)

		if gErr != nil {
			return nil, gErr
		}

		p, pErr := parsePage(body, nil)

		if pErr != nil {
			return nil, pErr
		}

		if len(p.instances) == 0 && !slices.Contains(knownCategories, category) {
			continue
		}

		if err := p.crossCheck(); err != nil {
			return nil, err
		}

		if err := ds.add(category, p); err != nil {
			return nil, err
		}
	}

	for _, rawURL := range []string{diskURL, networkURL} {
		body, gErr := c.client.GetBytes(ctx, rawURL, nil, maxComponentPageBytes)

		if gErr != nil {
			return nil, gErr
		}

		parts, pErr := parseComponents(body)

		if pErr != nil {
			return nil, pErr
		}

		if err := ds.addComponents(parts); err != nil {
			return nil, err
		}
	}

	if err := ds.counts().check(); err != nil {
		return nil, err
	}

	offers, rErr := ds.result(docs)

	if rErr != nil {
		return nil, rErr
	}

	return &collector.Result{Offers: offers}, nil
}

// categories returns the category page slugs the overview links, sorted. A known category it does not link fails with
// format_changed.
func (c *Collector) categories(ctx context.Context) ([]string, error) {
	body, gErr := c.client.GetBytes(ctx, overviewURL, nil, maxOverviewBytes)

	if gErr != nil {
		return nil, gErr
	}

	slugs := map[string]bool{}

	for _, m := range categoryLink.FindAllSubmatch(body, -1) {
		slugs[string(m[1])] = true
	}

	for _, known := range knownCategories {
		if !slugs[known] {
			return nil, collector.Fail(collector.ClassFormat)
		}
	}

	return slices.Sorted(maps.Keys(slugs)), nil
}

// dataset accumulates the records of every page by id.
type dataset struct {
	offers        map[string]*model.CloudOffer
	vram          map[string]float64
	skus          map[string]bool
	regions       map[string]bool
	families      map[string]bool
	shown         int
	disks         map[string]bool
	storage       int
	egress        int
	egressRegions map[string]bool
	ipv4          int
}

func newDataset() *dataset {
	return &dataset{offers: map[string]*model.CloudOffer{}, vram: map[string]float64{}, skus: map[string]bool{}, regions: map[string]bool{}, families: map[string]bool{}, disks: map[string]bool{}, egressRegions: map[string]bool{}}
}

// add adds the records of a page. A page without machine types, or a record that differs from one already read for the same
// id (the views of a table repeat each price), fails with format_changed.
func (ds *dataset) add(category string, p *page) error {
	if len(p.instances) == 0 {
		return collector.Fail(collector.ClassFormat)
	}

	maps.Copy(ds.vram, p.vram)

	for _, in := range p.instances {
		added, aErr := ds.put(instanceOffer(category, in))

		if aErr != nil {
			return aErr
		}

		if added && in.region == p.region {
			ds.shown++
		}

		ds.skus[in.sku] = true
		ds.regions[in.region] = true
	}

	for _, c := range p.components {
		if _, err := ds.put(componentOffer(category, c)); err != nil {
			return err
		}

		ds.families[c.family] = true
	}

	return nil
}

// addComponents adds the component prices of the disk and network pages in the regions machine types are priced in, which
// the category pages must be added first to give; a global price (IPv4) is published in each of them. Another region (today
// asia-southeast4 and us-central2, which have disk and egress prices but no machine types) is left out.
func (ds *dataset) addComponents(parts []part) error {
	regions := slices.Sorted(maps.Keys(ds.regions))
	offers := make([]*model.CloudOffer, 0, len(parts))

	for _, p := range parts {
		offers = append(offers, componentOfferOf(p))
	}

	for _, o := range collector.ExpandGlobal(offers, regions) {
		if !ds.regions[o.GetRegion()] {
			continue
		}

		added, aErr := ds.put(o)

		if aErr != nil {
			return aErr
		}

		if !added {
			continue
		}

		switch o.GetComponent() {
		case model.Component_COMPONENT_STORAGE_GIB:
			ds.storage++
			ds.disks[o.GetSku()] = true
		case model.Component_COMPONENT_EGRESS_GIB:
			ds.egress++
			ds.egressRegions[o.GetRegion()] = true
		case model.Component_COMPONENT_IPV4:
			ds.ipv4++
		}
	}

	return nil
}

// put stores o and reports whether its id is new.
func (ds *dataset) put(o *model.CloudOffer) (bool, error) {
	prev, seen := ds.offers[o.GetId()]

	if !seen {
		ds.offers[o.GetId()] = o

		return true, nil
	}

	if !proto.Equal(prev.GetPrice(), o.GetPrice()) || !proto.Equal(prev.GetResources(), o.GetResources()) {
		return false, collector.Fail(collector.ClassFormat)
	}

	return false, nil
}

// counts is what the sanity floors are checked against.
type counts struct {
	machineTypes  int
	regions       int
	shown         int
	families      int
	missingDisks  int
	storage       int
	egress        int
	egressRegions int
	ipv4          int
}

func (ds *dataset) counts() counts {
	missing := 0

	for _, sku := range knownDiskTypes {
		if !ds.disks[sku] {
			missing++
		}
	}

	return counts{machineTypes: len(ds.skus), regions: len(ds.regions), shown: ds.shown, families: len(ds.families), missingDisks: missing, storage: ds.storage, egress: ds.egress, egressRegions: len(ds.egressRegions), ipv4: ds.ipv4}
}

// check fails with format_changed when any count is under its floor, a known disk type is missing or IPv4 is not priced in
// every region.
func (n counts) check() error {
	if n.machineTypes < minMachineTypes || n.regions < minRegions || n.shown < minShown || n.families < minFamilies {
		return collector.Fail(collector.ClassFormat)
	}

	if n.missingDisks > 0 || n.storage < minStorage || n.egress < minEgress || n.egressRegions < minEgressRegions || n.ipv4 != n.regions {
		return collector.Fail(collector.ClassFormat)
	}

	return nil
}

// result returns the offers with the memory of each GPU: the documented memory of the machine type's GPU, else the memory a
// GPU price table gives for the model. A machine type whose documented GPU count differs from its price table's fails with
// format_changed, since the documentation's columns would then not be read as intended; so does a GPU without memory (the
// price tables give none for the A series models, so their documentation rows must be read).
func (ds *dataset) result(docs map[string]gpuDoc) ([]*model.CloudOffer, error) {
	out := make([]*model.CloudOffer, 0, len(ds.offers))

	for _, o := range ds.offers {
		if g := o.GetResources().GetGpu(); g != nil {
			gpus := g.GetFraction()

			if gpus == 0 {
				gpus = float64(g.GetCount())
			}

			vram := ds.vram[g.GetModel()]

			if doc, ok := docs[o.GetSku()]; ok {
				if doc.count != gpus {
					return nil, collector.Fail(collector.ClassFormat)
				}

				vram = doc.vram
			}

			// Both sources state GPU memory in GB (the documentation's "GPU memory (GB HBM3)", the price tables' "24 GB
			// GDDR6"), so it is recorded as is; a partition gets its share.
			g.VramGb = collector.GB.GB(vram * min(gpus, 1))

			if g.VramGb <= 0 {
				return nil, collector.Fail(collector.ClassFormat)
			}
		}

		out = append(out, o)
	}

	return out, nil
}

// bareMetal reports whether a machine type is a bare metal one: Google names them with a "metal" segment
// (c3-standard-192-metal, z4m-highmem-192-metal-cd).
func bareMetal(sku string) bool {
	return slices.Contains(strings.Split(sku, "-"), "metal")
}

func instanceOffer(category string, in instance) *model.CloudOffer {
	o := &model.CloudOffer{
		Id:        provider + ":" + in.region + ":" + in.sku + ":on_demand",
		Provider:  provider,
		Region:    in.region,
		Sku:       in.sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: &model.Resources{Vcpu: in.vcpu, MemoryGib: in.memoryGiB, StorageGb: in.storageGB},
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: in.amount}},
		Attrs:     map[string]string{"category": category},
		Source:    ID,
	}

	if bareMetal(in.sku) {
		o.Class = model.ResourceClass_RESOURCE_CLASS_BAREMETAL
	}

	if !in.gpu {
		return o
	}

	o.Class = model.ResourceClass_RESOURCE_CLASS_GPU
	o.Resources.Gpu = &model.Gpu{Model: in.gpuModel, Count: int32(in.gpuCount)}

	if in.gpuCount < 1 {
		o.Resources.Gpu = &model.Gpu{Model: in.gpuModel, Fraction: in.gpuCount}
	}

	return o
}

// componentOffer is the price of one vCPU, or of one GiB of memory per hour, of a family's custom machine types, under the
// sku "<family>-custom".
func componentOffer(category string, c component) *model.CloudOffer {
	sku := c.family + "-custom"
	part, qualifier := model.Component_COMPONENT_VCPU, "vcpu"

	if c.memory {
		part, qualifier = model.Component_COMPONENT_MEMORY_GIB, "memory_gib"
	}

	return &model.CloudOffer{
		Id:        provider + ":" + c.region + ":" + sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    c.region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: c.amount}},
		Attrs:     map[string]string{"category": category},
		Source:    ID,
	}
}

// TrimFixture keeps only what the collector reads, so the pages (up to 35 MB) fit in fixtures: the overview's category
// links; and of a category page, its rendered region selection and the rendered prices of that region, plus the embedded
// tables reduced to one view per region with records, for the rendered region and fixtureRegion, and for every region of
// the page's first machine type table; of the disk and network pages, their component tables (see trimComponents). The GPU
// documentation is small and kept whole.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req.URL.Host == docsHost {
		return body, nil
	}

	if req.URL.Path == diskPath || req.URL.Path == networkPath {
		return trimComponents(body)
	}

	if req.URL.Path == overviewPath {
		return bytes.Join(categoryLink.FindAll(body, -1), []byte("\n")), nil
	}

	var tables []table

	p, pErr := parsePage(body, func(t table) { tables = append(tables, t) })

	if pErr != nil {
		return nil, pErr
	}

	var kept []json.RawMessage
	var cells []string
	wide := true

	for _, t := range tables {
		var entries []json.RawMessage
		var labels []string
		done := map[string]bool{}
		keepAll := wide

		for _, raw := range t.entries {
			e, ok := decodeEntry(raw)
			region := regionCode(e.label)
			scratch := &page{vram: map[string]float64{}}

			if !ok || done[region] || scratch.add(t.title, e) == 0 {
				continue
			}

			all := keepAll && len(scratch.instances) > 0

			if !all && region != p.region && region != fixtureRegion {
				continue
			}

			wide = wide && !all
			done[region] = true
			entries = append(entries, raw)
			labels = append(labels, e.label)

			for _, in := range scratch.instances {
				if in.region == p.region {
					cells = append(cells, in.cell)
				}
			}
		}

		if len(entries) == 0 {
			continue
		}

		// Re-encoding strings and values that were just decoded cannot fail.
		fields := slices.Clone(t.fields)
		fields[1], _ = json.Marshal(labels)
		fields[3], _ = json.Marshal(entries)
		trimmed, _ := json.Marshal(fields)
		kept = append(kept, trimmed)
	}

	data, mErr := json.Marshal(kept)

	if mErr != nil {
		return nil, mErr
	}

	var b bytes.Buffer

	b.WriteString("<!doctype html>\n<html><body>\n")

	markers := map[string]bool{}

	for _, m := range selected.FindAll(p.rendered, -1) {
		markers[string(m)] = true
	}

	for _, m := range slices.Sorted(maps.Keys(markers)) {
		b.WriteString("<div role=\"option\" " + m + "></div>\n")
	}

	b.WriteString("<table>\n")

	visible := p.shown(cells)

	for _, cell := range slices.Compact(slices.Sorted(slices.Values(cells))) {
		if visible[cell] {
			b.WriteString("<tr><td>" + cell + "</td></tr>\n")
		}
	}

	b.WriteString("</table>\n<script>AF_initDataCallback({key: 'ds:0', hash: '1', data:" + string(data) + ", sideChannel: {}});</script>\n</body></html>\n")

	return b.Bytes(), nil
}
