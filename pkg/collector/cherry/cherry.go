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

// Package cherry collects Cherry Servers virtual and bare metal plan list prices from the public, unauthenticated GET /v1/plans,
// and block storage, egress and floating IP components from Cherry Servers' web pages and product docs (see components).
package cherry

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const (
	// ID is the source registry id.
	ID       = "cherry"
	provider = "cherry"
	// plansURL lists every plan with its specs, prices and regions in one response (no pagination needed: limit defaults to
	// 0, all). currency is EUR, the API's default and the currency Cherry Servers prices in; its USD prices are the EUR prices
	// converted (1.07 times, measured 2026-12-17).
	plansURL = "https://api.cherryservers.com/v1/plans?currency=EUR"
	currency = "EUR"
	// hourly is the pricing unit of the on-demand price. "Spot hourly" and the fixed terms (Monthly, Quarterly,
	// Semiannually, Annually), which are paid in advance, are left out.
	hourly    = "Hourly"
	baremetal = "baremetal"
)

// Sanity floors that catch a change of upstream format: today the API lists 82 plans (48 bare metal, 34 virtual), all of
// which resolve, sold in 7 regions as 288 offers.
const (
	minPlans     = 50
	minBaremetal = 25
	minVirtual   = 20
	minOffers    = 200
	minRegions   = 5
	minCoverage  = 0.9
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Cherry Servers.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Cherry Servers collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// plan is one entry of GET /v1/plans. type is "baremetal" or a virtual plan family (vps, vds, storage-vps, arm-vds, ...).
type plan struct {
	Slug     string    `json:"slug"`
	Type     string    `json:"type"`
	Category string    `json:"category"`
	Specs    specs     `json:"specs"`
	Pricing  []pricing `json:"pricing"`
	Regions  []region  `json:"available_regions"`
}

// specs are a plan's resources. gpus is in the API schema but no plan states it today, so its shape is unknown and a plan
// that has it is left out rather than published without its GPU.
type specs struct {
	CPUs    cpus            `json:"cpus"`
	Memory  size            `json:"memory"`
	Storage []size          `json:"storage"`
	GPUs    json.RawMessage `json:"gpus"`
}

// cpus describes the processors: count sockets of name with cores and threads in total.
type cpus struct {
	Name    string  `json:"name"`
	Cores   int64   `json:"cores"`
	Threads float64 `json:"threads"`
}

// size is a memory total (total) or a group of count disks of size each, in unit ("GB", "TB").
type size struct {
	Count float64 `json:"count"`
	Total float64 `json:"total"`
	Size  float64 `json:"size"`
	Unit  string  `json:"unit"`
}

type pricing struct {
	Unit     string      `json:"unit"`
	Price    json.Number `json:"price"`
	Currency string      `json:"currency"`
	Taxed    bool        `json:"taxed"`
}

// region is a region the plan is sold in, with its location ("Japan, Tokyo"); its stock (stock_qty) changes by the hour and
// is not recorded.
type region struct {
	Slug     string `json:"slug"`
	Location string `json:"location"`
}

// Collect emits one on-demand record per plan and region it lists, and the block storage, egress and floating IP components
// (see components) in the regions the plans list.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	var plans []plan

	if err := c.client.GetJSON(ctx, plansURL, nil, &plans); err != nil {
		return nil, err
	}

	res, oErr := offers(plans)

	if oErr != nil {
		return nil, oErr
	}

	pages := map[string][]byte{}

	for _, u := range componentURLs {
		page, gErr := c.client.GetBytes(ctx, u, nil, maxPageBytes)

		if gErr != nil {
			return nil, gErr
		}

		pages[u] = page
	}

	extra, cErr := components(pages, regionsOf(plans))

	if cErr != nil {
		return nil, cErr
	}

	res.Offers = append(res.Offers, extra...)

	return res, nil
}

// offers builds the records of plans and fails with format_changed when too few plans, regions or records resolve.
func offers(plans []plan) (*collector.Result, error) {
	out := make([]*model.CloudOffer, 0, len(plans)*4)
	metal, resolved := 0, 0
	regions := map[string]bool{}

	for _, p := range plans {
		if p.Type == baremetal {
			metal++
		}

		o, oErr := planOffers(p)

		if oErr != nil {
			return nil, oErr
		}

		if len(o) > 0 {
			resolved++
		}

		for _, r := range o {
			regions[r.GetRegion()] = true
		}

		out = append(out, o...)
	}

	if len(plans) < minPlans || metal < minBaremetal || len(plans)-metal < minVirtual || len(regions) < minRegions || len(out) < minOffers || float64(resolved) < minCoverage*float64(len(plans)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: out}, nil
}

// planOffers returns the records of p, one per region, or none when it has no untaxed hourly EUR price, lacks the
// resources a record needs or states a GPU.
func planOffers(p plan) ([]*model.CloudOffer, error) {
	pr, pErr := toPrice(p.Pricing)

	if pErr != nil || pr == nil {
		return nil, pErr
	}

	res, class := resources(p)

	if res == nil {
		return nil, nil
	}

	out := make([]*model.CloudOffer, 0, len(p.Regions))

	for _, r := range p.Regions {
		code := strings.ToLower(r.Slug)

		if code == "" {
			continue
		}

		o := &model.CloudOffer{
			Id:        provider + ":" + code + ":" + p.Slug + ":on_demand",
			Provider:  provider,
			Region:    code,
			Sku:       p.Slug,
			Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
			Class:     class,
			Resources: proto.CloneOf(res),
			Pricing:   &model.CloudOffer_Price{Price: proto.CloneOf(pr)},
			Attrs:     map[string]string{"plan_type": p.Type, "category": p.Category},
			Source:    ID,
		}

		// A virtual plan's cpus.name is its host CPU ("2 x Intel Gold 6230R"); only a bare metal plan's is the server's.
		if class == model.ResourceClass_RESOURCE_CLASS_BAREMETAL {
			o.Attrs["cpu_model"] = p.Specs.CPUs.Name
			o.Attrs["cpu_cores"] = strconv.FormatInt(p.Specs.CPUs.Cores, 10)
		}

		out = append(out, o)
	}

	return out, nil
}

// resources returns nil when the plan's family is unknown, it lacks vCPUs or memory, a size has a unit that does not parse,
// or it states a GPU. vCPUs are cpus.threads: a bare metal plan's hardware threads, and a virtual plan's vCores, which Cherry
// Servers allocates as "logical core pairs from the same physical core" (cores counts the pairs: Cloud VDS "G1-4-16gb" has
// 2 cores, 4 threads, and the VDS documentation's tiers start "at 4" vCores). Memory and disks are taken in the unit each
// states ("unit": "GB" or "TB"): 16 GB of memory is 14.901161193847656 GiB.
func resources(p plan) (*model.Resources, model.ResourceClass) {
	class, ok := resourceClass(p.Type)

	if !ok || hasGPU(p.Specs.GPUs) {
		return nil, class
	}

	// A memory unit that does not parse is the zero Unit, so the memory is 0 and the plan is left out.
	mem, _ := collector.ParseUnit(p.Specs.Memory.Unit)
	res := &model.Resources{Vcpu: p.Specs.CPUs.Threads, MemoryGib: mem.GiB(p.Specs.Memory.Total)}

	if res.GetVcpu() <= 0 || res.GetMemoryGib() <= 0 {
		return nil, class
	}

	for _, d := range p.Specs.Storage {
		u, uOK := collector.ParseUnit(d.Unit)

		if !uOK {
			return nil, class
		}

		res.StorageGb += u.GB(d.Size * max(d.Count, 1))
	}

	return res, class
}

// resourceClass maps a plan type to its class: bare metal, or a virtual family named *vps or *vds. Any other type is new and
// unknown, and its plans are left out.
func resourceClass(planType string) (model.ResourceClass, bool) {
	switch {
	case planType == baremetal:
		return model.ResourceClass_RESOURCE_CLASS_BAREMETAL, true
	case strings.HasSuffix(planType, "vps") || strings.HasSuffix(planType, "vds"):
		return model.ResourceClass_RESOURCE_CLASS_VM, true
	}

	return model.ResourceClass_RESOURCE_CLASS_VM, false
}

// hasGPU reports whether a plan's gpus spec is set to anything but null or empty.
func hasGPU(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))

	return s != "" && s != "null" && s != "{}" && s != "[]"
}

// toPrice returns the plan's on-demand hourly price, or nil when it has no positive hourly price in EUR excluding tax. The
// Monthly price is not a monthly_cap: it is a fixed term paid in advance ("Fixed-Term (Monthly & Annual)... You pay in
// advance for a given period", https://www.cherryservers.com/blog/cherry-servers-billing), and hourly billing documents no
// cap. It fails with parse_error on an amount that is not a decimal.
func toPrice(prices []pricing) (*model.Price, error) {
	for _, p := range prices {
		if p.Unit == hourly && p.Currency == currency && !p.Taxed {
			return collector.OnDemandPrice(p.Price.String(), "", currency)
		}
	}

	return nil, nil
}
