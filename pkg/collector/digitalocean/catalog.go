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
	"math/big"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// The Product Catalog API (public preview) lists what DigitalOcean sells as SKUs in a tree of product groups. Searching a
// group returns the SKUs of the group and its children, sorted by SKU, a page at a time:
// {"skus":[sku, ...], "total_count":n, "next_page_token":"..."}, the token left out on the last page. The docs make
// total_count required and page_size 1 to 100.
const (
	apiBase = "https://api.digitalocean.com/v2/catalog/product-groups/"
	// dropletsGroup holds the CPU Droplet plans, plus SKUs that are not sizes (Public IPv4).
	dropletsGroup = "droplets"
	// gpuGroup holds the on-demand GPU Droplet sizes; its sibling gpu-droplet-spot holds the spot ones.
	gpuGroup = "gpu-droplet-standard"
	pageSize = 100
	// maxPages is a safety limit far above today's 3 pages of droplets.
	maxPages = 50
	// perSecond is the only price unit of a size today; gib the unit of its memory, disk and GPU memory: the catalog states
	// disk_gb and gpu_vram_gb in "GIB" despite their names, so they are converted from GiB to GB.
	perSecond = "ITEM_PER_SECOND"
	gib       = "GIB"
	// billedHours is the month of a size billed every hour (GPU, v5): 744 hours (31 days). Each of today's GPU sizes has a
	// monthly_cap of exactly 744 times its pricing page's hourly price.
	billedHours = 744
	// secondsPerHour converts a rate per second to one per hour.
	secondsPerHour = 3600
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

// Plan categories, as the dataset's plan_category attribute spells them, CPU options, as cpu_option does, and CPU types, as
// cpu_type does.
const (
	basic        = "basic"
	v5           = "v5"
	gpuClass     = "gpu"
	regular      = "regular"
	premiumIntel = "premiumIntel"
	premiumAMD   = "premiumAMD"
	shared       = "shared"
	dedicated    = "dedicated"
)

// dropletGroups are the groups under droplets that hold sizes: since 2026-12 one per CPU type, plus one for the v5
// configurations (until then one per plan category, plus droplet-dedicated-amd for the dedicated v5 ones). A size in any
// other group fails the source with format_changed rather than being placed by guesswork. A size's category comes from its
// name and plan_family, not its group: the old groups misfiled some sizes (c-32-intel was in droplet-basic).
var dropletGroups = map[string]bool{"droplet-shared": true, "droplet-dedicated": true, "droplet-v5": true}

// families maps the plan_family of a dedicated-CPU size to its category. Shared-CPU sizes are basic whatever their family.
var families = map[string]string{"General Purpose": "generalPurpose", "CPU Optimized": "cpuOptimized", "Memory Optimized": "memoryOptimized", "Storage Optimized": "storageOptimized"}

// options maps the CPU option a bundled plan's display name states, after its CPU type, to cpu_option.
var options = map[string]string{"Regular": regular, "Premium Intel": premiumIntel, "Premium AMD": premiumAMD}

// cpuTypes maps a size's cpu_type attribute to the dataset's cpu_type.
var cpuTypes = map[string]string{"Shared": shared, "Dedicated": dedicated}

var (
	// bundled is the display name of a bundled plan: "Dedicated Premium Intel CPU Optimized Droplets - 4VCPU 8GB RAM 50GB".
	bundled = regexp.MustCompile(`^(Shared|Dedicated) (Regular|Premium Intel|Premium AMD) `)
	// v5Name marks a v5 configuration: "General Purpose v5 Droplets - 2VCPU 4GB RAM 30GB", "Shared v5 Droplets - ...".
	v5Name = regexp.MustCompile(`\bv5\b`)
	// gpuVendor is the vendor prefix of a gpu_model value such as nvidia_h100.
	gpuVendor = regexp.MustCompile(`^(nvidia|amd)_`)
	nonAlnum  = regexp.MustCompile(`[^a-z0-9]+`)
	// plainDecimal is a rate as the catalog states it, without an exponent; its group is the fractional digits.
	plainDecimal = regexp.MustCompile(`^[0-9]+(?:\.([0-9]*))?$`)
)

// skuPage is a page of a search. total_count is a pointer so that a page without it fails rather than reads as an empty
// listing: page sizes above 100 have answered 200 with "skus":[] and "total_count":null (today they answer 400).
type skuPage struct {
	SKUs          []sku  `json:"skus"`
	TotalCount    *int   `json:"total_count"`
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

// price is one way a SKU is charged. The docs define rate, the price per unit, and monthly_cap, the most charged in a month,
// left out when there is no cap; they do not mention list_rate. Droplet sizes state their rate to 16 places
// (0.0000024801587302 for 6 / 672 / 3600); until 2026-12 they stated that figure as list_rate and a rate rounded to 12
// places (0.000002480159), so list_rate is preferred when present. GPU sizes state their rate to 12 places (0.000211111111
// for 0.76 / 3600); see hourlyPrice.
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

// fetchGroup returns every SKU of a group and its children, failing with format_changed when a page lacks total_count or a
// complete listing does not hold total_count SKUs, and with parse_error when the listing does not end within maxPages.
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

		if p.TotalCount == nil {
			return nil, collector.Fail(collector.ClassFormat)
		}

		out = append(out, p.SKUs...)
		token = p.NextPageToken

		if token == "" && len(out) != *p.TotalCount {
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

// classify returns a droplet size's category, CPU option and CPU type, as cpu_type spells it. v5 configurations have no CPU
// option; a bundled plan's option is in its display name, whose CPU type must agree with cpu_type. Anything else, including
// a cpu_type other than Shared or Dedicated, fails with format_changed.
func classify(s sku, a map[string]attribute) (string, string, string, error) {
	cpuType, cErr := textAttr(a, attrCPUType)

	if cErr != nil {
		return "", "", "", cErr
	}

	family, fErr := textAttr(a, attrFamily)

	if fErr != nil {
		return "", "", "", fErr
	}

	kind, known := cpuTypes[cpuType]

	if !known {
		return "", "", "", collector.Fail(collector.ClassFormat)
	}

	if v5Name.MatchString(s.DisplayName) {
		return v5, "", kind, nil
	}

	m := bundled.FindStringSubmatch(s.DisplayName)

	if m == nil || m[1] != cpuType {
		return "", "", "", collector.Fail(collector.ClassFormat)
	}

	if kind == shared {
		return basic, options[m[2]], kind, nil
	}

	category, ok := families[family]

	if !ok {
		return "", "", "", collector.Fail(collector.ClassFormat)
	}

	return category, options[m[2]], kind, nil
}

// listPrice returns a size's only price per hour: its list rate per second (list_rate, else rate) times 3600, exactly (a
// finite decimal times a whole number is a finite decimal with no more fractional digits), with its monthly cap only when
// the cap limits the bill (collector.IsMonthlyCap): droplets keep their 672-hour caps, while the 744-hour monthly_cap of a
// size billed every hour is no cap. The hourly figure keeps the catalog's precision, so it can differ in the last places
// from the pricing page's hourly price, which is rounded (s-1vcpu-512mb-10gb: 0.0000024801587302 * 3600 = 0.00892857142872
// against the page's 0.00893); the catalog is the primary source and is published. It returns nil for a rate that is not
// positive. A SKU charged more than one way, per another unit or in another currency fails with format_changed, an amount
// that is not a decimal with parse_error.
func listPrice(s sku) (*model.Price, error) {
	if len(s.Prices) != 1 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	p := s.Prices[0]

	if p.Unit != perSecond || p.Currency != currency {
		return nil, collector.Fail(collector.ClassFormat)
	}

	listed := p.ListRate

	if listed == "" {
		listed = p.Rate
	}

	rate, rErr := decimal.Parse(listed)

	if rErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	hourly, hErr := decimal.Format(rate.Mul(rate, big.NewRat(secondsPerHour, 1)), listed)

	if hErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	return collector.OnDemandPrice(hourly, p.MonthlyCap, currency)
}

// hourlyPrice returns the exact price per hour of a size whose catalog rate is rounded, or nil to keep the hourly price
// listPrice derives from that rate. A GPU size has a rate rounded to 12 places: 0.000211111111 a second is $0.7599999996
// an hour, where the pricing page lists $0.76. Its exact rate per second,
// monthly_cap / (744 * 3600), seldom terminates as a decimal (0.76 / 3600 = 0.000211111...); the exact hourly price,
// monthly_cap / 744, can. hourlyPrice returns that price per hour when it terminates, rounds half up to rate at the places
// rate is stated to, and equals page, the pricing page's hourly price of the size ("" when the page does not list it).
// 744 hourly charges are no monthly cap. A size with list_rate, or a droplet size, whose monthly_cap is 672 hourly charges,
// keeps listPrice's price.
func hourlyPrice(s sku, page string) *model.Price {
	if len(s.Prices) != 1 || s.Prices[0].ListRate != "" || s.Prices[0].MonthlyCap == "" {
		return nil
	}

	p := s.Prices[0]
	places := plainDecimal.FindStringSubmatch(p.Rate)
	rate, rErr := decimal.Parse(p.Rate)
	monthlyCap, mErr := decimal.Parse(p.MonthlyCap)

	if places == nil || rErr != nil || mErr != nil || monthlyCap.Sign() <= 0 {
		return nil
	}

	exact := new(big.Rat).Quo(monthlyCap, big.NewRat(billedHours, 1))
	exactRate := new(big.Rat).Quo(exact, big.NewRat(secondsPerHour, 1))
	hourly, hErr := decimal.Format(exact, p.MonthlyCap)

	if hErr != nil || !roundsTo(exactRate, rate, len(places[1])) || (page != "" && page != hourly) {
		return nil
	}

	// hourly is positive, so the price is per hour.
	pr, pErr := collector.OnDemandPrice(hourly, p.MonthlyCap, currency)

	if pErr != nil {
		return nil
	}

	return pr
}

// roundsTo reports whether a positive x, rounded half up to places fractional digits, is want.
func roundsTo(x *big.Rat, want *big.Rat, places int) bool {
	scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil))
	scaled := new(big.Rat).Mul(x, scale)
	// floor(scaled + 1/2) is (2 * num + den) / (2 * den), the denominator being positive.
	rounded := new(big.Int).Quo(new(big.Int).Add(new(big.Int).Lsh(scaled.Num(), 1), scaled.Denom()), new(big.Int).Lsh(scaled.Denom(), 1))

	return x.Sign() > 0 && new(big.Rat).SetInt(rounded).Cmp(new(big.Rat).Mul(want, scale)) == 0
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
