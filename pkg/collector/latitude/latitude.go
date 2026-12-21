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

// Package latitude collects Latitude.sh bare metal plan list prices from the public pricing page, which embeds the plans as
// the API's GET /plans returns them (https://www.latitude.sh/docs/api-reference/get-plans), with camelCase keys: per plan
// its specs and, per region (a country), its prices and the locations (sites) that offer it. The API itself needs a key.
// Block storage, egress and IPv4 components come from the storage and networking pricing pages (see components).
package latitude

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID           = "latitude"
	provider     = "latitude"
	pricingURL   = "https://www.latitude.sh/pricing"
	currency     = "USD"
	maxPageBytes = 8 << 20
	// plansProp is the pricing component's prop holding the bare metal plans (servers) and virtual machine plans.
	plansProp = `"plansData":`
	// rscChunk is the type of a payload string chunk; other pushes bootstrap the page.
	rscChunk = 1
	// threadsPerCore is the hardware threads of an AMD EPYC core: every EPYC series (4004, 4005, 9004, 9005) has simultaneous
	// multithreading with two threads per core, per AMD's processor specifications.
	threadsPerCore = 2
	// amdPrefix starts the CPU type of an AMD processor ("AMD 9254", "AMD Epyc 9555").
	amdPrefix = "AMD"
)

// Sanity floors that catch a change of upstream format: today the page lists 13 bare metal plans, every one of which
// resolves, in 26 locations, which yield 261 offers.
const (
	minPlans    = 8
	minSites    = 15
	minOffers   = 150
	minCoverage = 0.9
)

var (
	push = regexp.MustCompile(`(?s)self\.__next_f\.push\((\[.*?\])\)\s*</script>`)
	// sitePattern is a location slug as Latitude.sh writes it: "ASH", "MIA2".
	sitePattern = regexp.MustCompile(`^[A-Z]+[0-9]*$`)
	// driveSize is a drive size as the plans state it: "960GB", "1.9 TB" or a bare "480".
	driveSize = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s*([A-Za-z]*)\s*$`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Latitude.sh.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Latitude.sh collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// plansData is the pricing component's plans prop. Its virtual machine plans list no locations, so they are not read.
type plansData struct {
	Servers []plan `json:"servers"`
}

type plan struct {
	ID         string     `json:"id"`
	Attributes attributes `json:"attributes"`
}

type attributes struct {
	Slug    string   `json:"slug"`
	Name    string   `json:"name"`
	Specs   specs    `json:"specs"`
	Regions []region `json:"regions"`
}

type specs struct {
	CPU    cpu     `json:"cpu"`
	Memory memory  `json:"memory"`
	Drives []drive `json:"drives"`
	GPU    gpu     `json:"gpu"`
}

// cpu is count processors of the type; cores is the cores of each.
type cpu struct {
	Type  string  `json:"type"`
	Cores float64 `json:"cores"`
	Count float64 `json:"count"`
}

type memory struct {
	Total float64 `json:"total"`
}

type drive struct {
	Count float64 `json:"count"`
	Size  string  `json:"size"`
	Type  string  `json:"type"`
}

// gpu is empty ({}) on a plan without GPUs.
type gpu struct {
	Count      float64  `json:"count"`
	Type       string   `json:"type"`
	VRAMPerGPU *float64 `json:"vramPerGpu"`
}

// region is a country: its prices by currency and the locations in it that offer the plan, in stock or not.
type region struct {
	Name      string `json:"name"`
	Locations struct {
		Available []string `json:"available"`
	} `json:"locations"`
	Pricing map[string]price `json:"pricing"`
}

// price is a plan's on-demand hourly price and its monthly and yearly prices, each null where the plan is not priced.
type price struct {
	Hour  *json.Number `json:"hour"`
	Month *json.Number `json:"month"`
}

// Collect emits one on-demand record per bare metal plan and location the plan's regions list, and the block storage,
// egress and IPv4 components (see components).
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	body, gErr := c.client.GetBytes(ctx, pricingURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	plans, pErr := pagePlans(body)

	if pErr != nil {
		return nil, pErr
	}

	res, oErr := offers(plans)

	if oErr != nil {
		return nil, oErr
	}

	pages := map[string][]byte{}

	for _, u := range []string{storageURL, networkURL, elasticURL} {
		page, sErr := c.client.GetBytes(ctx, u, nil, maxPageBytes)

		if sErr != nil {
			return nil, sErr
		}

		pages[u] = page
	}

	extra, cErr := components(pages[storageURL], pages[networkURL], pages[elasticURL], sitesOf(res.Offers))

	if cErr != nil {
		return nil, cErr
	}

	res.Offers = append(res.Offers, extra...)

	return res, nil
}

// sitesOf returns the regions of offers, sorted.
func sitesOf(offers []*model.CloudOffer) []string {
	var out []string

	for _, o := range offers {
		if !slices.Contains(out, o.GetRegion()) {
			out = append(out, o.GetRegion())
		}
	}

	slices.Sort(out)

	return out
}

// TrimFixture keeps only the compute pricing page's payload scripts, in the shape payload reads. The storage and networking
// pages, whose tables are read too, and the Elastic IPs docs are recorded whole.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req.URL.String() != pricingURL {
		return body, nil
	}

	var b strings.Builder

	b.WriteString("<!doctype html><html><body>\n")

	for _, m := range push.FindAllSubmatch(body, -1) {
		b.WriteString("<script>self.__next_f.push(" + string(m[1]) + ")</script>\n")
	}

	b.WriteString("</body></html>\n")

	return []byte(b.String()), nil
}

// payload returns the concatenated payload chunks of the pricing page, a Next.js page whose data is a React Server
// Components payload pushed in string chunks by inline scripts: self.__next_f.push([1,"..."]).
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

// pagePlans returns the bare metal plans of the pricing page, failing with format_changed when the plans prop is missing or
// lists implausibly few plans.
func pagePlans(page []byte) ([]plan, error) {
	var data plansData

	if err := decodeProp(page, &data); err != nil {
		return nil, err
	}

	if len(data.Servers) < minPlans {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return data.Servers, nil
}

// decodeProp decodes the plans prop of a pricing page's payload into v, failing with format_changed when it is missing or
// does not decode.
func decodeProp(page []byte, v any) error {
	p, pErr := payload(page)

	if pErr != nil {
		return pErr
	}

	i := strings.Index(p, plansProp)

	if i < 0 {
		return collector.Fail(collector.ClassFormat)
	}

	if err := json.NewDecoder(strings.NewReader(p[i+len(plansProp):])).Decode(v); err != nil {
		return collector.Fail(collector.ClassFormat)
	}

	return nil
}

// offers builds the records of plans and fails with format_changed when too few plans, locations or records resolve, a
// location slug is malformed, a drive size has an unknown unit or a location is listed twice for a plan.
func offers(plans []plan) (*collector.Result, error) {
	out := make([]*model.CloudOffer, 0, len(plans)*25)
	seen, sites, resolved := map[string]bool{}, map[string]bool{}, 0

	for _, p := range plans {
		res, class, rErr := resources(p.Attributes.Specs)

		if rErr != nil {
			return nil, rErr
		}

		if res == nil || p.Attributes.Slug == "" {
			continue
		}

		emitted := false

		for _, r := range p.Attributes.Regions {
			pr, pErr := toPrice(r.Pricing[currency])

			if pErr != nil {
				return nil, pErr
			}

			if pr == nil {
				continue
			}

			for _, site := range r.Locations.Available {
				if !sitePattern.MatchString(site) {
					return nil, collector.Fail(collector.ClassFormat)
				}

				o := offer(p, r, strings.ToLower(site), res, class, pr)

				if seen[o.GetId()] {
					return nil, collector.Fail(collector.ClassFormat)
				}

				seen[o.GetId()], sites[site] = true, true
				out = append(out, o)
				emitted = true
			}
		}

		if emitted {
			resolved++
		}
	}

	if len(out) < minOffers || len(sites) < minSites || float64(resolved) < minCoverage*float64(len(plans)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: out}, nil
}

func offer(p plan, r region, site string, res *model.Resources, class model.ResourceClass, pr *model.Price) *model.CloudOffer {
	cpuSpec := p.Attributes.Specs.CPU

	return &model.CloudOffer{
		Id:        provider + ":" + site + ":" + p.Attributes.Slug + ":on_demand",
		Provider:  provider,
		Region:    site,
		Sku:       p.Attributes.Slug,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     class,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     map[string]string{"bare_metal": "true", "plan_name": p.Attributes.Name, "country": r.Name, "cpu_model": cpuSpec.Type, "cpu_count": format(cpuSpec.Count), "cpu_cores": format(cpuSpec.Cores * cpuSpec.Count)},
		Source:    ID,
	}
}

// resources returns nil for a plan without cores or memory, with a CPU other than AMD's (whose threads per core the page
// does not state), or with GPUs whose model or whole count is unknown. Its vCPUs are its hardware threads, as for other
// providers' bare metal: count processors of cores cores each, at threadsPerCore threads per core, as the page states cores
// only. Each size is taken in the unit Latitude.sh states: memory total is in GB (the API reference filters plans by "The ram
// size in Gigabytes", and the page renders it "384 GB"), so 48 is 44.703483581542969 GiB; a drive size carries its unit
// ("960GB", "3.8TB") or, without one ("480"), is in GB ("The disk size in Gigabytes"); vramPerGpu is "VRAM per GPU in GB". A
// drive size whose unit is not a known one fails with format_changed rather than publish a guess.
func resources(s specs) (*model.Resources, model.ResourceClass, error) {
	storage := 0.0

	for _, d := range s.Drives {
		size, sErr := driveGB(d.Size)

		if sErr != nil {
			return nil, 0, sErr
		}

		storage += max(d.Count, 0) * size
	}

	class := model.ResourceClass_RESOURCE_CLASS_BAREMETAL
	threads := s.CPU.Cores * max(s.CPU.Count, 1) * threadsPerCore
	res := &model.Resources{Vcpu: threads, MemoryGib: collector.GB.GiB(s.Memory.Total), StorageGb: storage}

	if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(s.CPU.Type)), amdPrefix) || res.GetVcpu() <= 0 || res.GetMemoryGib() <= 0 {
		return nil, class, nil
	}

	if s.GPU.Count == 0 && s.GPU.Type == "" {
		return res, class, nil
	}

	name := collector.GPUModel(s.GPU.Type)

	if name == "" || s.GPU.Count < 1 || s.GPU.Count != float64(int32(s.GPU.Count)) {
		return nil, class, nil
	}

	res.Gpu = &model.Gpu{Model: name, Count: int32(s.GPU.Count)}

	if s.GPU.VRAMPerGPU != nil {
		res.Gpu.VramGb = collector.GB.GB(*s.GPU.VRAMPerGPU)
	}

	return res, model.ResourceClass_RESOURCE_CLASS_GPU, nil
}

// driveGB returns one drive's size in GB, failing with format_changed on a size that does not parse or an unknown unit.
func driveGB(size string) (float64, error) {
	m := driveSize.FindStringSubmatch(size)

	if m == nil {
		return 0, collector.Fail(collector.ClassFormat)
	}

	unit := collector.GB

	if m[2] != "" {
		u, ok := collector.ParseUnit(m[2])

		if !ok {
			return 0, collector.Fail(collector.ClassFormat)
		}

		unit = u
	}

	return unit.GB(collector.Number(m[1])), nil
}

// toPrice returns the hourly price, or nil where the region has none. The monthly price is not a cap on hourly billing but
// a separate commitment, paid up front at a 50% discount over the hourly price and not refunded
// (https://www.latitude.sh/docs/billing/on-demand-vs-reserved), so it is not published.
func toPrice(p price) (*model.Price, error) {
	return collector.OnDemandPrice(text(p.Hour), "", currency)
}

// text is the literal of a JSON number, or "" when it is missing.
func text(n *json.Number) string {
	if n == nil {
		return ""
	}

	return n.String()
}

// format prints a count as the shortest decimal that is it: 2, not 2.0.
func format(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}
