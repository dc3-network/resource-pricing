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

package digitalocean

import (
	"encoding/json"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// The pricing pages are Next.js pages whose data is a React Server Components payload, pushed in string chunks by inline
// scripts: self.__next_f.push([1,"..."]). Concatenated, the chunks hold the pricing component's props as JSON. The droplets
// page passes {"data":{"basic":{"regular":[size, ...], "premiumIntel":[...], ...}, ..., "v5":[size, ...]}}, a category
// holding either sizes or its CPU options' sizes, and the GPU droplets page {"data":{"plans":[size, ...], ...}}.
const (
	dataProp = `{"data":`
	gpuPlans = "plans"
	// rscChunk is the type of a payload string chunk; other pushes bootstrap the page.
	rscChunk = 1
	// capHours separates a monthly cap from a monthly estimate. Classic droplets bill by the hour up to 672 hours (four
	// weeks), so their monthly price caps the month; v5 and GPU droplets bill every hour, and their monthly price is 744
	// hours (31 days). A monthly price below capHours hourly charges is a cap.
	capHours = 700
)

var push = regexp.MustCompile(`(?s)self\.__next_f\.push\((\[.*?\])\)\s*</script>`)

// size is one droplet size as the pricing pages list it. Memory, disk and GPU memory are GiB.
type size struct {
	Slug        string      `json:"slug"`
	Memory      json.Number `json:"memory"`
	CPUs        json.Number `json:"cpus"`
	Disk        disk        `json:"disk"`
	GPU         *gpuSpec    `json:"gpu"`
	Description string      `json:"description"`
	// API marks a size the page leaves out of its tables: it is sold through the API only.
	API   bool      `json:"api"`
	Price pagePrice `json:"price"`
}

type disk struct {
	Boot json.Number `json:"boot"`
}

// gpuSpec is a size's GPUs: variant is the count (absent for one) and memory the VRAM of all of them.
type gpuSpec struct {
	Variant json.Number `json:"variant"`
	Memory  json.Number `json:"memory"`
}

type pagePrice struct {
	Hourly        json.Number `json:"hourly"`
	Monthly       json.Number `json:"monthly"`
	TransferQuota json.Number `json:"transferQuota"`
}

// plan is a listed size and where it is listed: its category (gpuClass for GPU droplets) and CPU option, if any.
type plan struct {
	size
	category  string
	cpuOption string
}

// payload returns the concatenated payload chunks of a pricing page.
func payload(page []byte) (string, error) {
	var b strings.Builder

	for _, m := range push.FindAllSubmatch(page, -1) {
		var chunk []any

		if err := json.Unmarshal(m[1], &chunk); err != nil {
			return "", collector.Fail(collector.ClassDecode)
		}

		if len(chunk) != 2 || chunk[0] != float64(rscChunk) {
			continue
		}

		if s, ok := chunk[1].(string); ok {
			b.WriteString(s)
		}
	}

	return b.String(), nil
}

// pageData returns the first data prop of the payload that holds every key, failing with format_changed when none does.
func pageData(p string, keys ...string) (map[string]json.RawMessage, error) {
	for i := strings.Index(p, dataProp); i >= 0; {
		var props struct {
			Data map[string]json.RawMessage `json:"data"`
		}

		if err := json.NewDecoder(strings.NewReader(p[i:])).Decode(&props); err == nil && hasKeys(props.Data, keys) {
			return props.Data, nil
		}

		next := strings.Index(p[i+1:], dataProp)

		if next < 0 {
			break
		}

		i += 1 + next
	}

	return nil, collector.Fail(collector.ClassFormat)
}

func hasKeys(m map[string]json.RawMessage, keys []string) bool {
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}

	return len(keys) > 0
}

// dropletPlans returns the sizes of the droplets page in category and CPU option order.
func dropletPlans(page []byte) ([]plan, error) {
	p, pErr := payload(page)

	if pErr != nil {
		return nil, pErr
	}

	keys := slices.Sorted(maps.Keys(categories))
	data, dErr := pageData(p, keys...)

	if dErr != nil {
		return nil, dErr
	}

	var out []plan

	for _, category := range keys {
		var sizes []size

		if err := json.Unmarshal(data[category], &sizes); err == nil {
			out = appendPlans(out, sizes, category, "")

			continue
		}

		var options map[string][]size

		if err := json.Unmarshal(data[category], &options); err != nil {
			return nil, collector.Fail(collector.ClassFormat)
		}

		for _, option := range slices.Sorted(maps.Keys(options)) {
			out = appendPlans(out, options[option], category, option)
		}
	}

	return out, nil
}

// gpuDropletPlans returns the on-demand sizes of the GPU droplets page. Its spot and commitment lists carry no vCPUs or
// memory, so they are not read.
func gpuDropletPlans(page []byte) ([]plan, error) {
	p, pErr := payload(page)

	if pErr != nil {
		return nil, pErr
	}

	data, dErr := pageData(p, gpuPlans)

	if dErr != nil {
		return nil, dErr
	}

	var sizes []size

	if err := json.Unmarshal(data[gpuPlans], &sizes); err != nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return appendPlans(nil, sizes, gpuClass, ""), nil
}

func appendPlans(out []plan, sizes []size, category string, option string) []plan {
	for _, s := range sizes {
		out = append(out, plan{size: s, category: category, cpuOption: option})
	}

	return out
}

// trimPage keeps a pricing page's payload scripts, in the shape payload reads.
func trimPage(page []byte) []byte {
	var b strings.Builder

	b.WriteString("<!doctype html><html><body>\n")

	for _, m := range push.FindAllSubmatch(page, -1) {
		b.WriteString("<script>self.__next_f.push(" + string(m[1]) + ")</script>\n")
	}

	b.WriteString("</body></html>\n")

	return []byte(b.String())
}

// pageOffer converts a plan into an offer without a region, in the shape the pricing pages state it: the hourly price, with
// the monthly price as its cap when it is one (see capHours). It returns nil for a size outside the dataset: no usable slug,
// vCPUs, memory or hourly price, or a GPU size without a GPU model and count.
func pageOffer(p plan) (*model.CloudOffer, error) {
	vcpu, memory, storage := number(p.CPUs.String()), number(p.Memory.String()), number(p.Disk.Boot.String())

	if !slugPattern.MatchString(p.Slug) || vcpu <= 0 || memory <= 0 || p.Price.Hourly == "" {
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
		Attrs:     map[string]string{"plan_category": p.category, attrPriceSource: fromPage, collector.AttrPriceScope: collector.Global},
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

	g := pageGPU(p)

	if g == nil {
		return nil, nil
	}

	o.Class = model.ResourceClass_RESOURCE_CLASS_GPU
	o.Resources.Gpu = g

	return o, nil
}

// pageGPU returns the GPUs of a GPU size, or nil when the model or a whole count is unknown. The model is spelled as the
// description has it; build renames it as the availability table spells it.
func pageGPU(p plan) *model.Gpu {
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
func toPrice(p pagePrice) (*model.Price, error) {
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
