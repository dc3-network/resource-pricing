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
//
// Every record is priced per hour. The page states additional RAM per month only ("$6.00 per GB per month"), a figure
// rounded from the rate per second fly.io bills it at, which only the pricing docs state, https://docs.fly.io/about/pricing,
// as the RAM_PRICE_PER_GB_SECOND constant of the script that renders their per-second, per-hour and per-month price table
// (0.000002316 today; the docs' "about $6 per 30 days per GB of additional RAM" is that rate over 2,592,000 seconds).
// Additional RAM is published per GB-hour at that rate times 3600 (0.0083376). $6.00 over a 30-day month would be
// 0.008333... an hour, which is neither fly.io's rate nor a finite decimal.
//
// The page's storage and network table prices Volumes per GB-month, internet egress per GB by destination region group and a
// dedicated IPv4 address per month, the same in every region ("Volumes and snapshots do not take this markup, and egress is
// priced by destination rather than by the Machine's region"). They are published as COMPONENT records in every region:
// Volumes per GiB-hour (local NVMe: "Fly Volumes are local persistent storage for Machines", docs.fly.io/volumes), egress per
// GiB, one record per destination group, and the dedicated IPv4 address per hour; monthly prices over collector.MonthHours.
package fly

import (
	"context"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/collector/markdown"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID         = "fly"
	provider   = "fly"
	pricingURL = "https://fly.io/pricing.md"
	regionsURL = "https://docs.fly.io/reference/regions.md"
	// docsPricingURL is the pricing docs page, whose script states the rate per second of additional RAM. Its Markdown
	// version (docs.fly.io/about/pricing.md) leaves the script's figures out.
	docsPricingURL = "https://docs.fly.io/about/pricing"
	docsHost       = "docs.fly.io"
	currency       = "USD"
	maxDocBytes    = 1 << 20
	secondsPerHour = 3600
	// secondsPerMonth is the docs' month, 30 days: "Monthly Machine prices assume 30 days of continuous runtime", and their
	// script's SECONDS_PER_MONTH is 2592e3.
	secondsPerMonth = 30 * 24 * secondsPerHour
	// memorySku is the sku of the additional-RAM component, which fly.io prices per GB beyond the RAM of a preset.
	memorySku = "additional-ram"
	// mbPerGB is how many of the MB a Machine is sized in (--vm-memory) a preset's GB is: the 2GB preset is --vm-memory 2048.
	// It names skus only; memory_gib takes the label's unit literally.
	mbPerGB   = 1024
	usdPrices = "Prices in USD"
	// unmarked and byDestination are the page's statements that the storage and network prices take no region multiplier:
	// without them, publishing those prices unchanged in every region would no longer follow from the page.
	unmarked      = "Volumes and snapshots do not take this markup"
	byDestination = "egress is priced by destination rather than by the Machine's region"
	// volumeSku, ipv4Sku and egressSku name the storage and network components: a Volume, a dedicated IPv4 address and
	// internet egress, whose sku also names its destination group (internet-north-america-europe).
	volumeSku = "volume"
	ipv4Sku   = "dedicated-ipv4"
	egressSku = "internet"
)

// Sanity floors that catch a change of upstream format: today the pricing page lists 14 presets and 6 region multipliers,
// and the region list the same 6 regions for new apps (and 11 closing in 2027, which have no floor).
const (
	minPresets = 10
	minRegions = 5
	// minEgress floors the egress destination groups: three today (North America and Europe; Asia Pacific, Oceania and
	// South America; Africa and India).
	minEgress = 3
)

// sampleTolerance bounds how far a regional sample price on the page may differ from the Ashburn price times the region's
// multiplier. Both are rounded (multipliers to three decimals, prices to cents), which today accounts for up to 0.4%.
var sampleTolerance = big.NewRat(1, 100)

// halfCent bounds how far the docs' rate per second of additional RAM, over a 30-day month, may be from the pricing page's
// monthly price, which is rounded to cents.
var halfCent = big.NewRat(1, 200)

var (
	// presetLabel is a preset cell such as "shared-cpu-1x · 256MB" or "performance-16x · 32GB".
	presetLabel = regexp.MustCompile(`^(([a-z]+)(?:-cpu)?-([0-9]+)x)\s*·\s*([0-9]+(?:\.[0-9]+)?)\s*([MmGg][Bb])$`)
	extraRAM    = regexp.MustCompile(`more RAM at \$([0-9][0-9,]*(?:\.[0-9]+)?) per GB per month`)
	baseRegion  = regexp.MustCompile(`Compute prices are for [^(]*\(([a-z0-9-]+)\)`)
	regionCode  = regexp.MustCompile(`^[a-z0-9-]+$`)
	// ramRate is the docs script's statement of the rate per second of a GB of additional RAM, a JavaScript number such as
	// 2316e-9.
	ramRate = regexp.MustCompile(`\bRAM_PRICE_PER_GB_SECOND\s*=\s*([0-9]*\.?[0-9]+(?:[eE][-+]?[0-9]+)?)\b`)
	// volumeItem, egressItem and ipv4Item are the items of the storage and network table that are published, priced as
	// volumePrice, perGB and perMonth read: "Volumes, per GB / month" at "$0.15", "Egress, Africa and India" at "$0.12 / GB"
	// and "Dedicated IPv4" at "$2.00 / mo".
	volumeItem  = regexp.MustCompile(`^Volumes?, per GB / month$`)
	egressItem  = regexp.MustCompile(`^Egress, (.+)$`)
	ipv4Item    = regexp.MustCompile(`^Dedicated IPv4$`)
	volumePrice = regexp.MustCompile(`^\$([0-9]+(?:\.[0-9]+)?)$`)
	perGB       = regexp.MustCompile(`^\$([0-9]+(?:\.[0-9]+)?) / GB$`)
	perMonth    = regexp.MustCompile(`^\$([0-9]+(?:\.[0-9]+)?) / mo$`)
	// areaSeparator splits a destination group into its areas: "Asia Pacific, Oceania and South America".
	areaSeparator = regexp.MustCompile(`\s*,\s*(?:and\s+)?|\s+and\s+`)
)

// gibPerGB converts a price per GB to one per GiB: a GiB is 1.073741824 GB.
var gibPerGB = big.NewRat(int64(collector.GiB), int64(collector.GB))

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
	// ram is the Ashburn price of one additional GB of RAM per month, as the pricing page rounds it.
	ram *big.Rat
	// ramHourly is the Ashburn price of one additional GB of RAM per hour, from the pricing docs' rate per second.
	ramHourly *big.Rat
	// multipliers maps a region code to its multiplier as written, e.g. "1.038".
	multipliers map[string]string
	// volume is a Volume's price per GB-month, ipv4 a dedicated IPv4 address's per month, and egress the internet egress
	// price per GB to each destination group, as stated.
	volume *stated
	ipv4   *stated
	egress []egress
}

// stated is a price as the page writes it ("0.15") and its value.
type stated struct {
	text  string
	value *big.Rat
}

// egress is the internet egress price per GB to a destination group, as the page names it ("North America and Europe").
type egress struct {
	destination string
	price       *stated
}

// Collect emits, for every region the fly.io region list offers new apps, one hourly record per preset and one per-GB-hour record for
// additional RAM: the Ashburn price times the region's multiplier, as the pricing page defines regional prices. The page
// states both an hourly and a 30-day price per preset; machines bill by the second, so the hourly price is the one emitted.
// The page states additional RAM per month only, so its hourly price comes from the rate per second the pricing docs bill
// it at (see parseRAMRate). Every region also gets the storage and network components, unmultiplied (see components). The
// regions the list schedules to close, which the pricing page no longer prices, are retained: their previous records stay.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	page, gErr := c.client.GetBytes(ctx, pricingURL, nil, maxDocBytes)

	if gErr != nil {
		return nil, gErr
	}

	p, pErr := parsePricing(string(page))

	if pErr != nil {
		return nil, pErr
	}

	docs, dErr := c.client.GetBytes(ctx, docsPricingURL, nil, maxDocBytes)

	if dErr != nil {
		return nil, dErr
	}

	ramHourly, hErr := parseRAMRate(string(docs), p.ram)

	if hErr != nil {
		return nil, hErr
	}

	p.ramHourly = ramHourly

	list, lErr := c.client.GetBytes(ctx, regionsURL, nil, maxDocBytes)

	if lErr != nil {
		return nil, lErr
	}

	regions, closing, rErr := parseRegions(string(list))

	if rErr != nil {
		return nil, rErr
	}

	offers, oErr := p.offers(regions)

	if oErr != nil {
		return nil, oErr
	}

	retain := slices.DeleteFunc(closing, func(region string) bool { return slices.Contains(regions, region) })

	return &collector.Result{Offers: offers, Retain: retain}, nil
}

// parsePricing reads the preset table, the additional-RAM price and the region multiplier table, and checks them against
// each other: the base region's multiplier is 1, and every regional sample price matches its preset times the multiplier.
// Prose is matched with its whitespace collapsed, so a sentence that the hard-wrapped Markdown reflows still matches.
func parsePricing(md string) (*pricing, error) {
	prose := strings.Join(strings.Fields(md), " ")
	ram := collector.FirstSubmatch(extraRAM, prose)
	base := collector.FirstSubmatch(baseRegion, prose)

	if !strings.Contains(prose, usdPrices) || ram == "" || !strings.Contains(prose, unmarked) || !strings.Contains(prose, byDestination) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	ramPrice, aErr := money(ram)

	if aErr != nil {
		return nil, aErr
	}

	p := &pricing{ram: ramPrice, multipliers: map[string]string{}}
	seen := map[string]bool{}
	var regionTable *markdown.Table

	for _, t := range markdown.Tables(md, markdown.StripMarkup()) {
		switch {
		case t.Column("preset") == 0 && t.Column("per hour") > 0 && t.Column("per month") > 0:
			presets, sErr := parsePresets(t, seen)

			if sErr != nil {
				return nil, sErr
			}

			p.presets = append(p.presets, presets...)
		case t.Column("code") >= 0 && t.Column("multiplier") >= 0:
			regionTable = &t
		case t.Column("item") == 0 && t.Column("price") == 1:
			if err := p.parseNetwork(t); err != nil {
				return nil, err
			}
		}
	}

	if len(p.presets) < minPresets || regionTable == nil || p.volume == nil || p.ipv4 == nil || len(p.egress) < minEgress {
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
func parsePresets(t markdown.Table, seen map[string]bool) ([]preset, error) {
	hour, month := t.Column("per hour"), t.Column("per month")
	var out []preset

	for _, row := range t.Rows {
		pr, ok, lErr := parseLabel(collector.Cell(row, 0))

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
		hourly, hErr := money(collector.Cell(row, hour))
		monthly, mErr := money(collector.Cell(row, month))

		if hErr != nil || mErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		pr.hourly, pr.monthly = hourly, monthly
		out = append(out, pr)
	}

	return out, nil
}

// parseNetwork reads the Volume, egress and dedicated IPv4 prices of an item table: the storage and network table (Managed
// Postgres storage is another, whose items are skipped). An item listed twice, or a price that does not read as the item's
// unit, fails with format_changed.
func (p *pricing) parseNetwork(t markdown.Table) error {
	for _, row := range t.Rows {
		item, cell := collector.Cell(row, 0), collector.Cell(row, 1)

		switch {
		case volumeItem.MatchString(item):
			price, sErr := statedPrice(collector.FirstSubmatch(volumePrice, cell))

			if sErr != nil || p.volume != nil {
				return collector.Fail(collector.ClassFormat)
			}

			p.volume = price
		case ipv4Item.MatchString(item):
			price, sErr := statedPrice(collector.FirstSubmatch(perMonth, cell))

			if sErr != nil || p.ipv4 != nil {
				return collector.Fail(collector.ClassFormat)
			}

			p.ipv4 = price
		case egressItem.MatchString(item):
			destination := collector.FirstSubmatch(egressItem, item)
			price, sErr := statedPrice(collector.FirstSubmatch(perGB, cell))

			if sErr != nil || slices.ContainsFunc(p.egress, func(e egress) bool { return areaSlug(e.destination) == areaSlug(destination) }) {
				return collector.Fail(collector.ClassFormat)
			}

			p.egress = append(p.egress, egress{destination: destination, price: price})
		}
	}

	return nil
}

// statedPrice returns a positive price as written, failing with format_changed when it is missing or not positive.
func statedPrice(text string) (*stated, error) {
	r, pErr := decimal.Parse(text)

	if pErr != nil || r.Sign() <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &stated{text: text, value: r}, nil
}

// parseLabel reads a preset label such as "shared-cpu-1x · 256MB" into an unpriced preset whose sku names the fly.io size
// and its memory in MB, as fly.io sizes a Machine (--vm-size shared-cpu-1x --vm-memory 256): "shared-cpu-1x-256mb". Its
// memory is converted from the unit the label states, taken literally: "256MB" is 0.2384185791015625 GiB and "2GB"
// 1.862645149230957. It reports false for a label that is not a preset.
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

	unit, _ := collector.ParseUnit(m[5])
	stated, _ := memory.Float64()
	gib := unit.GiB(stated)

	if unit == collector.GB {
		memory.Mul(memory, big.NewRat(mbPerGB, 1))
	}

	if !memory.IsInt() {
		return preset{}, false, collector.Fail(collector.ClassParse)
	}

	return preset{sku: m[1] + "-" + memory.Num().String() + "mb", cpuKind: m[2], vcpu: vcpu, memoryGiB: gib}, true, nil
}

// parseMultipliers reads the region table. A column headed by a preset label holds that preset's 30-day price in the
// region, which must agree with the preset's Ashburn price times the multiplier.
func (p *pricing) parseMultipliers(t markdown.Table) error {
	code, mult := t.Column("code"), t.Column("multiplier")
	samples := map[int]*big.Rat{}

	for _, pr := range p.presets {
		for i, h := range t.Header {
			if sample, ok, _ := parseLabel(h); ok && sample.sku == pr.sku {
				samples[i] = pr.monthly
			}
		}
	}

	for _, row := range t.Rows {
		region := strings.ToLower(collector.Cell(row, code))
		multiplier, nErr := decimal.Normalize(collector.Cell(row, mult))

		if !regionCode.MatchString(region) || nErr != nil || !decimal.Positive(multiplier) {
			return collector.Fail(collector.ClassParse)
		}

		if _, dup := p.multipliers[region]; dup {
			return collector.Fail(collector.ClassFormat)
		}

		p.multipliers[region] = multiplier

		for i, monthly := range samples {
			shown, sErr := money(collector.Cell(row, i))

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

// parseRegions returns the region codes of the region list, in list order: the regions for new apps, and the regions it
// lists as scheduled to close (the table with a Destination column), which fly.io still runs but no longer prices.
func parseRegions(md string) ([]string, []string, error) {
	var out, closing []string

	for _, t := range markdown.Tables(md, markdown.StripMarkup()) {
		id := t.Column("region id")

		if id != 0 {
			continue
		}

		list := &out

		if t.Column("destination") > 0 {
			list = &closing
		}

		for _, row := range t.Rows {
			region := strings.ToLower(collector.Cell(row, id))

			if !regionCode.MatchString(region) {
				return nil, nil, collector.Fail(collector.ClassParse)
			}

			*list = append(*list, region)
		}
	}

	if len(out) < minRegions {
		return nil, nil, collector.Fail(collector.ClassFormat)
	}

	return out, closing, nil
}

// parseRAMRate returns the price of a GB of additional RAM per hour: the rate per second the pricing docs state times 3600,
// exactly. The docs must state one rate, a positive finite decimal, which over the docs' 30-day month must round to
// monthly, the pricing page's monthly price; a page that states no rate, two rates or one that disagrees fails with
// format_changed, so that a price change on one page alone is not published.
func parseRAMRate(page string, monthly *big.Rat) (*big.Rat, error) {
	var rate *big.Rat

	for _, m := range ramRate.FindAllStringSubmatch(page, -1) {
		r, ok := new(big.Rat).SetString(m[1])

		if !ok || r.Sign() <= 0 || (rate != nil && rate.Cmp(r) != 0) {
			return nil, collector.Fail(collector.ClassFormat)
		}

		rate = r
	}

	if rate == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	delta := new(big.Rat).Sub(new(big.Rat).Mul(rate, big.NewRat(secondsPerMonth, 1)), monthly)

	if delta.Abs(delta).Cmp(halfCent) > 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return rate.Mul(rate, big.NewRat(secondsPerHour, 1)), nil
}

// TrimFixture keeps only the statements of the RAM rate of the pricing docs page, whose whole is mostly markup and scripts
// the collector does not read. The pricing page and region list are recorded whole.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req.URL.Host != docsHost || req.URL.Path != "/about/pricing" {
		return body, nil
	}

	var b strings.Builder

	b.WriteString("<html><body><script>\n")

	for _, m := range ramRate.FindAll(body, -1) {
		b.WriteString("const " + string(m) + ";\n")
	}

	b.WriteString("</script></body></html>\n")

	return []byte(b.String()), nil
}

// offers prices every preset and additional RAM in each region. A listed region without a multiplier fails the run rather
// than leaving the region out.
func (p *pricing) offers(regions []string) ([]*model.CloudOffer, error) {
	out := make([]*model.CloudOffer, 0, len(regions)*(len(p.presets)+len(p.egress)+3))
	seen := map[string]bool{}
	var listed []string

	for _, region := range regions {
		multiplier, ok := p.multipliers[region]

		if !ok {
			return nil, collector.Fail(collector.ClassFormat)
		}

		if seen[region] {
			continue
		}

		seen[region] = true
		listed = append(listed, region)
		attrs := map[string]string{"region_multiplier": multiplier}

		for _, pr := range p.presets {
			o, oErr := offer(region, pr.sku, times(pr.hourly, multiplier), attrs)

			if oErr != nil {
				return nil, oErr
			}

			o.Kind = model.OfferKind_OFFER_KIND_INSTANCE
			o.Resources = &model.Resources{Vcpu: pr.vcpu, MemoryGib: pr.memoryGiB}
			o.Attrs["cpu_kind"] = pr.cpuKind
			out = append(out, o)
		}

		o, oErr := offer(region, memorySku, times(p.ramHourly, multiplier), attrs)

		if oErr != nil {
			return nil, oErr
		}

		o.Kind = model.OfferKind_OFFER_KIND_COMPONENT
		o.Component = model.Component_COMPONENT_MEMORY_GIB
		out = append(out, o)
	}

	network, nErr := p.components()

	if nErr != nil {
		return nil, nErr
	}

	return append(out, collector.ExpandGlobal(network, listed)...), nil
}

// components returns the storage and network records in region global, for collector.ExpandGlobal: a Volume per GiB-hour
// (its price per GB-month per GiB, over collector.MonthHours), internet egress per GiB to each destination group, and a
// dedicated IPv4 address per hour (its monthly price over collector.MonthHours).
func (p *pricing) components() ([]*model.CloudOffer, error) {
	volume := map[string]string{"storage_type": "local", "stated_price": p.volume.text, "stated_unit": "GB-month"}
	ipv4 := map[string]string{"stated_price": p.ipv4.text, "stated_unit": "month"}
	v, vErr := component(volumeSku, model.Component_COMPONENT_STORAGE_GIB, "storage_gib", collector.MonthlyToHourly(new(big.Rat).Mul(p.volume.value, gibPerGB)), volume)
	i, iErr := component(ipv4Sku, model.Component_COMPONENT_IPV4, "ipv4", collector.MonthlyToHourly(p.ipv4.value), ipv4)

	if vErr != nil || iErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	out := []*model.CloudOffer{v, i}

	for _, e := range p.egress {
		amount, fErr := decimal.Format(new(big.Rat).Mul(e.price.value, gibPerGB), e.destination)

		if fErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		attrs := map[string]string{"destination": e.destination, "stated_price": e.price.text, "stated_unit": "GB"}
		o, oErr := component(egressSku+"-"+areaSlug(e.destination), model.Component_COMPONENT_EGRESS_GIB, "egress_gib", amount, attrs)

		if oErr != nil {
			return nil, oErr
		}

		out = append(out, o)
	}

	return out, nil
}

// areaSlug names a destination group in a sku: "Asia Pacific, Oceania and South America" is
// "asia-pacific-oceania-south-america".
func areaSlug(destination string) string {
	areas := areaSeparator.Split(strings.ToLower(strings.TrimSpace(destination)), -1)

	return strings.Join(strings.Fields(strings.Join(areas, " ")), "-")
}

// component builds the global record of a component amount, with its qualifier. Egress is priced per GiB, the others per
// hour.
func component(sku string, part model.Component, qualifier string, amount string, attrs map[string]string) (*model.CloudOffer, error) {
	o, rErr := record(collector.Global, sku, amount, attrs)

	if rErr != nil {
		return nil, rErr
	}

	o.Id += ":" + qualifier
	o.Kind = model.OfferKind_OFFER_KIND_COMPONENT
	o.Component = part

	if part == model.Component_COMPONENT_EGRESS_GIB {
		o.GetPrice().Unit = model.PriceUnit_PRICE_UNIT_GIB
	}

	return o, nil
}

// offer builds the record of an amount per hour.
func offer(region string, sku string, amount *big.Rat, attrs map[string]string) (*model.CloudOffer, error) {
	a, fErr := decimal.Format(amount, sku)

	if fErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	return record(region, sku, a, attrs)
}

// record builds the record of a positive decimal amount per hour.
func record(region string, sku string, amount string, attrs map[string]string) (*model.CloudOffer, error) {
	if !decimal.Positive(amount) {
		return nil, collector.Fail(collector.ClassParse)
	}

	o := &model.CloudOffer{
		Id:       provider + ":" + region + ":" + sku + ":on_demand",
		Provider: provider,
		Region:   region,
		Sku:      sku,
		Class:    model.ResourceClass_RESOURCE_CLASS_VM,
		Pricing:  &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: amount}},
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
