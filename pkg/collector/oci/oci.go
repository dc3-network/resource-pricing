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

// Package oci collects Oracle Cloud Infrastructure compute list prices. Prices come from the public, unauthenticated
// products API that Oracle's price list and cost estimator read (https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/),
// one price per part number; which part prices which GPU shape from the price list page that renders it
// (https://www.oracle.com/cloud/price-list/); shape specs from the compute shapes documentation
// (https://docs.oracle.com/en-us/iaas/Content/Compute/References/computeshapes.htm); and regions from the regions
// documentation (https://docs.oracle.com/en-us/iaas/Content/General/Concepts/regions.htm). OCI charges the same price in
// every commercial region ("Pay the same price in every region", https://www.oracle.com/cloud/pricing/), so every record is
// built once and published in each region (collector.ExpandGlobal).
//
// OCI prices most compute per OCPU and per GB of memory per hour, for a series of shapes (the flexible VM.Standard.E4.Flex
// and the bare metal BM.Standard.E4.128 share the E4 prices). These are published as COMPONENT records per vCPU, per GiB of
// memory and, for dense I/O series, per GiB of local NVMe storage, under the series' shape family as sku ("Standard.E4").
// Series priced per OCPU alone (memory included) and GPU shapes, priced per GPU, are published as INSTANCE records per fixed
// shape, with the shape's specs from the documentation. A fixed shape of a series priced per component (BM.Standard.E4.128)
// is published as an INSTANCE composed from those components: its OCPUs, GB of memory and TB of local NVMe at the prices
// stated for each.
//
// Block volume capacity, priced per GB-month, and internet egress, priced per GB beyond a free monthly allowance by the
// group of regions the data leaves from, are COMPONENT records from the same products API. OCI prices no public IP address.
package oci

import (
	"context"
	"encoding/json"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const (
	// ID is the source registry id.
	ID           = "oci"
	provider     = "oci"
	productsURL  = "https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/?currencyCode=" + currency
	priceListURL = "https://www.oracle.com/cloud/price-list/"
	shapesURL    = "https://docs.oracle.com/en-us/iaas/Content/Compute/References/computeshapes.htm"
	regionsURL   = "https://docs.oracle.com/en-us/iaas/Content/General/Concepts/regions.htm"
	currency     = "USD"
	maxPageBytes = 8 << 20
	// payAsYouGo is the products API's price model of a list price; it lists no other today.
	payAsYouGo = "PAY_AS_YOU_GO"
	// x86VCPUs is the vCPUs of an OCPU on x86 (and on Ampere A2 and A4): "1 OCPU on x86 CPU Architecture (AMD and Intel) =
	// 2 vCPUs", "1 OCPU on Arm A2 and A4 CPU Architectures = 2 cores of A2, A4 or 2vCPUs", and on Ampere A1 one: "1 OCPU on
	// Arm A1 CPU Architecture = 1 core on A1 or 1 vCPU" (the price list, whose "Comparison price (/vCPU)" is the OCPU price
	// over these).
	x86VCPUs = 2
	a1VCPUs  = 1
)

// Sanity floors that catch a change of upstream format: today the products API lists 669 parts, the price list's GPU table
// 21 shapes with a part number, the shapes documentation 69 fixed shapes and the regions page 45 regions. Every one of the 23
// series and 21 GPU shapes resolves.
const (
	minProducts = 400
	minGPURows  = 15
	minShapes   = 50
	minRegions  = 35
	minCoverage = 0.9
	// minComposed: the 14 fixed shapes of the series priced per component (bare metal shapes, every one) are composed today.
	minComposed = 12
)

// Parts priced apart from a shape. blockPart is "Storage - Block Volume - Storage", the capacity of a block or boot volume
// per GB-month; its performance, "Block Volume Performance Units" per GB-month (none at the lower cost level), is a separate
// charge, not published.
const (
	blockPart = "B91961"
	blockSKU  = "block-volume"
	egressSKU = "internet"
)

// egressGroup is an outbound data transfer part and the regions it prices: those whose identifier starts with one of
// prefixes. The parts name their regions by area ("North America, Europe, and UK", "APAC, Japan, and South America",
// "Middle East and Africa"), and a region identifier's first segment names its area, as the regions page's locations
// confirm: us, ca and mx are in North America, eu in Europe, uk the UK, ap Asia-Pacific (Japan included), sa South
// America, me and il the Middle East and af Africa.
type egressGroup struct {
	part     string
	prefixes []string
}

var egressGroups = []egressGroup{
	{part: "B88327", prefixes: []string{"us", "ca", "mx", "eu", "uk"}},
	{part: "B93455", prefixes: []string{"ap", "sa"}},
	{part: "B93456", prefixes: []string{"me", "il", "af"}},
}

// The products API's metric names (case-insensitive) of the parts read, which state the unit each part is priced in.
var (
	ocpuMetric   = regexp.MustCompile(`(?i)^OCPU Per Hour$`)
	memoryMetric = regexp.MustCompile(`(?i)^Gigabytes? Per Hour$`)
	nvmeMetric   = regexp.MustCompile(`(?i)^NVMe Terabyte Per Hour$`)
	gpuMetric    = regexp.MustCompile(`(?i)^GPU Per Hour$`)
	blockMetric  = regexp.MustCompile(`(?i)^Gigabyte Storage Capacity Per Month$`)
	egressMetric = regexp.MustCompile(`(?i)^Gigabyte Outbound Data Transfer Per Month$`)
	// egressOrigin is the group of regions an outbound data transfer part prices, as its display name states it
	// ("Outbound Data Transfer - Originating in Middle East and Africa").
	egressOrigin = regexp.MustCompile(`(?i)^Outbound Data Transfer - Originating in (.+)$`)
	// gpuCount is the count before the GPUs of a price list GPUs cell ("8x NVIDIA H100 80GB", "8 x NVIDIA RTX PRO 6000 96GB").
	gpuCount = regexp.MustCompile(`(?i)^([0-9]+)\s*x\s*(.+)$`)
	// gpuMemory is the memory of one GPU in a GPUs cell, in GB as the cell states it ("80GB", "192 GB").
	gpuMemory = regexp.MustCompile(`(?i)\b([0-9]+(?:\.[0-9]+)?)\s*GB\b`)
	// graceShape is a GPU shape of Grace Blackwell superchips, whose host CPUs are NVIDIA Grace: the docs state 144 OCPUs for
	// "2 x 72-core NVIDIA Grace", one core each. Grace cores run one thread each, so an OCPU is one vCPU, as on Ampere A1.
	graceShape = regexp.MustCompile(`(?i)^BM\.GPU\.GB[0-9]`)
)

// series is a compute series OCI prices per OCPU and, unless the OCPU price includes memory, per GB of memory (and of
// local NVMe, for dense I/O), by the products API's part numbers. family names its shapes as the documentation does: the
// shapes of family Standard.E4 are VM.Standard.E4.Flex and BM.Standard.E4.128, those of Standard3 (X9-based, as the shapes
// documentation and its dedicated host table state) VM.Standard3.Flex and BM.Standard3.64. kind limits the series to
// "VM" or "BM" shapes where the price list prices them apart. vcpus is the vCPUs of one OCPU.
type series struct {
	family string
	kind   string
	ocpu   string
	memory string
	nvme   string
	vcpus  int64
}

// allSeries are the series published, by the price list's part names. X5 (Standard1, DenseIO1) and HPC X7 (HPC2) are left
// out: the documentation does not say which shapes they price.
var allSeries = []series{
	{family: "Standard.E3", ocpu: "B92306", memory: "B92307", vcpus: x86VCPUs},
	{family: "Standard.E4", ocpu: "B93113", memory: "B93114", vcpus: x86VCPUs},
	{family: "Standard.E5", ocpu: "B97384", memory: "B97385", vcpus: x86VCPUs},
	{family: "Standard.E6", ocpu: "B111129", memory: "B111130", vcpus: x86VCPUs},
	{family: "Standard.E6.Ax", ocpu: "B112530", memory: "B112531", vcpus: x86VCPUs},
	{family: "Standard.A1", ocpu: "B93297", memory: "B93298", vcpus: a1VCPUs},
	{family: "Standard.A2", ocpu: "B109529", memory: "B109530", vcpus: x86VCPUs},
	{family: "Standard.A4", ocpu: "B112145", memory: "B112146", vcpus: x86VCPUs},
	{family: "Standard.A4.Ax", ocpu: "B112532", memory: "B112533", vcpus: x86VCPUs},
	// "Standard - X9"; the docs: "BM.Standard3: X9-based standard compute"
	{family: "Standard3", ocpu: "B94176", memory: "B94177", vcpus: x86VCPUs},
	// "Standard - X12 Ax"; the docs: "BM.Standard4.Ax: X12-based standard compute"
	{family: "Standard4.Ax", ocpu: "B112141", memory: "B112142", vcpus: x86VCPUs},
	// "Optimized - X9"; the docs' dedicated host table: DVH.Optimized3.36 is an "X9-based optimized VM host"
	{family: "Optimized3", ocpu: "B93311", memory: "B93312", vcpus: x86VCPUs},
	{family: "DenseIO.E4", ocpu: "B93121", memory: "B93122", nvme: "B93123", vcpus: x86VCPUs},
	{family: "DenseIO.E5", ocpu: "B98202", memory: "B98203", nvme: "B98204", vcpus: x86VCPUs},
	{family: "DenseIO.E6.Ax", ocpu: "B112556", memory: "B112557", nvme: "B112558", vcpus: x86VCPUs},
	// Priced per OCPU only. "HPC - E5": BM.HPC.E5.144
	{family: "HPC.E5", ocpu: "B96531", vcpus: x86VCPUs},
	{family: "Standard.E2", ocpu: "B90425", vcpus: x86VCPUs},
	{family: "Standard.B1", kind: "VM", ocpu: "B91120", vcpus: x86VCPUs},
	{family: "Standard.B1", kind: "BM", ocpu: "B91119", vcpus: x86VCPUs},
	// "Standard - X7" and "Dense I/O - X7"; the docs' dedicated host table: DVH.Standard2.52 is an "X7-based VM host" for the
	// "VM.Standard2 series", DVH.DenseIO2.52 an "X7-based dense I/O VM host" for the "VM.DenseIO2 series"
	{family: "Standard2", kind: "VM", ocpu: "B88514", vcpus: x86VCPUs},
	{family: "Standard2", kind: "BM", ocpu: "B88513", vcpus: x86VCPUs},
	{family: "DenseIO2", kind: "VM", ocpu: "B88516", vcpus: x86VCPUs},
	{family: "DenseIO2", kind: "BM", ocpu: "B88515", vcpus: x86VCPUs},
}

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for OCI.
type Collector struct {
	client *collector.HTTPClient
}

// New returns an OCI collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// products is the products API response: every part, unpaginated.
type products struct {
	Items []product `json:"items"`
}

type product struct {
	PartNumber    string         `json:"partNumber"`
	DisplayName   string         `json:"displayName"`
	MetricName    string         `json:"metricName"`
	Localizations []localization `json:"currencyCodeLocalizations"`
}

type localization struct {
	CurrencyCode string `json:"currencyCode"`
	Prices       []tier `json:"prices"`
}

// tier is a price of a part. A part with usage tiers lists one per range of monthly usage (rangeMin to rangeMax).
type tier struct {
	Model    string       `json:"model"`
	Value    json.Number  `json:"value"`
	RangeMin *json.Number `json:"rangeMin"`
}

// Collect fetches the parts, the price list's GPU shapes, the shapes documentation and the region list, and emits every
// record once per region.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	var p products

	if err := c.client.GetJSON(ctx, productsURL, nil, &p); err != nil {
		return nil, err
	}

	if len(p.Items) < minProducts {
		return nil, collector.Fail(collector.ClassFormat)
	}

	list, lErr := c.client.GetBytes(ctx, priceListURL, nil, maxPageBytes)

	if lErr != nil {
		return nil, lErr
	}

	gpus, gErr := parseGPURows(list)

	if gErr != nil {
		return nil, gErr
	}

	docs, dErr := c.client.GetBytes(ctx, shapesURL, nil, maxPageBytes)

	if dErr != nil {
		return nil, dErr
	}

	shapes, sErr := parseShapes(docs)

	if sErr != nil {
		return nil, sErr
	}

	page, rErr := c.client.GetBytes(ctx, regionsURL, nil, maxPageBytes)

	if rErr != nil {
		return nil, rErr
	}

	regions, pErr := parseRegions(page)

	if pErr != nil {
		return nil, pErr
	}

	parts := catalog(p.Items)
	offers, oErr := build(parts, gpus, shapes)

	if oErr != nil {
		return nil, oErr
	}

	transfer, eErr := egress(parts, regions)

	if eErr != nil {
		return nil, eErr
	}

	return &collector.Result{Offers: regional(collector.ExpandGlobal(append(offers, transfer...), regions))}, nil
}

// catalog keys the parts by part number.
func catalog(items []product) map[string]product {
	out := map[string]product{}

	for _, it := range items {
		out[it.PartNumber] = it
	}

	return out
}

// regional names in each composed record's composed_from the components of its own region: a composed shape is built in
// region collector.Global from global component ids, which collector.ExpandGlobal replaces in the record's id alone.
func regional(offers []*model.CloudOffer) []*model.CloudOffer {
	for _, o := range offers {
		if from, ok := o.GetAttrs()[attrComposedFrom]; ok {
			o.Attrs[attrComposedFrom] = strings.ReplaceAll(from, provider+":"+collector.Global+":", provider+":"+o.GetRegion()+":")
		}
	}

	return offers
}

// build prices every series, GPU shape and block volumes in region collector.Global, failing with format_changed when
// fewer than minCoverage of the series or of the GPU shapes resolve to records or fewer than minComposed shapes are
// composed.
func build(parts map[string]product, gpus []gpuRow, shapes map[string]shape) ([]*model.CloudOffer, error) {
	var out []*model.CloudOffer
	resolved, composed := 0, 0

	for _, s := range allSeries {
		offers, oErr := s.offers(parts, shapes)

		if oErr != nil {
			return nil, oErr
		}

		if len(offers) > 0 {
			resolved++
		}

		for _, o := range offers {
			if o.GetAttrs()[attrComposed] == "true" {
				composed++
			}
		}

		out = append(out, offers...)
	}

	if float64(resolved) < minCoverage*float64(len(allSeries)) || composed < minComposed {
		return nil, collector.Fail(collector.ClassFormat)
	}

	gpuOffers, gErr := gpuShapes(gpus, parts, shapes)

	if gErr != nil {
		return nil, gErr
	}

	volume, vErr := blockVolume(parts)

	if vErr != nil {
		return nil, vErr
	}

	return append(append(out, gpuOffers...), volume), nil
}

// blockVolume returns the COMPONENT record of block volume capacity, its price per GB-month per GiB per hour, failing with
// format_changed when the part is missing or priced in another unit.
func blockVolume(parts map[string]product) (*model.CloudOffer, error) {
	p, ok := parts[blockPart]

	if !ok {
		return nil, collector.Fail(collector.ClassFormat)
	}

	stated, rErr := rate(p, blockMetric)

	if rErr != nil {
		return nil, rErr
	}

	statedPrice, fErr := format(stated)

	if fErr != nil {
		return nil, fErr
	}

	// A GiB is 1.073741824 GB, and a month collector.MonthHours hours.
	amount := collector.MonthlyToHourly(new(big.Rat).Mul(stated, big.NewRat(int64(collector.GiB), int64(collector.GB))))
	attrs := map[string]string{"part_number": blockPart, attrStorageType: "block", attrStatedPrice: statedPrice, attrStatedUnit: "GB-month"}

	return componentRecord(collector.Global, blockSKU, "storage_gib", model.Component_COMPONENT_STORAGE_GIB, price(amount), attrs), nil
}

// egress returns the internet egress COMPONENT record of each region: the price per GB of its group's part, per GiB,
// beyond the part's free monthly allowance. A region of no group has none. It fails with format_changed when a part is
// missing, is priced in another unit or other than a free tier followed by a price, or fewer than minCoverage of the
// regions belong to a group.
func egress(parts map[string]product, regions []string) ([]*model.CloudOffer, error) {
	byPrefix := map[string]*model.CloudOffer{}

	for _, g := range egressGroups {
		o, oErr := egressPart(parts, g.part)

		if oErr != nil {
			return nil, oErr
		}

		for _, prefix := range g.prefixes {
			byPrefix[prefix] = o
		}
	}

	var out []*model.CloudOffer

	for _, region := range regions {
		prefix, _, _ := strings.Cut(region, "-")
		o, ok := byPrefix[prefix]

		if !ok {
			continue
		}

		c := proto.CloneOf(o)
		c.Region, c.Id = region, strings.Replace(o.GetId(), ":"+collector.Global+":", ":"+region+":", 1)
		out = append(out, c)
	}

	if float64(len(out)) < minCoverage*float64(len(regions)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// egressPart returns the egress record, in region collector.Global, of an outbound data transfer part, with the group of
// regions it prices as origin.
func egressPart(parts map[string]product, number string) (*model.CloudOffer, error) {
	p, ok := parts[number]
	origin := collector.FirstSubmatch(egressOrigin, strings.TrimSpace(p.DisplayName))

	if !ok || origin == "" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	stated, rErr := rate(p, egressMetric)

	if rErr != nil {
		return nil, rErr
	}

	// Usage is in GB per month, and the priced tier starts where the free one ends. A GiB is 1.073741824 GB.
	free, gib := paidFrom(p), big.NewRat(int64(collector.GiB), int64(collector.GB))
	amount, aErr := format(new(big.Rat).Mul(stated, gib))
	statedPrice, sErr := format(stated)

	if aErr != nil || sErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	attrs := map[string]string{"part_number": number, "origin": origin, attrStatedPrice: statedPrice, attrStatedUnit: "GB"}

	if free.Sign() > 0 {
		from, fErr := format(new(big.Rat).Quo(free, gib))
		allowance, lErr := format(free)

		if fErr != nil || lErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		attrs["tier_from_gib"], attrs["free_allowance"] = from, allowance+" GB per month"
	}

	transfer := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_GIB, Currency: currency, Amount: amount}

	return componentRecord(collector.Global, egressSKU, "egress_gib", model.Component_COMPONENT_EGRESS_GIB, transfer, attrs), nil
}

// paidFrom is where the priced tier of a part rate accepts starts: the greatest lower bound of its USD tiers, 0 when it has
// none.
func paidFrom(p product) *big.Rat {
	out := new(big.Rat)

	for _, l := range p.Localizations {
		if l.CurrencyCode != currency {
			continue
		}

		for _, t := range l.Prices {
			if r := ratOrZero(t.RangeMin); r.Cmp(out) > 0 {
				out = r
			}
		}
	}

	return out
}

// offers returns the records of a series: COMPONENT records when it prices memory apart, else an INSTANCE record per fixed
// shape of its family. It returns none when a part is missing or the documentation lists no shape of the family, and fails
// with format_changed when a part is priced in another unit than expected.
func (s series) offers(parts map[string]product, shapes map[string]shape) ([]*model.CloudOffer, error) {
	ocpu, ok := parts[s.ocpu]
	members := s.shapes(shapes)

	if !ok || len(members) == 0 {
		return nil, nil
	}

	ocpuPrice, oErr := rate(ocpu, ocpuMetric)

	if oErr != nil {
		return nil, oErr
	}

	if s.memory == "" {
		return s.instances(s.ocpu, ocpuPrice, members)
	}

	memory, ok := parts[s.memory]
	nvme, hasNVMe := parts[s.nvme]

	if !ok || (s.nvme != "" && !hasNVMe) {
		return nil, nil
	}

	memoryPrice, mErr := rate(memory, memoryMetric)

	if mErr != nil {
		return nil, mErr
	}

	// An OCPU is s.vcpus vCPUs. Memory is priced per GB ("Gigabyte Per Hour"), and a GiB is 1.073741824 GB.
	priced := []unitPrice{
		{model.Component_COMPONENT_VCPU, "vcpu", s.ocpu, ocpuPrice, big.NewRat(1, s.vcpus), "vcpus_per_ocpu", strconv.FormatInt(s.vcpus, 10)},
		{model.Component_COMPONENT_MEMORY_GIB, "memory_gib", s.memory, memoryPrice, big.NewRat(int64(collector.GiB), int64(collector.GB)), "", ""},
	}

	if s.nvme != "" {
		nvmePrice, nErr := rate(nvme, nvmeMetric)

		if nErr != nil {
			return nil, nErr
		}

		// Local NVMe is priced per TB ("NVMe Terabyte Per Hour"), and a GiB is 0.001073741824 TB.
		priced = append(priced, unitPrice{model.Component_COMPONENT_STORAGE_GIB, "storage_gib", s.nvme, nvmePrice, big.NewRat(int64(collector.GiB), int64(collector.TB)), "", ""})
	}

	names := make([]string, 0, len(members))

	for _, m := range members {
		names = append(names, m.name)
	}

	out := make([]*model.CloudOffer, 0, len(priced)+len(members))
	ids := make([]string, 0, len(priced))

	for _, u := range priced {
		o, cErr := component(s.family, u, strings.Join(names, ","))

		if cErr != nil {
			return nil, cErr
		}

		out = append(out, o)
		ids = append(ids, o.GetId())
	}

	composed, cErr := s.composed(priced, strings.Join(ids, ","), members)

	if cErr != nil {
		return nil, cErr
	}

	return append(out, composed...), nil
}

// composed prices each fixed shape of a series priced per component, whose resources are fixed ("The OCPU and memory
// resources are fixed for bare metal instances"): its OCPUs, GB of memory and, for dense I/O, TB of local NVMe as the
// documentation states them, times the stated price of each, exactly. A shape whose local disk does not parse, and a dense
// I/O shape without one, is left out.
func (s series) composed(priced []unitPrice, from string, members []shape) ([]*model.CloudOffer, error) {
	var out []*model.CloudOffer

	for _, sh := range members {
		if !sh.fixed || !sh.storageKnown || (s.nvme != "" && sh.storageGB <= 0) {
			continue
		}

		// Local NVMe is priced per TB, 1,000 GB.
		units := map[model.Component]*big.Rat{
			model.Component_COMPONENT_VCPU:        exact(sh.ocpus),
			model.Component_COMPONENT_MEMORY_GIB:  exact(sh.memoryGB),
			model.Component_COMPONENT_STORAGE_GIB: new(big.Rat).Quo(exact(sh.storageGB), big.NewRat(int64(collector.TB/collector.GB), 1)),
		}

		amount := new(big.Rat)

		for _, u := range priced {
			amount.Add(amount, new(big.Rat).Mul(u.stated, units[u.component]))
		}

		res := &model.Resources{Vcpu: sh.ocpus * float64(s.vcpus), MemoryGib: collector.GB.GiB(sh.memoryGB), StorageGb: sh.storageGB}
		o, iErr := instance(sh, amount, res, map[string]string{attrComposed: "true", attrComposedFrom: from})

		if iErr != nil {
			return nil, iErr
		}

		out = append(out, o)
	}

	return out, nil
}

// exact is a documented figure as the decimal its float64 prints as: the documentation states OCPUs, memory and disk as
// decimals ("27.2 TB" is 27200 GB, exactly as storage computes it).
func exact(f float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(f, 'f', -1, 64))

	return r
}

// unitPrice is a component of a series: the part's price per unit as stated and the factor that converts it to the
// published unit, and an optional attribute that states the conversion.
type unitPrice struct {
	component model.Component
	qualifier string
	part      string
	stated    *big.Rat
	factor    *big.Rat
	attrKey   string
	attrValue string
}

// shapes returns the shapes the documentation lists of the series' family and kind, VM.<family>.Flex, VM.<family>.<n> and
// BM.<family>.<n>, sorted by name.
func (s series) shapes(shapes map[string]shape) []shape {
	var out []shape

	for _, sh := range shapes {
		kind, rest, _ := strings.Cut(sh.name, ".")
		size, ok := strings.CutPrefix(strings.ToLower(rest), strings.ToLower(s.family)+".")

		if ok && (s.kind == "" || s.kind == kind) && (size == flexSize || integer.MatchString(size)) {
			out = append(out, sh)
		}
	}

	slices.SortFunc(out, func(a, b shape) int { return strings.Compare(a.name, b.name) })

	return out
}

// instances prices each fixed shape of a series priced per OCPU alone: its OCPUs times the OCPU price.
func (s series) instances(part string, ocpuPrice *big.Rat, members []shape) ([]*model.CloudOffer, error) {
	var out []*model.CloudOffer

	for _, sh := range members {
		if !sh.fixed || !sh.storageKnown {
			continue
		}

		res := &model.Resources{Vcpu: sh.ocpus * float64(s.vcpus), MemoryGib: collector.GB.GiB(sh.memoryGB), StorageGb: sh.storageGB}
		o, iErr := instance(sh, new(big.Rat).Mul(ocpuPrice, big.NewRat(int64(sh.ocpus), 1)), res, map[string]string{"part_number": part})

		if iErr != nil {
			return nil, iErr
		}

		out = append(out, o)
	}

	return out, nil
}

// gpuShapes prices each GPU shape of the price list: the price of one GPU times the GPU count, as the price list states
// ("The server price per hour is calculated by multiplying the GPU price per hour by the number of GPUs"). The GPU count,
// model and memory per GPU come from the price list's GPUs cell, the memory per GPU, where the cell states none, from the
// documentation's total GPU memory; OCPUs, CPU memory and local disk from the documentation. It fails with format_changed
// when a shape is listed twice with different parts, a GPU count disagrees with the count the shape name ends with, or
// fewer than minCoverage of the shapes resolve.
func gpuShapes(rows []gpuRow, parts map[string]product, shapes map[string]shape) ([]*model.CloudOffer, error) {
	var out []*model.CloudOffer
	seen := map[string]string{}
	resolved := 0

	for _, r := range rows {
		key := strings.ToLower(r.shape)

		if part, dup := seen[key]; dup {
			if part != r.part {
				return nil, collector.Fail(collector.ClassFormat)
			}

			continue
		}

		seen[key] = r.part
		o, oErr := gpuShape(r, parts, shapes)

		if oErr != nil {
			return nil, oErr
		}

		if o != nil {
			resolved++
			out = append(out, o)
		}
	}

	if float64(resolved) < minCoverage*float64(len(seen)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// gpuShape returns nil when the part or the documented fixed shape is missing.
func gpuShape(r gpuRow, parts map[string]product, shapes map[string]shape) (*model.CloudOffer, error) {
	m := gpuCount.FindStringSubmatch(strings.TrimSpace(r.gpus))

	if m == nil || collector.Number(m[1]) != float64(shapeCount(r.shape)) || shapeCount(r.shape) <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	p, ok := parts[r.part]
	sh, documented := shapes[strings.ToLower(r.shape)]

	if !ok || !documented || !sh.fixed || !sh.storageKnown {
		return nil, nil
	}

	price, pErr := rate(p, gpuMetric)

	if pErr != nil {
		return nil, pErr
	}

	count := shapeCount(r.shape)
	vcpus := int64(x86VCPUs)

	if graceShape.MatchString(sh.name) {
		vcpus = a1VCPUs
	}

	g := &model.Gpu{Model: collector.GPUModel(m[2]), Count: int32(count), VramGb: collector.GB.Each(sh.gpuMemoryGB, float64(count))}

	if g.Model == "" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	if vram := collector.FirstSubmatch(gpuMemory, m[2]); vram != "" {
		g.VramGb = collector.GB.GB(collector.Number(vram))
	}

	gpuPrice, fErr := format(price)

	if fErr != nil {
		return nil, fErr
	}

	res := &model.Resources{Vcpu: sh.ocpus * float64(vcpus), MemoryGib: collector.GB.GiB(sh.memoryGB), StorageGb: sh.storageGB, Gpu: g}

	return instance(sh, new(big.Rat).Mul(price, big.NewRat(count, 1)), res, map[string]string{"part_number": r.part, "gpu_price": gpuPrice})
}

// rate returns the pay-as-you-go price of a part in USD, failing with format_changed when its metric does not match the unit
// expected, it has no USD price, a price of another model, or tiers other than free usage followed by one price. A part
// with usage tiers (Ampere A1: the first 3,000 OCPU hours and 18,000 GB hours of a month are free) is priced at its last
// tier, the price of usage beyond the free allowance, which must be positive.
func rate(p product, metric *regexp.Regexp) (*big.Rat, error) {
	if !metric.MatchString(strings.TrimSpace(p.MetricName)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var tiers []tier

	for _, l := range p.Localizations {
		if l.CurrencyCode == currency {
			tiers = append(tiers, l.Prices...)
		}
	}

	if len(tiers) == 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	slices.SortStableFunc(tiers, func(a, b tier) int { return ratOrZero(a.RangeMin).Cmp(ratOrZero(b.RangeMin)) })
	var last *big.Rat

	for i, t := range tiers {
		v, vErr := decimal.Parse(t.Value.String())

		if vErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		if t.Model != payAsYouGo || (i < len(tiers)-1 && v.Sign() != 0) || (len(tiers) > 1 && t.RangeMin == nil) {
			return nil, collector.Fail(collector.ClassFormat)
		}

		last = v
	}

	if last.Sign() <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return last, nil
}

// ratOrZero is the value of a tier bound, 0 when absent or not a decimal.
func ratOrZero(n *json.Number) *big.Rat {
	if n == nil {
		return new(big.Rat)
	}

	r, pErr := decimal.Parse(n.String())

	if pErr != nil {
		return new(big.Rat)
	}

	return r
}

// component builds the COMPONENT record of a series' unit price, with the part's stated price as an attribute (ocpu_price,
// gb_price or tb_price, by the unit it is stated in) and the shapes it prices.
func component(family string, u unitPrice, shapes string) (*model.CloudOffer, error) {
	amount, aErr := format(new(big.Rat).Mul(u.stated, u.factor))
	stated, sErr := format(u.stated)

	if aErr != nil || sErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	attrs := map[string]string{"part_number": u.part, "shapes": shapes, statedAttrs[u.component]: stated}

	if u.attrKey != "" {
		attrs[u.attrKey] = u.attrValue
	}

	// The only storage a series prices is its shapes' local NVMe.
	if u.component == model.Component_COMPONENT_STORAGE_GIB {
		attrs[attrStorageType] = "local"
	}

	return componentRecord(collector.Global, family, u.qualifier, u.component, price(amount), attrs), nil
}

// componentRecord builds a COMPONENT record, of RESOURCE_CLASS_VM: every component prices VM and bare metal shapes.
func componentRecord(region string, sku string, qualifier string, resource model.Component, p *model.Price, attrs map[string]string) *model.CloudOffer {
	return &model.CloudOffer{
		Id:        provider + ":" + region + ":" + sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: resource,
		Pricing:   &model.CloudOffer_Price{Price: p},
		Attrs:     attrs,
		Source:    ID,
	}
}

// Attributes of the component conventions: a storage component's type, the price and unit the provider states a converted
// amount in, and a composed instance's mark and component ids.
const (
	attrStorageType  = "storage_type"
	attrStatedPrice  = "stated_price"
	attrStatedUnit   = "stated_unit"
	attrComposed     = "composed"
	attrComposedFrom = "composed_from"
)

// statedAttrs name the attribute of a component's price as the products API states it, per OCPU, GB or TB.
var statedAttrs = map[model.Component]string{model.Component_COMPONENT_VCPU: "ocpu_price", model.Component_COMPONENT_MEMORY_GIB: "gb_price", model.Component_COMPONENT_STORAGE_GIB: "tb_price"}

// instance builds the INSTANCE record of a fixed shape: shapes with GPUs are RESOURCE_CLASS_GPU and other bare metal shapes
// (BM.) RESOURCE_CLASS_BAREMETAL. Its OCPUs are an attribute.
func instance(sh shape, amount *big.Rat, res *model.Resources, attrs map[string]string) (*model.CloudOffer, error) {
	a, fErr := format(amount)

	if fErr != nil {
		return nil, fErr
	}

	class, metal := model.ResourceClass_RESOURCE_CLASS_VM, strings.HasPrefix(sh.name, "BM.")
	attrs["ocpus"] = strconv.FormatFloat(sh.ocpus, 'f', -1, 64)

	if metal {
		class = model.ResourceClass_RESOURCE_CLASS_BAREMETAL
		attrs["bare_metal"] = "true"
	}

	if res.GetGpu() != nil {
		class = model.ResourceClass_RESOURCE_CLASS_GPU
	}

	return &model.CloudOffer{
		Id:        provider + ":" + collector.Global + ":" + sh.name + ":on_demand",
		Provider:  provider,
		Region:    collector.Global,
		Sku:       sh.name,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     class,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: price(a)},
		Attrs:     attrs,
		Source:    ID,
	}, nil
}

// format renders a positive exact amount as a decimal, failing with parse_error when it is not positive or not a finite
// decimal of at most 18 places. Every amount is a stated decimal times whole numbers and powers of two and ten, or over two,
// so it is finite.
func format(r *big.Rat) (string, error) {
	a, fErr := decimal.Format(r, r.RatString())

	if fErr != nil || !decimal.Positive(a) {
		return "", collector.Fail(collector.ClassParse)
	}

	return a, nil
}

// price is an on-demand price per hour of an amount format rendered.
func price(amount string) *model.Price {
	return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: amount}
}
