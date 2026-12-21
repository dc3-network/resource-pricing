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

// Package scaleway collects Scaleway Instance (CPU and GPU) and Elastic Metal list prices, and those of Block Storage
// volumes and public IPv4 addresses (see components.go), from the public, unauthenticated Product Catalog API (v2alpha1, see
// catalog.go), with GPU memory from the unauthenticated Instance API's server types (see servers.go). Prices are per zone
// and in EUR, as the catalog states them.
package scaleway

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID       = "scaleway"
	provider = "scaleway"
	// windowsSuffix ends the offer id of an Instance type sold with a Windows Server licence (POP2-2C-8G-WIN); the catalog
	// has no other licence flag.
	windowsSuffix = "-WIN"
	// gpuRange is the range of an Instance type with GPUs.
	gpuRange = "GPU"
)

// Sanity floors that catch a change of upstream format: today the catalog lists 1,524 products of the instance and
// elastic_metal types; 851 Instance and 158 Elastic Metal products are sold on demand (hourly or per minute, not retired
// or past end of sale, Windows left out), every one of which resolves, in 12 zones, to 1,009 records; 23 GPU Instance
// types are sold in 3 zones, each of which the Instance API lists with its GPU memory.
const (
	minProducts     = 1000
	minInstances    = 500
	minMetal        = 80
	minZones        = 8
	minCoverage     = 0.9
	minGPUTypes     = 10
	minVRAMCoverage = 0.9
	minServerTypes  = 20
)

// sellable are the statuses of a product Scaleway still sells: the others are past end of sale, deployment or life.
var sellable = map[string]bool{"public_beta": true, "preview": true, "general_availability": true, "end_of_new_features": true, "end_of_growth": true}

var (
	// skuPattern is the grammar of a record id's sku: no colon or space.
	skuPattern = regexp.MustCompile(`^[^:\s]+$`)
	// blackwellRTX is an Instance GPU type of NVIDIA's Blackwell workstation line, which NVIDIA sells only as RTX PRO:
	// Scaleway's pricing page names the RTX6000-Blackwell of its RTX6000B types "RTX PRO 6000", and the catalog names the
	// Elastic Metal GPUs of the same line "RTX PRO 4500 Blackwell" and "RTX PRO 6000 Blackwell SE".
	blackwellRTX = regexp.MustCompile(`(?i)^RTX\s*([0-9]+)\s+Blackwell$`)
	// serverEdition is the "SE" (Server Edition) after an Elastic Metal GPU type: "RTX PRO 6000 Blackwell SE".
	serverEdition = regexp.MustCompile(`\s+SE$`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Scaleway.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Scaleway collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// Collect emits one on-demand record per Instance and Elastic Metal product the catalog sells by the hour or minute, in
// its zone, and one per Block Storage volume type and IPv4 address product in its zone (see components.go). Apple silicon
// (macOS, a 24-hour minimum), Dedibox (monthly), monthly and setup prices and Windows types are left out.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	products, pErr := fetchProducts(ctx, c.client)

	if pErr != nil {
		return nil, pErr
	}

	if len(products) < minProducts {
		return nil, collector.Fail(collector.ClassFormat)
	}

	vram, vErr := fetchVRAM(ctx, c.client, gpuZones(products))

	if vErr != nil {
		return nil, vErr
	}

	res, oErr := offers(products, vram)

	if oErr != nil {
		return nil, oErr
	}

	parts, cErr := fetchComponents(ctx, c.client)

	if cErr != nil {
		return nil, cErr
	}

	res.Offers = append(res.Offers, parts...)

	return res, nil
}

// candidate reports whether a product is an Instance or Elastic Metal server sold on demand: a sellable status, a price per
// hour or minute and, for an Instance type, no Windows licence.
func candidate(p product) bool {
	if _, priced := perHour[p.UnitOfMeasure.Unit]; !sellable[p.Status] || !priced {
		return false
	}

	if in := p.Properties.Instance; in != nil {
		return !strings.HasSuffix(strings.ToUpper(in.OfferID), windowsSuffix)
	}

	return p.Properties.ElasticMetal != nil
}

// gpuZones returns, sorted, the zones of the GPU Instance types the catalog sells.
func gpuZones(products []product) []string {
	var zones []string

	for _, p := range products {
		if candidate(p) && isGPUInstance(p) && p.Locality.Zone != "" && !slices.Contains(zones, p.Locality.Zone) {
			zones = append(zones, p.Locality.Zone)
		}
	}

	slices.Sort(zones)

	return zones
}

// isGPUInstance reports whether a product is an Instance type with GPUs.
func isGPUInstance(p product) bool {
	return p.Properties.Instance != nil && (p.Properties.Instance.Range == gpuRange || p.Properties.Hardware.gpuCount() > 0)
}

// offers builds the records of the candidate products and fails with format_changed when too few products, zones or GPU
// memory sizes resolve, a candidate is not in a zone or two candidates share an id. vram is the memory per GPU of each
// Instance type in bytes (see fetchVRAM).
func offers(products []product, vram map[string]float64) (*collector.Result, error) {
	out := make([]*model.CloudOffer, 0, len(products))
	seen := map[string]bool{}
	zones := map[string]bool{}
	instances, metal, sold, gpus, gpusWithVRAM := 0, 0, 0, 0, 0

	for _, p := range products {
		if !candidate(p) {
			continue
		}

		sold++

		if p.Locality.Zone == "" {
			return nil, collector.Fail(collector.ClassFormat)
		}

		o, oErr := offer(p, vram)

		if oErr != nil {
			return nil, oErr
		}

		if o == nil {
			continue
		}

		if seen[o.GetId()] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[o.GetId()] = true
		zones[o.GetRegion()] = true
		out = append(out, o)

		if p.Properties.Instance != nil {
			instances++
		} else {
			metal++
		}

		if g := o.GetResources().GetGpu(); g != nil && p.Properties.Instance != nil {
			gpus++

			if g.GetVramGb() > 0 {
				gpusWithVRAM++
			}
		}
	}

	switch {
	case instances < minInstances || metal < minMetal || len(zones) < minZones:
		return nil, collector.Fail(collector.ClassFormat)
	case float64(len(out)) < minCoverage*float64(sold):
		return nil, collector.Fail(collector.ClassFormat)
	case gpus < minGPUTypes || float64(gpusWithVRAM) < minVRAMCoverage*float64(gpus):
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: out}, nil
}

// offer returns the record of a candidate product, or nil when it has no positive price, its sku does not fit the id
// grammar or it lacks the resources a record needs.
func offer(p product, vram map[string]float64) (*model.CloudOffer, error) {
	pr, pErr := hourlyPrice(p.Price.RetailPrice, p.UnitOfMeasure)

	if pErr != nil || pr == nil {
		return nil, pErr
	}

	h, sku := p.Properties.Hardware, p.Product

	if p.Properties.Instance != nil {
		sku = p.Properties.Instance.OfferID
	}

	if !skuPattern.MatchString(sku) {
		return nil, nil
	}

	res := resources(h, vram[sku])

	if res == nil {
		return nil, nil
	}

	attrs := map[string]string{"billing_unit": p.UnitOfMeasure.Unit, "status": p.Status, "cpu_arch": h.CPU.Arch}
	class := model.ResourceClass_RESOURCE_CLASS_BAREMETAL

	if in := p.Properties.Instance; in != nil {
		class = model.ResourceClass_RESOURCE_CLASS_VM
		attrs["range"] = in.Range
		attrs["shared_cpu"] = strconv.FormatBool(h.CPU.Shared)
	} else {
		attrs["range"] = p.Properties.ElasticMetal.Range
		attrs["offer_id"] = p.Properties.ElasticMetal.OfferID
		attrs["bare_metal"] = "true"
	}

	if res.GetGpu() != nil {
		class = model.ResourceClass_RESOURCE_CLASS_GPU
	}

	zone := strings.ToLower(p.Locality.Zone)

	return &model.CloudOffer{
		Id:        provider + ":" + zone + ":" + sku + ":on_demand",
		Provider:  provider,
		Region:    zone,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     class,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     attrs,
		Source:    ID,
	}, nil
}

// resources returns nil when the hardware lacks vCPUs or memory, or has GPUs of no model. Each size is taken in the unit
// the catalog reference (https://www.scaleway.com/en/developers/api/product-catalog/public-catalog/) states for it: ram.size
// "The size of the RAM in bytes" and storage.total "The total size of the storage in bytes", the local disks of an Elastic
// Metal server (its "2 x 1.02 TB" is 2,048,419,086,336 bytes) and 0 for an Instance, whose storage is block or dynamic. An
// Instance's vCPUs are cpu.virtual.count, an Elastic Metal server's its hardware threads. vram is the memory per GPU in
// bytes, 0 when unknown.
func resources(h *hardware, vram float64) *model.Resources {
	if h == nil {
		return nil
	}

	vcpu := float64(h.CPU.Threads)

	if h.CPU.Virtual != nil && h.CPU.Virtual.Count > 0 {
		vcpu = float64(h.CPU.Virtual.Count)
	}

	res := &model.Resources{Vcpu: vcpu, MemoryGib: byteUnit.GiB(h.RAM.Size), StorageGb: byteUnit.GB(h.Storage.Total)}

	if res.GetVcpu() <= 0 || res.GetMemoryGib() <= 0 {
		return nil
	}

	n := h.gpuCount()

	if n == 0 {
		return res
	}

	name := gpuModel(h.GPU.Type)

	if name == "" {
		return nil
	}

	res.Gpu = &model.Gpu{Model: name, Count: n, VramGb: byteUnit.GB(vram)}

	return res
}

// gpuModel names a GPU type as collector.GPUModel does, words separated by spaces ("H100-SXM" is "H100"), with the Blackwell
// workstation GPUs named as NVIDIA does, RTX PRO, and without the "SE" (Server Edition) after one ("RTX6000-Blackwell" and
// "RTX PRO 6000 Blackwell SE" are both "RTX PRO 6000").
func gpuModel(raw string) string {
	name := strings.Join(strings.Fields(strings.ReplaceAll(raw, "-", " ")), " ")
	name = serverEdition.ReplaceAllString(name, "")

	if m := blackwellRTX.FindStringSubmatch(name); m != nil {
		name = "RTX PRO " + m[1] + " Blackwell"
	}

	return collector.GPUModel(name)
}
