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

// Package upcloud collects UpCloud Cloud Server and GPU Server plan prices from UpCloud's public cost calculator,
// https://calc.upcloud.com/cloud-servers. The calculator is a Next.js page whose React Server Components payload embeds the
// price list of every zone in the shape of the API's GET /1.3/price (an array of zones, each {"name": zone, "server_plan_<plan>":
// {"amount": 1, "price": ...}, ...}) and the plan list of GET /1.3/plan, camel-cased (coreNumber, memoryAmount, gpuAmount,
// gpuModel, ...). The API itself needs an account (it answers 401 without one), and www.upcloud.com/pricing answers
// automated clients with a challenge page. GPU memory comes from the GPU Server configurations documentation,
// https://upcloud.com/docs/products/gpu-servers/configurations/, which the docs serve as Markdown.
//
// Prices are in euro cents per hour: the payload's currency table gives EUR the rate 0.01, and the Developer plan the docs
// announce as "Starting at just €3 per month" is priced 0.4464, which over UpCloud's 672-hour month is 299.98 cents. The
// payload's USD prices are the EUR prices converted at a daily exchange rate, so EUR, UpCloud's own currency, is published.
// Block Storage and IPv4 addresses come from the same price list (see components.go).
package upcloud

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/collector/markdown"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID             = "upcloud"
	provider       = "upcloud"
	calculatorURL  = "https://calc.upcloud.com/cloud-servers"
	calculatorHost = "calc.upcloud.com"
	gpuDocsURL     = "https://upcloud.com/docs/products/gpu-servers/configurations/index.md"
	currency       = "EUR"
	// maxPageBytes bounds the calculator page, 2.9 MB today (measured 2026-12-17).
	maxPageBytes = 32 << 20
	maxDocBytes  = 1 << 20
	// pricesProp and plansProp open the two props the collector reads: the price list with the zones and currencies, and the
	// plan list.
	pricesProp = `{"eurPrices":`
	plansProp  = `{"plans":[`
	// rscChunk is the type of a payload string chunk; other pushes bootstrap the page.
	rscChunk = 1
	// planKey prefixes the price of a server plan in a zone's price list, as in GET /1.3/price.
	planKey = "server_plan_"
	// spotSegment marks a GPU spot plan ("GPU-SPOT-8xCPU-64GB-1xL40S"), which UpCloud can stop when it needs the capacity.
	spotSegment = "-SPOT-"
	gpuCategory = "gpu"
	// centsRate is the currency table's rate of EUR: a price of 1 is 0.01 EUR.
	centsRate = "0.01"
	// capHours is UpCloud's month: "Cloud Servers are billed hourly and capped at 672 hours (24 h x 28 days) per month", and
	// "the hourly rate is determined by dividing the monthly rate by 672 hours" (docs: products/cloud-servers/configurations
	// and getting-started/faq). The GPU Server documentation states no cap, so GPU plans have none.
	capHours = 672
)

// Sanity floors that catch a change of upstream format: today the calculator prices 190 plans (152 of them on demand) in 16
// zones, which yield 2,416 records; the GPU table lists 6 GPUs.
const (
	minZones    = 12
	minPlans    = 120
	minOffers   = 1800
	minGPUs     = 4
	minCoverage = 0.95
)

var (
	push = regexp.MustCompile(`(?s)self\.__next_f\.push\((\[.*?\])\)\s*</script>`)
	// planSize is the cores and memory a plan name states ("PREMIUM-2xCPU-4GB"); the name's GB is GiB, as UpCloud's units
	// documentation says of plan names (https://upcloud.com/docs/getting-started/units/).
	planSize = regexp.MustCompile(`\b([0-9]+)xCPU-([0-9]+)GB\b`)
	zoneCode = regexp.MustCompile(`^[a-z]{2}-[a-z]{3}[0-9]+$`)
	// vramCell is a VRAM cell of the GPU table, "24 GB GDDR6".
	vramCell = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*([A-Za-z]+)\b`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for UpCloud.
type Collector struct {
	client *collector.HTTPClient
}

// New returns an UpCloud collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// prices is the calculator's price list prop: per zone, the GET /1.3/price entries keyed by resource ("name" is the zone).
type prices struct {
	EURPrices  []map[string]json.RawMessage `json:"eurPrices"`
	Zones      []zone                       `json:"zones"`
	Currencies []rate                       `json:"currencies"`
}

type zone struct {
	ID     string `json:"id"`
	Public string `json:"public"`
}

type rate struct {
	Code string      `json:"code"`
	Rate json.Number `json:"rate"`
}

// price is a price list entry: price per amount units per hour, in cents.
type price struct {
	Amount json.Number `json:"amount"`
	Price  json.Number `json:"price"`
}

// plan is a GET /1.3/plan entry as the calculator passes it. memoryAmount is in MiB (2048 for "1xCPU-2GB", whose memory the
// plan tables of the docs state as "2 GiB"; the API's account limits give memory "in MiB") and storageSize in GiB ("50 GiB"),
// null for Cloud Native plans, which bundle no storage. gpuAmount and gpuModel are the payload's "$undefined" on plans
// without GPUs.
type plan struct {
	Name         string       `json:"name"`
	CoreNumber   float64      `json:"coreNumber"`
	MemoryAmount float64      `json:"memoryAmount"`
	StorageSize  *json.Number `json:"storageSize"`
	StorageTier  *string      `json:"storageTier"`
	Category     string       `json:"category"`
	GPUAmount    any          `json:"gpuAmount"`
	GPUModel     any          `json:"gpuModel"`
}

// Collect emits one on-demand record per zone and plan the price list prices there, spot plans aside. A Cloud Server plan
// carries its 672-hour month as monthly_cap.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	page, gErr := c.client.GetBytes(ctx, calculatorURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	pr, plans, pErr := parseCalculator(page)

	if pErr != nil {
		return nil, pErr
	}

	docs, dErr := c.client.GetBytes(ctx, gpuDocsURL, nil, maxDocBytes)

	if dErr != nil {
		return nil, dErr
	}

	vram, vErr := parseVRAM(string(docs))

	if vErr != nil {
		return nil, vErr
	}

	offers, oErr := buildOffers(pr, plans, vram)

	if oErr != nil {
		return nil, oErr
	}

	return &collector.Result{Offers: offers}, nil
}

// payload returns the concatenated payload chunks of a Next.js page.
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

// prop decodes into v the first JSON object of the payload that starts with prefix, failing with format_changed when there is
// none or it does not decode.
func prop(p string, prefix string, v any) error {
	i := strings.Index(p, prefix)

	if i < 0 {
		return collector.Fail(collector.ClassFormat)
	}

	if err := json.NewDecoder(strings.NewReader(p[i:])).Decode(v); err != nil {
		return collector.Fail(collector.ClassFormat)
	}

	return nil
}

// parseCalculator reads the price list and the plan list of the calculator page. It fails with format_changed when either is
// missing or implausibly small, or when the currency table no longer says prices are in euro cents.
func parseCalculator(page []byte) (*prices, []plan, error) {
	p, pErr := payload(page)

	if pErr != nil {
		return nil, nil, pErr
	}

	var pr prices
	var pl struct {
		Plans []plan `json:"plans"`
	}

	if err := prop(p, pricesProp, &pr); err != nil {
		return nil, nil, err
	}

	if err := prop(p, plansProp, &pl); err != nil {
		return nil, nil, err
	}

	if len(pr.EURPrices) < minZones || len(pl.Plans) < minPlans || !inCents(pr.Currencies) {
		return nil, nil, collector.Fail(collector.ClassFormat)
	}

	return &pr, pl.Plans, nil
}

// inCents reports whether the currency table gives EUR the rate of a cent.
func inCents(rates []rate) bool {
	for _, r := range rates {
		if r.Code == currency {
			n, nErr := decimal.Normalize(r.Rate.String())

			return nErr == nil && n == centsRate
		}
	}

	return false
}

// parseVRAM returns the memory per GPU in GB by GPU model (lowercase, see collector.GPUModel) from the GPU table of the GPU
// Server configurations page, whose VRAM column states it in GB ("24 GB GDDR6"; "GPU memory (VRAM) is the manufacturer's
// figure for the card"). It fails with format_changed when the table is missing, too short, lists a GPU twice or has a VRAM
// cell without a size.
func parseVRAM(md string) (map[string]float64, error) {
	out := map[string]float64{}

	for _, t := range markdown.Tables(md, markdown.StripMarkup()) {
		gpu, vram := t.Column("gpu"), t.Column("vram")

		if gpu != 0 || vram < 0 {
			continue
		}

		for _, row := range t.Rows {
			name := strings.ToLower(collector.GPUModel(collector.Cell(row, gpu)))
			m := vramCell.FindStringSubmatch(collector.Cell(row, vram))

			if m == nil || name == "" {
				return nil, collector.Fail(collector.ClassFormat)
			}

			unit, ok := collector.ParseUnit(m[2])
			gb := unit.GB(collector.Number(m[1]))

			if _, dup := out[name]; dup || !ok || gb <= 0 {
				return nil, collector.Fail(collector.ClassFormat)
			}

			out[name] = gb
		}

		break
	}

	if len(out) < minGPUs {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// buildOffers prices every on-demand plan in every public zone, and the zone's components (see components.go). It fails
// with format_changed when too few plan or component records result or fewer than minCoverage of the priced on-demand plans
// have usable specs.
func buildOffers(pr *prices, plans []plan, vram map[string]float64) ([]*model.CloudOffer, error) {
	public := map[string]bool{}

	for _, z := range pr.Zones {
		public[z.ID] = z.Public == "yes"
	}

	byName := make(map[string]plan, len(plans))

	for _, p := range plans {
		byName[p.Name] = p
	}

	var out, parts []*model.CloudOffer
	priced, resolved := map[string]bool{}, map[string]bool{}
	zones := map[string]bool{}

	for _, list := range pr.EURPrices {
		region, zErr := zoneName(list)

		if zErr != nil {
			return nil, zErr
		}

		if !public[region] || zones[region] {
			continue
		}

		zones[region] = true

		for key, raw := range list {
			name, ok := strings.CutPrefix(key, planKey)

			if !ok || strings.Contains("-"+name+"-", spotSegment) {
				continue
			}

			priced[name] = true
			p, known := byName[name]

			if !known {
				continue
			}

			o, oErr := offer(region, p, raw, vram)

			if oErr != nil {
				return nil, oErr
			}

			if o != nil {
				out = append(out, o)
				resolved[name] = true
			}
		}

		zoneParts, cErr := components(region, list)

		if cErr != nil {
			return nil, cErr
		}

		parts = append(parts, zoneParts...)
	}

	if len(zones) < minZones || len(out) < minOffers || float64(len(resolved)) < minCoverage*float64(len(priced)) || !enoughParts(parts) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return append(out, parts...), nil
}

// zoneName returns the zone of a price list, failing with parse_error when it has no zone code.
func zoneName(list map[string]json.RawMessage) (string, error) {
	var name string

	if err := json.Unmarshal(list["name"], &name); err != nil || !zoneCode.MatchString(name) {
		return "", collector.Fail(collector.ClassParse)
	}

	return name, nil
}

// offer returns the record of plan p in region at the price list entry raw, or nil when the plan lacks the resources a record
// needs. An entry priced per more than one plan fails with format_changed, one without a positive price with parse_error.
func offer(region string, p plan, raw json.RawMessage, vram map[string]float64) (*model.CloudOffer, error) {
	var e price

	if err := json.Unmarshal(raw, &e); err != nil || e.Amount.String() != "1" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	res, class := resources(p, vram)

	if res == nil {
		return nil, nil
	}

	pr, pErr := hourly(e.Price.String(), class != model.ResourceClass_RESOURCE_CLASS_GPU)

	if pErr != nil {
		return nil, pErr
	}

	o := &model.CloudOffer{
		Id:        provider + ":" + region + ":" + p.Name + ":on_demand",
		Provider:  provider,
		Region:    region,
		Sku:       p.Name,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     class,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     map[string]string{"plan_category": p.Category},
		Source:    ID,
	}

	// A plan's storage is a block storage device of its tier, not local storage, so it is an attribute rather than storage_gb.
	if p.StorageSize != nil && p.StorageTier != nil && decimal.Positive(p.StorageSize.String()) {
		o.Attrs["plan_storage_gib"] = p.StorageSize.String()
		o.Attrs["storage_tier"] = *p.StorageTier
	}

	return o, nil
}

// resources returns nil when the plan lacks cores or memory, its name states other cores or memory than its specs (a sign that
// memoryAmount is no longer in MiB), or it is a GPU plan without a GPU count and model. GPU memory comes from vram; a GPU the
// table does not list has none.
func resources(p plan, vram map[string]float64) (*model.Resources, model.ResourceClass) {
	m := planSize.FindStringSubmatch(p.Name)

	if m == nil || p.CoreNumber <= 0 || p.MemoryAmount <= 0 || m[1] != strconv.FormatFloat(p.CoreNumber, 'f', -1, 64) || collector.Number(m[2])*1024 != p.MemoryAmount {
		return nil, model.ResourceClass_RESOURCE_CLASS_VM
	}

	res := &model.Resources{Vcpu: p.CoreNumber, MemoryGib: collector.MiB.GiB(p.MemoryAmount)}
	count, counted := p.GPUAmount.(float64)
	name, named := p.GPUModel.(string)

	if p.Category != gpuCategory && !counted {
		return res, model.ResourceClass_RESOURCE_CLASS_VM
	}

	if !counted || !named || count < 1 || count != float64(int32(count)) || strings.HasPrefix(name, "$") || collector.GPUModel(name) == "" {
		return nil, model.ResourceClass_RESOURCE_CLASS_GPU
	}

	gpu := collector.GPUModel(name)
	res.Gpu = &model.Gpu{Model: gpu, Count: int32(count), VramGb: vram[strings.ToLower(gpu)]}

	return res, model.ResourceClass_RESOURCE_CLASS_GPU
}

// hourly converts a price in cents per hour to EUR per hour, with the 672-hour month as monthly_cap when capped. UpCloud
// derives the hourly price from a monthly rate in whole cents and rounds it to four places of a cent, so 672 hourly charges
// are within 0.034 cents of the monthly rate and round to it: 0.4464 cents is 3 EUR a month.
func hourly(cents string, capped bool) (*model.Price, error) {
	c, pErr := decimal.Parse(cents)

	if pErr != nil || c.Sign() <= 0 {
		return nil, collector.Fail(collector.ClassParse)
	}

	h := new(big.Rat).Quo(c, big.NewRat(100, 1))
	amount, fErr := decimal.Format(h, cents)

	if fErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	monthly := ""

	if capped {
		monthly = new(big.Rat).Mul(h, big.NewRat(capHours, 1)).FloatString(2)
	}

	return collector.OnDemandPrice(amount, monthly, currency)
}

// TrimFixture keeps only what the collector reads of the calculator page: the EUR plan and component prices of each zone,
// the zones, the currency table and the plan list, as one payload chunk. The documentation page is recorded whole.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req.URL.Host != calculatorHost {
		return body, nil
	}

	p, pErr := payload(body)

	if pErr != nil {
		return nil, pErr
	}

	var pr struct {
		EURPrices  []map[string]json.RawMessage `json:"eurPrices"`
		Zones      json.RawMessage              `json:"zones"`
		Currencies json.RawMessage              `json:"currencies"`
	}
	var pl struct {
		Plans json.RawMessage `json:"plans"`
	}

	if err := prop(p, pricesProp, &pr); err != nil {
		return nil, err
	}

	if err := prop(p, plansProp, &pl); err != nil {
		return nil, err
	}

	for i, list := range pr.EURPrices {
		kept := map[string]json.RawMessage{"name": list["name"]}

		for k, v := range list {
			if strings.HasPrefix(k, planKey) || isPartKey(k) {
				kept[k] = v
			}
		}

		pr.EURPrices[i] = kept
	}

	prJSON, mErr := json.Marshal(pr)
	plJSON, lErr := json.Marshal(pl)

	if mErr != nil || lErr != nil {
		return nil, collector.Fail(collector.ClassInternal)
	}

	chunk, cErr := json.Marshal([]any{rscChunk, "0:" + string(prJSON) + "\n1:" + string(plJSON) + "\n"})

	if cErr != nil {
		return nil, collector.Fail(collector.ClassInternal)
	}

	return []byte("<!doctype html><html><body>\n<script>self.__next_f.push(" + string(chunk) + ")</script>\n</body></html>\n"), nil
}
