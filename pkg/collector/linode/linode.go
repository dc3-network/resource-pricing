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

// Package linode collects Linode (Akamai Cloud) compute plan and add-on (Block Storage, network transfer, reserved IPv4)
// list prices from the public, unauthenticated API v4.
package linode

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID       = "linode"
	provider = "linode"
	baseURL  = "https://api.linode.com/v4"
	pageSize = 500
	currency = "USD"
	maxPages = 100
)

// Sanity floors that catch a change of upstream format: today the API lists 75 plan types and 2,475 availability rows, of
// which 1,420 are available in 33 regions; every available plan is a listed type and every GPU plan names a known GPU.
const (
	minTypes        = 50
	minRows         = 1600
	minAvailable    = 1000
	minRegions      = 25
	maxUnknownPlans = 10
	minGPUCoverage  = 0.5
)

// gpuModel finds the GPU in a GPU plan's label: "RTX4000 Ada" in "RTX4000 Ada x1 Small", "RTX6000" in
// "Dedicated 32GB + RTX6000 GPU x1".
var gpuModel = regexp.MustCompile(`RTX\s?[0-9]+(?:\s?Ada)?`)

// gpus are Akamai's GPUs by the model a label names, as collector.GPUModel spells it, with the GPU each is and the memory
// of one GPU in GB as Akamai states them (https://techdocs.akamai.com/cloud-computing/docs/gpu-compute-instances); the types
// API lists neither. A label's "RTX6000" is the Quadro RTX 6000, not the RTX 6000 Ada or the RTX PRO 6000.
var gpus = map[string]gpu{"RTX 4000 Ada": {"RTX 4000 Ada", 20}, "RTX 6000": {"Quadro RTX 6000", 24}}

// gpu is a gpus entry: the GPU's model and the memory of one GPU, in GB as Akamai states it ("20 GB GDDR6").
type gpu struct {
	model string
	vram  float64
}

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Linode.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Linode collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// page is the envelope of every paginated Linode list response.
type page[T any] struct {
	Data  []T `json:"data"`
	Page  int `json:"page"`
	Pages int `json:"pages"`
}

type price struct {
	Hourly  *json.Number `json:"hourly"`
	Monthly *json.Number `json:"monthly"`
}

type regionPrice struct {
	ID string `json:"id"`
	price
}

// linodeType is a plan of the types API. Both sizes are taken in MB, as stated (10^6 bytes; the stated unit is used
// literally, whatever the plan's label rounds it to): the types reference gives "The Linode type's disk size in MB" and
// memory without a unit ("Amount of RAM included in this Linode type",
// https://techdocs.akamai.com/linode-api/reference/get-linode-types), and the Linode a type deploys states the same
// figures as "The amount of RAM, in MB, this Linode has access to" and "The amount of storage space, in MB"
// (https://techdocs.akamai.com/linode-api/reference/get-linode-instance, specs). So g6-standard-2's memory 4096 is
// 3.814697265625 GiB and its disk 81920 is 81.92 GB.
type linodeType struct {
	ID                 string        `json:"id"`
	Label              string        `json:"label"`
	Class              string        `json:"class"`
	Price              price         `json:"price"`
	RegionPrices       []regionPrice `json:"region_prices"`
	Memory             int64         `json:"memory"`
	Disk               int64         `json:"disk"`
	VCPUs              int64         `json:"vcpus"`
	GPUs               int32         `json:"gpus"`
	AcceleratedDevices int64         `json:"accelerated_devices"`
}

type availability struct {
	Region    string `json:"region"`
	Plan      string `json:"plan"`
	Available bool   `json:"available"`
}

// Collect emits one on-demand hourly record per plan and region where Linode lists the plan as available, and the
// COMPONENT records of Block Storage, network transfer and reserved IPv4 addresses (see components). Regional overrides in
// region_prices replace the base price; the monthly price becomes monthly_cap when it caps the bill.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	types, tErr := fetchAll[linodeType](ctx, c.client, "/linode/types")

	if tErr != nil {
		return nil, tErr
	}

	if len(types) < minTypes {
		return nil, collector.Fail(collector.ClassFormat)
	}

	avail, aErr := fetchAll[availability](ctx, c.client, "/regions/availability")

	if aErr != nil {
		return nil, aErr
	}

	res, oErr := offers(types, avail)

	if oErr != nil {
		return nil, oErr
	}

	add, aErr := fetchAddOns(ctx, c.client)

	if aErr != nil {
		return nil, aErr
	}

	parts, pErr := components(add)

	if pErr != nil {
		return nil, pErr
	}

	res.Offers = append(res.Offers, parts...)

	return res, nil
}

// offers builds the records of the available rows of avail. It fails with format_changed when the listing is implausibly
// small, when more than maxUnknownPlans available rows name a plan that types does not list, or when fewer than
// minGPUCoverage of the available GPU plans resolve (a label that names no GPU gpuModel recognizes leaves its plan out).
func offers(types []linodeType, avail []availability) (*collector.Result, error) {
	if len(avail) < minRows {
		return nil, collector.Fail(collector.ClassFormat)
	}

	byPlan := make(map[string]linodeType, len(types))

	for _, t := range types {
		byPlan[t.ID] = t
	}

	out := make([]*model.CloudOffer, 0, len(avail))
	regions := map[string]bool{}
	gpuPlans, gpuResolved := map[string]bool{}, map[string]bool{}
	available, unknown := 0, 0

	for _, a := range avail {
		if !a.Available {
			continue
		}

		available++
		regions[a.Region] = true
		t, ok := byPlan[a.Plan]

		if !ok {
			unknown++

			continue
		}

		if t.GPUs > 0 {
			gpuPlans[t.ID] = true
		}

		o, oErr := offer(t, a.Region)

		if oErr != nil {
			return nil, oErr
		}

		if o == nil {
			continue
		}

		out = append(out, o)

		if t.GPUs > 0 {
			gpuResolved[t.ID] = true
		}
	}

	if available < minAvailable || len(regions) < minRegions || unknown > maxUnknownPlans || float64(len(gpuResolved)) < minGPUCoverage*float64(len(gpuPlans)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: out}, nil
}

func fetchAll[T any](ctx context.Context, client *collector.HTTPClient, path string) ([]T, error) {
	var out []T

	for n := 1; n <= maxPages; n++ {
		var p page[T]

		q := url.Values{"page": {strconv.Itoa(n)}, "page_size": {strconv.Itoa(pageSize)}}

		if err := client.GetJSON(ctx, baseURL+path+"?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}

		out = append(out, p.Data...)

		if p.Page >= p.Pages || client.PageCapReached(n) {
			return out, nil
		}
	}

	return nil, collector.Fail(collector.ClassParse)
}

// offer returns nil when the plan has no price in region, or is a GPU plan whose label names no GPU gpuModel recognizes.
func offer(t linodeType, region string) (*model.CloudOffer, error) {
	pr, pErr := toPrice(regional(t.Price, t.RegionPrices, region))

	if pErr != nil || pr == nil {
		return nil, pErr
	}

	o := &model.CloudOffer{
		Id:        provider + ":" + region + ":" + t.ID + ":on_demand",
		Provider:  provider,
		Region:    region,
		Sku:       t.ID,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: &model.Resources{Vcpu: float64(t.VCPUs), MemoryGib: collector.MB.GiB(float64(t.Memory)), StorageGb: collector.MB.GB(float64(t.Disk))},
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     map[string]string{"plan_class": t.Class},
		Source:    ID,
	}

	if t.GPUs > 0 {
		name := collector.GPUModel(gpuModel.FindString(t.Label))

		if name == "" {
			return nil, nil
		}

		g, known := gpus[name]

		if known {
			name = g.model
		}

		o.Class = model.ResourceClass_RESOURCE_CLASS_GPU
		o.Resources.Gpu = &model.Gpu{Model: name, Count: t.GPUs, VramGb: collector.GB.GB(g.vram)}
	}

	if t.AcceleratedDevices > 0 {
		o.Attrs["accelerated_devices"] = strconv.FormatInt(t.AcceleratedDevices, 10)
	}

	return o, nil
}

// regional returns the price of region: its region_prices override, else base.
func regional(base price, overrides []regionPrice, region string) price {
	for _, rp := range overrides {
		if rp.ID == region {
			return rp.price
		}
	}

	return base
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
