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

// Package vultr collects Vultr cloud compute and bare metal plan list prices from the public, unauthenticated API v2, and
// the reserved IP price from Vultr's docs.
package vultr

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID       = "vultr"
	provider = "vultr"
	baseURL  = "https://api.vultr.com/v2"
	pageSize = 500
	currency = "USD"
	maxPages = 100
	// blockStorage is the storage_type of a plan without local disk; its disk field is not local storage.
	blockStorage = "block_storage"
)

// Sanity floors that catch a change of upstream format: today the API lists 158 cloud plans and 23 bare metal plans,
// which yield 3,120 offers; 149 of the 150 plans sold somewhere on demand resolve to a record (the free plan does not).
const (
	minPlans      = 100
	minMetalPlans = 10
	minOffers     = 2000
	minCoverage   = 0.9
)

// pricingPageGPUs are the GPUs of the vdm plans whose gpu_count and gpu_type the API leaves null, as Vultr's Cloud GPU
// pricing tables state them (https://web.archive.org/web/20250530221159/https://www.vultr.com/pricing/; www.vultr.com
// itself answers automated clients with a challenge page). Each row there gives the GPU count, GPU RAM, vCPUs and hourly
// price, and the plans below match their rows' vCPUs and hourly prices. An entry applies only while the plan's vCPU count
// still matches, so a changed plan is dropped rather than mislabelled.
var pricingPageGPUs = map[string]pricingPageGPU{
	"vcg-a16-6c-60g-16vram":     {"A16", 1, 16, 6},
	"vcg-a16-12c-120g-32vram":   {"A16", 2, 16, 12},
	"vcg-a16-96c-960g-256vram":  {"A16", 16, 16, 96},
	"vcg-a40-24c-120g-48vram":   {"A40", 1, 48, 24},
	"vcg-a40-96c-480g-192vram":  {"A40", 4, 48, 96},
	"vcg-a100-12c-120g-80vram":  {"A100", 1, 80, 12},
	"vcg-a100-96c-960g-640vram": {"A100", 8, 80, 96},
}

// pricingPageGPU is a pricingPageGPUs entry: a plan's GPU model, count and memory per GPU (in GB, as the tables' "GPU RAM"
// column states it: "16 GB"), and the vCPU count they were stated for.
type pricingPageGPU struct {
	model string
	count int32
	vram  float64
	vcpu  float64
}

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Vultr.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Vultr collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// page is the envelope of GET /plans (plans) and GET /plans-metal (plans_metal), paginated by cursor.
type page struct {
	Plans      []plan `json:"plans"`
	PlansMetal []plan `json:"plans_metal"`
	Meta       struct {
		Links struct {
			Next string `json:"next"`
		} `json:"links"`
	} `json:"meta"`
}

type price struct {
	Hourly  *json.Number `json:"hourly_cost"`
	Monthly *json.Number `json:"monthly_cost"`
}

// plan is a cloud plan (vcpu_count) or a bare metal plan (cpu_threads, cpu_cores, cpu_model). GPU plans of type vdm list
// gpu_count, gpu_type and gpu_vram_gb as null.
type plan struct {
	ID string `json:"id"`
	price
	LocationCost   map[string]price `json:"location_cost"`
	Locations      []string         `json:"locations"`
	Type           string           `json:"type"`
	InvoiceType    string           `json:"invoice_type"`
	DeployOnDemand bool             `json:"deploy_ondemand"`
	VCPUCount      float64          `json:"vcpu_count"`
	CPUThreads     float64          `json:"cpu_threads"`
	CPUCores       int64            `json:"cpu_cores"`
	CPUModel       string           `json:"cpu_model"`
	RAM            float64          `json:"ram"`
	Disk           float64          `json:"disk"`
	DiskCount      float64          `json:"disk_count"`
	StorageType    string           `json:"storage_type"`
	GPUBrand       string           `json:"gpu_brand"`
	GPUCount       *int32           `json:"gpu_count"`
	GPUType        *string          `json:"gpu_type"`
	GPUVRAMGB      *float64         `json:"gpu_vram_gb"`
	metal          bool
}

// Collect emits one on-demand record per plan and location the plan lists. location_cost overrides replace the base
// price; with an hourly price the monthly price becomes monthly_cap. Plans Vultr does not deploy on demand, free plans
// and GPU plans that do not state their GPU count and model are left out. A reserved IP is priced per hour in every region
// (see reservedIP).
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	plans, pErr := fetchAll(ctx, c.client, "/plans", false)

	if pErr != nil {
		return nil, pErr
	}

	metal, mErr := fetchAll(ctx, c.client, "/plans-metal", true)

	if mErr != nil {
		return nil, mErr
	}

	if len(plans) < minPlans || len(metal) < minMetalPlans {
		return nil, collector.Fail(collector.ClassFormat)
	}

	res, oErr := offers(append(plans, metal...))

	if oErr != nil {
		return nil, oErr
	}

	ips, iErr := reservedIP(ctx, c.client)

	if iErr != nil {
		return nil, iErr
	}

	res.Offers = append(res.Offers, ips...)

	return res, nil
}

func fetchAll(ctx context.Context, client *collector.HTTPClient, path string, metal bool) ([]plan, error) {
	var out []plan

	cursor := ""

	for n := 1; n <= maxPages; n++ {
		var p page

		q := url.Values{"per_page": {strconv.Itoa(pageSize)}}

		if cursor != "" {
			q.Set("cursor", cursor)
		}

		if err := client.GetJSON(ctx, baseURL+path+"?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}

		for _, pl := range append(p.Plans, p.PlansMetal...) {
			pl.metal = metal
			out = append(out, pl)
		}

		cursor = p.Meta.Links.Next

		if cursor == "" || client.PageCapReached(n) {
			return out, nil
		}
	}

	return nil, collector.Fail(collector.ClassParse)
}

// offers builds the records of plans and fails with format_changed when too few plans or records resolve.
func offers(plans []plan) (*collector.Result, error) {
	out := make([]*model.CloudOffer, 0, len(plans)*20)
	sold, resolved := 0, 0

	for _, p := range plans {
		if !p.DeployOnDemand || len(p.Locations) == 0 {
			continue
		}

		sold++
		emitted := false

		for _, region := range p.Locations {
			o, oErr := offer(p, region)

			if oErr != nil {
				return nil, oErr
			}

			if o != nil {
				out = append(out, o)
				emitted = true
			}
		}

		if emitted {
			resolved++
		}
	}

	if len(out) < minOffers || float64(resolved) < minCoverage*float64(sold) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: out}, nil
}

// offer returns nil when the plan has no price in region or lacks the resources a record needs.
func offer(p plan, region string) (*model.CloudOffer, error) {
	pp := p.price

	if lc, ok := p.LocationCost[region]; ok {
		pp = lc
	}

	pr, pErr := toPrice(pp)

	if pErr != nil || pr == nil {
		return nil, pErr
	}

	res, class := resources(p)

	if res == nil {
		return nil, nil
	}

	o := &model.CloudOffer{
		Id:        provider + ":" + region + ":" + p.ID + ":on_demand",
		Provider:  provider,
		Region:    region,
		Sku:       p.ID,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     class,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     map[string]string{"invoice_type": p.InvoiceType},
		Source:    ID,
	}

	// type is the plan family (vc2, vhf, vcg, ...) on /plans and the disk type (SSD, NVMe) on /plans-metal.
	if p.metal {
		o.Attrs["disk_type"] = p.Type
		o.Attrs["bare_metal"] = "true"
		o.Attrs["cpu_model"] = p.CPUModel
		o.Attrs["cpu_cores"] = strconv.FormatInt(p.CPUCores, 10)
	} else {
		o.Attrs["plan_type"] = p.Type
	}

	if p.StorageType != "" {
		o.Attrs["storage_type"] = p.StorageType
	}

	return o, nil
}

// resources returns nil when the plan lacks vCPUs or memory, or is a GPU plan whose GPU count or model is unset (or names
// the brand alone) and that pricingPageGPUs does not describe. A bare metal plan's vCPUs are its hardware threads;
// gpu_vram_gb is the plan's total GPU memory. Each size is taken in the unit the API reference (https://www.vultr.com/api/)
// states for it: ram "The amount of RAM in MB" (2048 is 1.9073486328125 GiB), disk "The disk size in GB" and gpu_vram_gb
// "Total GPU VRAM in GB", so disk and GPU memory are recorded as is.
func resources(p plan) (*model.Resources, model.ResourceClass) {
	class := model.ResourceClass_RESOURCE_CLASS_VM
	res := &model.Resources{Vcpu: p.VCPUCount, MemoryGib: collector.MB.GiB(p.RAM)}

	if p.metal {
		class = model.ResourceClass_RESOURCE_CLASS_BAREMETAL
		res.Vcpu = p.CPUThreads
	}

	if p.StorageType != blockStorage {
		res.StorageGb = collector.GB.GB(p.Disk * max(p.DiskCount, 1))
	}

	if res.Vcpu <= 0 || res.MemoryGib <= 0 {
		return nil, class
	}

	if p.GPUBrand == "" || strings.EqualFold(p.GPUBrand, "none") {
		return res, class
	}

	name := ""

	if p.GPUType != nil {
		name = gpuModel(p.GPUBrand, *p.GPUType)
	}

	if p.GPUCount == nil || *p.GPUCount <= 0 || name == "" {
		g, ok := pricingPageGPUs[p.ID]

		if !ok || g.vcpu != res.Vcpu {
			return nil, class
		}

		res.Gpu = &model.Gpu{Model: g.model, Count: g.count, VramGb: collector.GB.GB(g.vram)}

		return res, model.ResourceClass_RESOURCE_CLASS_GPU
	}

	res.Gpu = &model.Gpu{Model: name, Count: *p.GPUCount}

	if p.GPUVRAMGB != nil {
		res.Gpu.VramGb = collector.GB.Each(*p.GPUVRAMGB, float64(*p.GPUCount))
	}

	return res, model.ResourceClass_RESOURCE_CLASS_GPU
}

// gpuModel names the GPU of gpu_type without its brand prefix (see collector.GPUModel): NVIDIA_A100_SXM is "A100",
// AMD_MI300X is "MI300X".
func gpuModel(brand, gpuType string) string {
	name := gpuType

	if len(name) > len(brand) && strings.EqualFold(name[:len(brand)+1], brand+"_") {
		name = name[len(brand)+1:]
	}

	return collector.GPUModel(name)
}

// toPrice returns nil when the plan has no positive hourly price (see collector.OnDemandPrice). The monthly price is a
// monthly_cap only when it caps the bill.
func toPrice(p price) (*model.Price, error) {
	return collector.OnDemandPrice(text(p.Hourly), text(p.Monthly), currency)
}

// text is the literal of a JSON number, or "" when it is missing.
func text(n *json.Number) string {
	if n == nil {
		return ""
	}

	return n.String()
}
