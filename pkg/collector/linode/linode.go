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

// Package linode collects Linode (Akamai Cloud) compute plan list prices from the public, unauthenticated API v4.
package linode

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID       = "linode"
	provider = "linode"
	baseURL  = "https://api.linode.com/v4"
	pageSize = 500
	currency = "USD"
	gib      = 1024
	maxPages = 100
)

var gpuModel = regexp.MustCompile(`RTX\s?[0-9]+(?:\s?Ada)?`)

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

// Collect emits one on-demand hourly record per plan and region where Linode lists the plan as available.
// Regional overrides in region_prices replace the base price; the monthly price becomes monthly_cap.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	types, tErr := fetchAll[linodeType](ctx, c.client, "/linode/types")

	if tErr != nil {
		return nil, tErr
	}

	avail, aErr := fetchAll[availability](ctx, c.client, "/regions/availability")

	if aErr != nil {
		return nil, aErr
	}

	byPlan := make(map[string]linodeType, len(types))

	for _, t := range types {
		byPlan[t.ID] = t
	}

	offers := make([]*model.CloudOffer, 0, len(avail))

	for _, a := range avail {
		t, ok := byPlan[a.Plan]

		if !a.Available || !ok {
			continue
		}

		o, oErr := offer(t, a.Region)

		if oErr != nil {
			return nil, oErr
		}

		if o != nil {
			offers = append(offers, o)
		}
	}

	return &collector.Result{Offers: offers}, nil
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

func offer(t linodeType, region string) (*model.CloudOffer, error) {
	p := t.Price

	for _, rp := range t.RegionPrices {
		if rp.ID == region {
			p = rp.price
		}
	}

	pr, pErr := toPrice(p)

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
		Resources: &model.Resources{Vcpu: float64(t.VCPUs), MemoryGib: float64(t.Memory) / gib, StorageGib: float64(t.Disk) / gib},
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     map[string]string{"plan_class": t.Class},
		Source:    ID,
	}

	if t.GPUs > 0 {
		o.Class = model.ResourceClass_RESOURCE_CLASS_GPU
		o.Resources.Gpu = &model.Gpu{Model: gpuModel.FindString(t.Label), Count: t.GPUs}
	}

	if t.AcceleratedDevices > 0 {
		o.Attrs["accelerated_devices"] = strconv.FormatInt(t.AcceleratedDevices, 10)
	}

	return o, nil
}

// toPrice returns nil when the plan has no price in the region.
func toPrice(p price) (*model.Price, error) {
	hourly, hErr := amount(p.Hourly)
	monthly, mErr := amount(p.Monthly)

	switch {
	case hErr != nil || mErr != nil:
		return nil, collector.Fail(collector.ClassParse)
	case hourly != "":
		return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: hourly, MonthlyCap: monthly}, nil
	case monthly != "":
		return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_MONTH, Currency: currency, Amount: monthly}, nil
	}

	return nil, nil
}

func amount(n *json.Number) (string, error) {
	if n == nil {
		return "", nil
	}

	return decimal.Normalize(n.String())
}
