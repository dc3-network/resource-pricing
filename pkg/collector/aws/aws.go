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

// Package aws collects Linux on-demand EC2 instance prices from the public, unauthenticated JSON the EC2 On-Demand pricing
// page loads: one file per location, with each instance type's hourly price, vCPUs and memory. The GPUs of GPU instances
// come from the EC2 instance type documentation and, for types it lacks, the AWS Batch and Deep Learning AMI guides (see
// docs.go); GPU instances none of them describe are left out.
package aws

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// The pricing page (https://aws.amazon.com/ec2/pricing/on-demand/) embeds the "ec2/on-demand-plan" component, whose
// configuration (c0.b0.p.awsstatic.com/configurations/aws/ec2/on-demand-plan.json) names the plan path below and labels
// its price column "On-Demand hourly rate". The plan's metadata lists its locations; the page's shared locations index maps
// each location name to its code and type. Neither is documented.
const (
	// ID is the source registry id.
	ID           = "aws"
	provider     = "aws"
	host         = "b0.p.awsstatic.com"
	plan         = "ec2-ondemand-without-sec-sel"
	planURL      = "https://" + host + "/pricing/2.0/meteredUnitMaps/ec2/USD/current/" + plan + "/"
	metadataURL  = planURL + "metadata.json"
	locationsURL = "https://" + host + "/locations/1.0/aws/current/locations.json"
	currency     = "USD"
	// The page's operating system selector; its files hold Linux rows only, which are filtered again per row.
	osSelector = "Linux"
	// onDemandTerm is the offer term code of EC2 on-demand rates, the middle part of a row's rateCode (sku.term.rate).
	onDemandTerm = "JRTCKXETXF"
	gpuFamily    = "GPU instance"
)

// Location types published, with the attrs.location_type of their offers. A Local Zone's code is its network border group
// (us-east-1-atl-1), as the Local Zones guide lists it. Wavelength Zones are left out: their codes in the locations index are
// the Price List's region codes (ap-northeast-1-wl1-kix1), which are neither the zone names and network border groups the
// Wavelength guide and ip-ranges.json list (ap-northeast-1-wl1-kix-wlz-1) nor the zone IDs (apne1-wl1-kix-wlz1), and no
// rule maps one to the other: Boston is us-east-1-wl1 (us-east-1-wl1-bos-wlz-1), Lenexa us-east-1-wl1-foe1
// (us-east-1-foe-wlz-1), Casablanca eu-west-3-wl1-cmn1 (eu-west-3-cmn-wlz-1a).
var locationTypes = map[string]string{"AWS Region": "", "AWS Local Zone": "local_zone"}

// Sanity floors that catch a change of upstream format: today the plan lists 75 regions and Local Zones (37 + 38), the
// smallest region file holds 251 instance types, and a run reads 25,593 rows and yields 25,549 offers of 1,408 instance
// types (the rest are GPU instances no guide describes). The region-file floor allows for a newly launched region.
const (
	minLocations     = 60
	minRegionOffers  = 50
	minOffers        = 20000
	minInstanceTypes = 1000
	minCoverage      = 0.95
)

var (
	// regionCode matches region and zone group codes such as eu-west-3 and us-east-1-atl-1, never "global".
	regionCode   = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)+$`)
	instanceType = regexp.MustCompile(`^[a-z0-9-]+\.[a-z0-9-]+$`)
	memory       = regexp.MustCompile(`^([0-9][0-9,]*(?:\.[0-9]+)?) GiB$`)
)

func init() {
	collector.Register(ID, New)
}

type Collector struct {
	client *collector.HTTPClient
}

func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

type manifest struct {
	CurrencyCode string `json:"currencyCode"`
	Source       string `json:"source"`
}

type metadata struct {
	Manifest         manifest `json:"manifest"`
	RegionAttributes struct {
		Location []string `json:"Location"`
	} `json:"regionAttributes"`
}

type location struct {
	Name string `json:"name"`
	Code string `json:"code"`
	Type string `json:"type"`
}

// priceFile is one location's file: its rows keyed by location name, then by a row key.
type priceFile struct {
	Manifest manifest                  `json:"manifest"`
	Regions  map[string]map[string]row `json:"regions"`
}

type row struct {
	RateCode        string `json:"rateCode"`
	Price           string `json:"price"`
	Location        string `json:"Location"`
	InstanceFamily  string `json:"Instance Family"`
	InstanceType    string `json:"Instance Type"`
	VCPU            string `json:"vCPU"`
	Memory          string `json:"Memory"`
	OperatingSystem string `json:"Operating System"`
	PreInstalledSW  string `json:"Pre Installed S/W"`
	LicenseModel    string `json:"License Model"`
}

// Collect reads the instance type documentation, then every region and Local Zone file in region code order.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	accels, aErr := c.fetchDocs(ctx)

	if aErr != nil {
		return nil, aErr
	}

	locs, lErr := c.locations(ctx)

	if lErr != nil {
		return nil, lErr
	}

	offers := []*model.CloudOffer{}
	seen := map[string]bool{}
	types := map[string]bool{}
	rows, capped := 0, false

	for i, loc := range locs {
		got, n, fErr := c.locationOffers(ctx, loc, accels)

		if fErr != nil {
			return nil, fErr
		}

		for _, o := range got {
			if seen[o.GetId()] {
				return nil, collector.Fail(collector.ClassFormat)
			}

			seen[o.GetId()] = true
			types[o.GetSku()] = true
		}

		offers = append(offers, got...)
		rows += n

		if c.client.PageCapReached(i + 1) {
			capped = i+1 < len(locs)

			break
		}
	}

	if err := checkTotals(len(offers), len(types), rows, capped); err != nil {
		return nil, err
	}

	return &collector.Result{Offers: offers}, nil
}

// checkTotals fails with format_changed when fewer than minCoverage of the rows became offers, or a full run yields
// implausibly few offers or instance types. Fixture recording and replay read a few locations only (capped), so the
// run-wide floors apply to full runs.
func checkTotals(offers int, types int, rows int, capped bool) error {
	if float64(offers) < minCoverage*float64(rows) {
		return collector.Fail(collector.ClassFormat)
	}

	if !capped && (offers < minOffers || types < minInstanceTypes) {
		return collector.Fail(collector.ClassFormat)
	}

	return nil
}

// locations returns the plan's regions and Local Zones, sorted by code. A plan location the index does not map, or maps
// to another type, is left out; the floor catches an index that stops mapping them.
func (c *Collector) locations(ctx context.Context) ([]location, error) {
	var md metadata

	if err := c.client.GetJSON(ctx, metadataURL, nil, &md); err != nil {
		return nil, err
	}

	var index map[string]location

	if err := c.client.GetJSON(ctx, locationsURL, nil, &index); err != nil {
		return nil, err
	}

	if md.Manifest.CurrencyCode != currency || md.Manifest.Source != plan {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var out []location
	codes := map[string]bool{}

	for _, name := range md.RegionAttributes.Location {
		loc, ok := index[name]

		if _, kept := locationTypes[loc.Type]; !ok || !kept {
			continue
		}

		if loc.Name != name || !regionCode.MatchString(loc.Code) || codes[loc.Code] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		codes[loc.Code] = true
		out = append(out, loc)
	}

	if len(out) < minLocations {
		return nil, collector.Fail(collector.ClassFormat)
	}

	slices.SortFunc(out, func(a location, b location) int {
		return strings.Compare(a.Code, b.Code)
	})

	return out, nil
}

// locationURL is the Linux file of a location; the name is one path segment ("EU (Paris)" becomes "EU%20%28Paris%29").
func locationURL(name string) string {
	return planURL + url.PathEscape(name) + "/" + osSelector + "/index.json"
}

// locationOffers returns the offers of one location and the number of rows its file holds. A missing file fails the source:
// the plan's metadata lists only locations it has files for.
func (c *Collector) locationOffers(ctx context.Context, loc location, accels map[string]accelerator) ([]*model.CloudOffer, int, error) {
	var f priceFile

	if err := c.client.GetJSON(ctx, locationURL(loc.Name), nil, &f); err != nil {
		return nil, 0, err
	}

	rows, ok := f.Regions[loc.Name]

	if f.Manifest.CurrencyCode != currency || !ok {
		return nil, 0, collector.Fail(collector.ClassFormat)
	}

	// Row keys are not stable identifiers; sorting them keeps the output independent of map order.
	keys := slices.Sorted(maps.Keys(rows))
	offers := make([]*model.CloudOffer, 0, len(rows))

	for _, k := range keys {
		o, oErr := offer(rows[k], loc, accels)

		if oErr != nil {
			return nil, 0, oErr
		}

		if o != nil {
			offers = append(offers, o)
		}
	}

	if loc.Type == "AWS Region" && len(offers) < minRegionOffers {
		return nil, 0, collector.Fail(collector.ClassFormat)
	}

	return offers, len(rows), nil
}

// offer converts a row, or returns nil for a row outside the dataset: not a Linux on-demand rate without pre-installed
// software, from another location, unpriced, or without vCPUs, memory or (for a GPU instance) documented GPUs. Rows carry no
// tenancy; the plan's rates are the Price List's shared-tenancy ones (every eu-west-3 rate code and price matched on 2026-12-17).
func offer(r row, loc location, accels map[string]accelerator) (*model.CloudOffer, error) {
	_, term, _ := strings.Cut(r.RateCode, ".")

	if r.OperatingSystem != osSelector || r.PreInstalledSW != "NA" || r.LicenseModel != "No License required" || !strings.HasPrefix(term, onDemandTerm+".") || r.Location != loc.Name || !instanceType.MatchString(r.InstanceType) {
		return nil, nil
	}

	amount, aErr := decimal.Normalize(r.Price)

	if aErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	vcpu, mem := parseVCPU(r.VCPU), parseMemory(r.Memory)

	if !decimal.Positive(amount) || vcpu <= 0 || mem <= 0 {
		return nil, nil
	}

	o := &model.CloudOffer{
		Id:        provider + ":" + loc.Code + ":" + r.InstanceType + ":on_demand:linux",
		Provider:  provider,
		Region:    loc.Code,
		Sku:       r.InstanceType,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: &model.Resources{Vcpu: vcpu, MemoryGib: mem},
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: amount}},
		Attrs:     map[string]string{"os": "linux", "tenancy": "shared", "instance_family": r.InstanceFamily},
		Source:    ID,
	}

	if t := locationTypes[loc.Type]; t != "" {
		o.Attrs["location_type"] = t
	}

	a, documented := accels[r.InstanceType]

	if !documented && r.InstanceFamily == gpuFamily {
		a, documented = productAccelerator(r.InstanceType, vcpu)
	}

	switch {
	case r.InstanceFamily == gpuFamily:
		g := a.gpu()

		if g == nil {
			return nil, nil
		}

		o.Class = model.ResourceClass_RESOURCE_CLASS_GPU
		o.Resources.Gpu = g
	case documented:
		// Inferentia, Trainium, Gaudi, FPGA and media accelerators are not GPUs: the offer stays a VM and names them.
		o.Attrs["accelerator"] = a.name
		o.Attrs["accelerator_count"] = strconv.FormatFloat(a.count, 'f', -1, 64)
	}

	if _, size, _ := strings.Cut(r.InstanceType, "."); o.Class == model.ResourceClass_RESOURCE_CLASS_VM && strings.HasPrefix(size, "metal") {
		o.Class = model.ResourceClass_RESOURCE_CLASS_BAREMETAL
	}

	return o, nil
}

// TrimFixture keeps only what the collector reads, so the location files fit in fixtures: the manifest and each row's read
// fields, without the page's display sets. The documentation and the location indexes are recorded as they are.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if req.URL.Host != host || !strings.HasSuffix(req.URL.Path, "/"+osSelector+"/index.json") {
		return body, nil
	}

	var f priceFile

	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&f); err != nil {
		return nil, err
	}

	return json.Marshal(f)
}

// parseVCPU parses a vCPU count such as "192"; anything else is 0.
func parseVCPU(s string) float64 {
	n, pErr := strconv.Atoi(strings.TrimSpace(s))

	if pErr != nil || n < 0 {
		return 0
	}

	return float64(n)
}

// parseMemory parses a memory size such as "1536 GiB", "0.5 GiB" or "1,024 GiB"; anything else is 0.
func parseMemory(s string) float64 {
	m := memory.FindStringSubmatch(strings.TrimSpace(s))

	if m == nil {
		return 0
	}

	f, pErr := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)

	if pErr != nil {
		return 0
	}

	return f
}
