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
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
)

// The Product Catalog API (public preview) lists what DigitalOcean sells as SKUs in a tree of product groups. Searching a
// group returns the SKUs of the group and its children, sorted by SKU, a page at a time:
// {"skus":[sku, ...], "total_count":n, "next_page_token":"..."}, the token left out on the last page.
const (
	apiBase = "https://api.digitalocean.com/v2/catalog/product-groups/"
	// dropletsGroup holds the CPU Droplet plans, plus SKUs that are not sizes (Public IPv4, Custom Images).
	dropletsGroup = "droplets"
	// gpuGroup holds the on-demand GPU Droplet sizes; its sibling gpu-droplet-spot holds the spot ones.
	gpuGroup = "gpu-droplet-standard"
	pageSize = 100
	// maxPages is a safety limit far above today's 3 pages of droplets.
	maxPages = 50
	// perSecond is the only price unit of a size today; gib the unit of its memory, disk and GPU memory.
	perSecond = "ITEM_PER_SECOND"
	gib       = "GIB"
)

// Catalog attribute names.
const (
	attrSlug     = "size_slug"
	attrVCPU     = "vcpu"
	attrMemory   = "memory_gb"
	attrDisk     = "disk_gb"
	attrCPUType  = "cpu_type"
	attrFamily   = "plan_family"
	attrGPUCount = "gpu_count"
	attrGPUModel = "gpu_model"
	attrGPUVRAM  = "gpu_vram_gb"
)

// Plan categories, as the dataset's plan_category attribute spells them, and CPU options, as cpu_option does.
const (
	basic        = "basic"
	v5           = "v5"
	gpuClass     = "gpu"
	regular      = "regular"
	premiumIntel = "premiumIntel"
	premiumAMD   = "premiumAMD"
)

// dropletGroups are the groups under droplets that hold sizes. A size in any other group fails the source with
// format_changed rather than being placed by guesswork.
var dropletGroups = map[string]bool{"droplet-basic": true, "droplet-general-purpose": true, "droplet-cpu-optimized": true, "droplet-memory-optimized": true, "droplet-storage-optimized": true, "droplet-dedicated-amd": true}

// families maps the plan_family of a dedicated-CPU size to its category. Shared-CPU sizes are basic whatever their family.
var families = map[string]string{"General Purpose": "generalPurpose", "CPU Optimized": "cpuOptimized", "Memory Optimized": "memoryOptimized", "Storage Optimized": "storageOptimized"}

// options maps the CPU option a bundled plan's display name states, after its CPU type, to cpu_option.
var options = map[string]string{"Regular": regular, "Premium Intel": premiumIntel, "Premium AMD": premiumAMD}

var (
	// bundled is the display name of a bundled plan: "Dedicated Premium Intel CPU Optimized Droplets - 4VCPU 8GB RAM 50GB".
	bundled = regexp.MustCompile(`^(Shared|Dedicated) (Regular|Premium Intel|Premium AMD) `)
	// v5Name marks a v5 configuration: "General Purpose v5 Droplets - 2VCPU 4GB RAM 30GB", "Shared v5 Droplets - ...".
	v5Name = regexp.MustCompile(`\bv5\b`)
	// gpuVendor is the vendor prefix of a gpu_model value such as nvidia_h100.
	gpuVendor = regexp.MustCompile(`^(nvidia|amd)_`)
	nonAlnum  = regexp.MustCompile(`[^a-z0-9]+`)
)

type skuPage struct {
	SKUs          []sku  `json:"skus"`
	TotalCount    int    `json:"total_count"`
	NextPageToken string `json:"next_page_token"`
}

type sku struct {
	SKU         string      `json:"sku"`
	DisplayName string      `json:"display_name"`
	Group       group       `json:"group"`
	Attributes  []attribute `json:"attributes"`
	Prices      []price     `json:"prices"`
	Allowances  []allowance `json:"allowances"`
}

type group struct {
	ID string `json:"id"`
}

type attribute struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Unit  string `json:"unit"`
}

// price is one way a SKU is charged. rate is the rate charged now, rounded to 12 decimal places; list_rate, when present,
// is the list rate unrounded, which the products endpoint documents as its rate. monthly_cap is the most charged in a month.
type price struct {
	Currency   string `json:"currency"`
	Unit       string `json:"unit"`
	Rate       string `json:"rate"`
	ListRate   string `json:"list_rate"`
	MonthlyCap string `json:"monthly_cap"`
}

type allowance struct {
	Quantity string `json:"quantity"`
	Unit     string `json:"unit"`
}

// fetchGroup returns every SKU of a group and its children, failing with format_changed when a complete listing does not
// hold total_count SKUs.
func (c *Collector) fetchGroup(ctx context.Context, id string) ([]sku, error) {
	var out []sku

	token := ""

	for n := 1; n <= maxPages; n++ {
		var p skuPage

		q := url.Values{"page_size": {strconv.Itoa(pageSize)}}

		if token != "" {
			q.Set("page_token", token)
		}

		if err := c.client.GetJSON(ctx, apiBase+url.PathEscape(id)+"/skus?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}

		out = append(out, p.SKUs...)
		token = p.NextPageToken

		if token == "" && len(out) != p.TotalCount {
			return nil, collector.Fail(collector.ClassFormat)
		}

		if token == "" || c.client.PageCapReached(n) {
			return out, nil
		}
	}

	return nil, collector.Fail(collector.ClassParse)
}

// attrs returns a SKU's attributes by name. A repeated name keeps the first.
func (s sku) attrs() map[string]attribute {
	out := make(map[string]attribute, len(s.Attributes))

	for _, a := range s.Attributes {
		if _, seen := out[a.Name]; !seen {
			out[a.Name] = a
		}
	}

	return out
}

// isSize reports whether a SKU describes a size rather than an add-on such as Public IPv4.
func isSize(a map[string]attribute) bool {
	for _, name := range []string{attrSlug, attrVCPU, attrMemory, attrDisk} {
		if _, ok := a[name]; ok {
			return true
		}
	}

	return false
}

// quantity returns a required positive attribute, which must carry unit (empty for none), failing with format_changed
// when it is missing, of another unit or not a positive number.
func quantity(a map[string]attribute, name string, unit string) (float64, error) {
	v, ok := a[name]

	if !ok || v.Unit != unit {
		return 0, collector.Fail(collector.ClassFormat)
	}

	f, pErr := strconv.ParseFloat(v.Value, 64)

	if pErr != nil || f <= 0 {
		return 0, collector.Fail(collector.ClassFormat)
	}

	return f, nil
}

// textAttr returns a required text attribute, failing with format_changed when it is missing or empty.
func textAttr(a map[string]attribute, name string) (string, error) {
	v := strings.TrimSpace(a[name].Value)

	if v == "" {
		return "", collector.Fail(collector.ClassFormat)
	}

	return v, nil
}

// classify returns a droplet size's category and CPU option. v5 configurations have no CPU option; a bundled plan's
// option is in its display name, whose CPU type must agree with cpu_type. Anything else fails with format_changed.
func classify(s sku, a map[string]attribute) (string, string, error) {
	cpuType, cErr := textAttr(a, attrCPUType)

	if cErr != nil {
		return "", "", cErr
	}

	family, fErr := textAttr(a, attrFamily)

	if fErr != nil {
		return "", "", fErr
	}

	if v5Name.MatchString(s.DisplayName) {
		return v5, "", nil
	}

	m := bundled.FindStringSubmatch(s.DisplayName)

	if m == nil || m[1] != cpuType {
		return "", "", collector.Fail(collector.ClassFormat)
	}

	if cpuType == "Shared" {
		return basic, options[m[2]], nil
	}

	category, ok := families[family]

	if !ok {
		return "", "", collector.Fail(collector.ClassFormat)
	}

	return category, options[m[2]], nil
}

// listPrice returns a size's only price as its list rate and monthly cap, normalized, or empty strings for a price that is
// not positive. A SKU charged more than one way, per another unit or in another currency fails with format_changed.
func listPrice(s sku) (string, string, error) {
	if len(s.Prices) != 1 {
		return "", "", collector.Fail(collector.ClassFormat)
	}

	p := s.Prices[0]

	if p.Unit != perSecond || p.Currency != currency {
		return "", "", collector.Fail(collector.ClassFormat)
	}

	listed := p.ListRate

	if listed == "" {
		listed = p.Rate
	}

	amount, aErr := decimal.Normalize(listed)

	if aErr != nil {
		return "", "", collector.Fail(collector.ClassParse)
	}

	if !decimal.Positive(amount) || p.MonthlyCap == "" {
		return amount, "", nil
	}

	monthlyCap, mErr := decimal.Normalize(p.MonthlyCap)

	if mErr != nil {
		return "", "", collector.Fail(collector.ClassParse)
	}

	if !decimal.Positive(monthlyCap) {
		return amount, "", nil
	}

	return amount, monthlyCap, nil
}

// transfer returns the free outbound transfer a size includes, in GiB, or "" when it does not state exactly one in GiB.
func transfer(s sku) string {
	if len(s.Allowances) != 1 || s.Allowances[0].Unit != gib {
		return ""
	}

	q, nErr := decimal.Normalize(s.Allowances[0].Quantity)

	if nErr != nil || !decimal.Positive(q) {
		return ""
	}

	return q
}

// gpuKey reduces a GPU model to the key the availability table and the catalog share: "nvidia_rtx4000_ada" and
// "RTX 4000 Ada" are both "rtx4000ada".
func gpuKey(s string) string {
	return nonAlnum.ReplaceAllString(gpuVendor.ReplaceAllString(strings.ToLower(s), ""), "")
}
