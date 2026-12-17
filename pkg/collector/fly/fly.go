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

// Package fly collects fly.io Machine prices from its Markdown pricing page, https://fly.io/pricing.md. fly.io has no price
// API: the page lists each CPU/RAM preset and the price of additional RAM for Ashburn (iad), and a multiplier per region
// that applies to both. Regions come from the fly.io region list, https://docs.fly.io/reference/regions.md.
package fly

import (
	"context"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID          = "fly"
	provider    = "fly"
	pricingURL  = "https://fly.io/pricing.md"
	regionsURL  = "https://docs.fly.io/reference/regions.md"
	currency    = "USD"
	maxDocBytes = 1 << 20
	// memorySku is the sku of the additional-RAM component, which fly.io prices per GB beyond the RAM of a preset.
	memorySku = "additional-ram"
	mib       = 1024
	usdPrices = "Prices in USD"
)

// Sanity floors that catch a change of upstream format: today the pricing page lists 14 presets and 17 region
// multipliers, and the region list 17 regions.
const (
	minPresets = 10
	minRegions = 12
)

// sampleTolerance bounds how far a regional sample price on the page may differ from the Ashburn price times the region's
// multiplier. Both are rounded (multipliers to three decimals, prices to cents), which today accounts for up to 0.4%.
var sampleTolerance = big.NewRat(1, 100)

var (
	// presetLabel is a preset cell such as "shared-cpu-1x · 256MB" or "performance-16x · 32GB".
	presetLabel = regexp.MustCompile(`^(([a-z]+)(?:-cpu)?-([0-9]+)x)\s*·\s*([0-9]+(?:\.[0-9]+)?)\s*([MmGg][Bb])$`)
	extraRAM    = regexp.MustCompile(`more RAM at \$([0-9][0-9,]*(?:\.[0-9]+)?) per GB per month`)
	baseRegion  = regexp.MustCompile(`Compute prices are for [^(]*\(([a-z0-9-]+)\)`)
	regionCode  = regexp.MustCompile(`^[a-z0-9-]+$`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for fly.io.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a fly.io collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// preset is one row of the Machines compute table: Ashburn prices of a named CPU/RAM preset.
type preset struct {
	sku       string
	cpuKind   string
	vcpu      float64
	memoryGiB float64
	hourly    *big.Rat
	monthly   *big.Rat
}

// pricing is what the pricing page says about Machines.
type pricing struct {
	presets []preset
	// ram is the Ashburn price of one additional GB of RAM per month.
	ram *big.Rat
	// multipliers maps a region code to its multiplier as written, e.g. "1.038".
	multipliers map[string]string
}

// Collect emits, for every region in the fly.io region list, one hourly record per preset and one per-GB-month record for
// additional RAM: the Ashburn price times the region's multiplier, as the pricing page defines regional prices. The page
// states both an hourly and a 30-day price per preset; machines bill by the second, so the hourly price is the one emitted.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	page, gErr := c.client.GetBytes(ctx, pricingURL, nil, maxDocBytes)

	if gErr != nil {
		return nil, gErr
	}

	p, pErr := parsePricing(string(page))

	if pErr != nil {
		return nil, pErr
	}

	list, lErr := c.client.GetBytes(ctx, regionsURL, nil, maxDocBytes)

	if lErr != nil {
		return nil, lErr
	}

	regions, rErr := parseRegions(string(list))

	if rErr != nil {
		return nil, rErr
	}

	offers, oErr := p.offers(regions)

	if oErr != nil {
		return nil, oErr
	}

	return &collector.Result{Offers: offers}, nil
}

// parsePricing reads the preset table, the additional-RAM price and the region multiplier table, and checks them against
// each other: the base region's multiplier is 1, and every regional sample price matches its preset times the multiplier.
// Prose is matched with its whitespace collapsed, so a sentence that the hard-wrapped Markdown reflows still matches.
func parsePricing(md string) (*pricing, error) {
	prose := strings.Join(strings.Fields(md), " ")
	ram := firstSubmatch(extraRAM, prose)
	base := firstSubmatch(baseRegion, prose)

	if !strings.Contains(prose, usdPrices) || ram == "" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	ramPrice, aErr := money(ram)

	if aErr != nil {
		return nil, aErr
	}

	p := &pricing{ram: ramPrice, multipliers: map[string]string{}}
	seen := map[string]bool{}
	var regionTable *table

	for _, t := range tables(md) {
		switch {
		case t.column("preset") == 0 && t.column("per hour") > 0 && t.column("per month") > 0:
			presets, sErr := parsePresets(t, seen)

			if sErr != nil {
				return nil, sErr
			}

			p.presets = append(p.presets, presets...)
		case t.column("code") >= 0 && t.column("multiplier") >= 0:
			regionTable = &t
		}
	}

	if len(p.presets) < minPresets || regionTable == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	if err := p.parseMultipliers(*regionTable); err != nil {
		return nil, err
	}

	// The base region must have multiplier 1; a page that no longer names one fails here too.
	if p.multipliers[base] != "1" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return p, nil
}

// parsePresets reads the preset rows of a compute table. Rows that are not presets, such as stopped Machine storage, are
// skipped. seen holds the skus of every compute table read so far: a preset listed twice fails with format_changed.
func parsePresets(t table, seen map[string]bool) ([]preset, error) {
	hour, month := t.column("per hour"), t.column("per month")
	var out []preset

	for _, row := range t.rows {
		pr, ok, lErr := parseLabel(cell(row, 0))

		if lErr != nil {
			return nil, lErr
		}

		if !ok {
			continue
		}

		if seen[pr.sku] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[pr.sku] = true
		hourly, hErr := money(cell(row, hour))
		monthly, mErr := money(cell(row, month))

		if hErr != nil || mErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		pr.hourly, pr.monthly = hourly, monthly
		out = append(out, pr)
	}

	return out, nil
}

// parseLabel reads a preset label such as "shared-cpu-1x · 256MB" into an unpriced preset whose sku names the fly.io size
// and its memory in MB, as fly.io sizes a Machine (--vm-size shared-cpu-1x --vm-memory 256): "shared-cpu-1x-256mb". It
// reports false for a label that is not a preset.
func parseLabel(label string) (preset, bool, error) {
	m := presetLabel.FindStringSubmatch(label)

	if m == nil {
		return preset{}, false, nil
	}

	vcpu, vErr := strconv.ParseFloat(m[3], 64)
	memory, rErr := decimal.Parse(m[4])

	if vErr != nil || rErr != nil || vcpu <= 0 || memory.Sign() <= 0 {
		return preset{}, false, collector.Fail(collector.ClassParse)
	}

	if strings.EqualFold(m[5], "GB") {
		memory.Mul(memory, big.NewRat(mib, 1))
	}

	if !memory.IsInt() {
		return preset{}, false, collector.Fail(collector.ClassParse)
	}

	gib, _ := new(big.Rat).Quo(memory, big.NewRat(mib, 1)).Float64()

	return preset{sku: m[1] + "-" + memory.Num().String() + "mb", cpuKind: m[2], vcpu: vcpu, memoryGiB: gib}, true, nil
}

// parseMultipliers reads the region table. A column headed by a preset label holds that preset's 30-day price in the
// region, which must agree with the preset's Ashburn price times the multiplier.
func (p *pricing) parseMultipliers(t table) error {
	code, mult := t.column("code"), t.column("multiplier")
	samples := map[int]*big.Rat{}

	for _, pr := range p.presets {
		for i, h := range t.header {
			if sample, ok, _ := parseLabel(h); ok && sample.sku == pr.sku {
				samples[i] = pr.monthly
			}
		}
	}

	for _, row := range t.rows {
		region := strings.ToLower(cell(row, code))
		multiplier, nErr := decimal.Normalize(cell(row, mult))

		if !regionCode.MatchString(region) || nErr != nil || !decimal.Positive(multiplier) {
			return collector.Fail(collector.ClassParse)
		}

		if _, dup := p.multipliers[region]; dup {
			return collector.Fail(collector.ClassFormat)
		}

		p.multipliers[region] = multiplier

		for i, monthly := range samples {
			shown, sErr := money(cell(row, i))

			if sErr != nil {
				return sErr
			}

			if !agrees(shown, times(monthly, multiplier)) {
				return collector.Fail(collector.ClassFormat)
			}
		}
	}

	if len(p.multipliers) < minRegions {
		return collector.Fail(collector.ClassFormat)
	}

	return nil
}

// parseRegions returns the region codes of the region list, in list order.
func parseRegions(md string) ([]string, error) {
	var out []string

	for _, t := range tables(md) {
		id := t.column("region id")

		if id != 0 {
			continue
		}

		for _, row := range t.rows {
			region := strings.ToLower(cell(row, id))

			if !regionCode.MatchString(region) {
				return nil, collector.Fail(collector.ClassParse)
			}

			out = append(out, region)
		}
	}

	if len(out) < minRegions {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// offers prices every preset and additional RAM in each region. A listed region without a multiplier fails the run rather
// than leaving the region out.
func (p *pricing) offers(regions []string) ([]*model.CloudOffer, error) {
	out := make([]*model.CloudOffer, 0, len(regions)*(len(p.presets)+1))
	seen := map[string]bool{}

	for _, region := range regions {
		multiplier, ok := p.multipliers[region]

		if !ok {
			return nil, collector.Fail(collector.ClassFormat)
		}

		if seen[region] {
			continue
		}

		seen[region] = true
		attrs := map[string]string{"region_multiplier": multiplier}

		for _, pr := range p.presets {
			o, oErr := offer(region, pr.sku, model.PriceUnit_PRICE_UNIT_HOUR, times(pr.hourly, multiplier), attrs)

			if oErr != nil {
				return nil, oErr
			}

			o.Kind = model.OfferKind_OFFER_KIND_INSTANCE
			o.Resources = &model.Resources{Vcpu: pr.vcpu, MemoryGib: pr.memoryGiB}
			o.Attrs["cpu_kind"] = pr.cpuKind
			out = append(out, o)
		}

		o, oErr := offer(region, memorySku, model.PriceUnit_PRICE_UNIT_GIB_MONTH, times(p.ram, multiplier), attrs)

		if oErr != nil {
			return nil, oErr
		}

		o.Kind = model.OfferKind_OFFER_KIND_COMPONENT
		o.Component = model.Component_COMPONENT_MEMORY_GIB
		out = append(out, o)
	}

	return out, nil
}

func offer(region string, sku string, unit model.PriceUnit, amount *big.Rat, attrs map[string]string) (*model.CloudOffer, error) {
	a, fErr := decimal.Format(amount, sku)

	if fErr != nil || !decimal.Positive(a) {
		return nil, collector.Fail(collector.ClassParse)
	}

	o := &model.CloudOffer{
		Id:       provider + ":" + region + ":" + sku + ":on_demand",
		Provider: provider,
		Region:   region,
		Sku:      sku,
		Class:    model.ResourceClass_RESOURCE_CLASS_VM,
		Pricing:  &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: unit, Currency: currency, Amount: a}},
		Attrs:    map[string]string{},
		Source:   ID,
	}

	for k, v := range attrs {
		o.Attrs[k] = v
	}

	return o, nil
}

// times returns price times a multiplier that parsePricing normalized.
func times(price *big.Rat, multiplier string) *big.Rat {
	m, _ := decimal.Parse(multiplier)

	return new(big.Rat).Mul(price, m)
}

// agrees reports whether a sample price shown on the page is within sampleTolerance of the expected price.
func agrees(shown *big.Rat, expected *big.Rat) bool {
	delta := new(big.Rat).Sub(shown, expected)
	delta.Abs(delta)

	return delta.Quo(delta, expected).Cmp(sampleTolerance) <= 0
}

// money parses a price cell such as "$0.0030" or "$1,922".
func money(s string) (*big.Rat, error) {
	r, pErr := decimal.Parse(strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(s), "$"), ",", ""))

	if pErr != nil || r.Sign() <= 0 {
		return nil, collector.Fail(collector.ClassParse)
	}

	return r, nil
}

func firstSubmatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}

	return ""
}

// table is one Markdown table: a lowercase header and its body rows, with cells trimmed.
type table struct {
	header []string
	rows   [][]string
}

// column returns the index of the header equal to name, or -1.
func (t table) column(name string) int {
	for i, h := range t.header {
		if h == name {
			return i
		}
	}

	return -1
}

func cell(row []string, i int) string {
	if i < 0 || i >= len(row) {
		return ""
	}

	return row[i]
}

// tables splits Markdown into its tables. A table is a run of lines starting with '|': a header, a separator, then rows.
func tables(md string) []table {
	var out []table
	var cur *table

	for _, line := range strings.Split(md, "\n") {
		line = strings.TrimSpace(line)

		if !strings.HasPrefix(line, "|") {
			cur = nil

			continue
		}

		cells := splitRow(line)

		switch {
		case cur == nil:
			out = append(out, table{header: lower(cells)})
			cur = &out[len(out)-1]
		case strings.Trim(strings.Join(cells, ""), "-: ") == "":
		default:
			cur.rows = append(cur.rows, cells)
		}
	}

	return out
}

func splitRow(line string) []string {
	parts := strings.Split(strings.Trim(line, "|"), "|")

	for i, p := range parts {
		parts[i] = strings.TrimSpace(strings.NewReplacer("*", "", "`", "", `\`, "").Replace(p))
	}

	return parts
}

func lower(cells []string) []string {
	out := make([]string, len(cells))

	for i, c := range cells {
		out[i] = strings.ToLower(c)
	}

	return out
}
