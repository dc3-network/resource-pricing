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
// page loads: one file per location, with each instance type's hourly price, vCPUs, memory and local storage. The GPUs of GPU instances
// come from the EC2 instance type documentation and, for types it lacks, the AWS Batch and Deep Learning AMI guides (see
// docs.go); GPU instances none of them describe are left out. EBS volume, internet egress and public IPv4 prices come from
// the price maps the pricing pages load (see components.go).
package aws

import (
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
	planURL      = mapsURL + "ec2/" + currency + "/current/" + plan + "/"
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
// smallest region file holds 251 instance types, and a run reads 25,593 rows, every one of which becomes an offer (of 1,413
// instance types) with a Storage value that parses. The region-file floor allows for a newly launched region. A Storage
// value that does not parse drops only that offer's storage, so one new phrasing does not stop the source, but more than
// maxOddStorage of the offers means the field changed format and fails it.
const (
	minLocations     = 60
	minRegionOffers  = 50
	minOffers        = 20000
	minInstanceTypes = 1000
	minCoverage      = 0.95
	maxOddStorage    = 0.01
)

var (
	// regionCode matches region and zone group codes such as eu-west-3 and us-east-1-atl-1, never "global".
	regionCode   = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)+$`)
	instanceType = regexp.MustCompile(`^[a-z0-9-]+\.[a-z0-9-]+$`)
	memory       = regexp.MustCompile(`^([0-9][0-9,]*(?:\.[0-9]+)?) GiB$`)
	// storage matches local instance storage as rows state it: "1 x 1900 NVMe SSD", "2 X 900 GB NVMe SSD", "2x3800 GB NVMe
	// SSD", "6 x 3750GB", "24 x 14000 HDD", "900 GB NVMe SSD".
	storage = regexp.MustCompile(`^(?:([1-9][0-9]*)\s*[xX]\s*)?([0-9][0-9,]*(?:\.[0-9]+)?)\s*(?:GB)?(?:\s+(?:NVMe SSD|NVMe|SSD|HDD))?$`)
)

// ebsOnly is the Storage value of an instance type without local storage.
const ebsOnly = "EBS only"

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

// valid reports whether a manifest is the plan's, in its currency.
func (m manifest) valid() bool {
	return m.CurrencyCode == currency && m.Source == plan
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
	Storage         string `json:"Storage"`
	OperatingSystem string `json:"Operating System"`
	PreInstalledSW  string `json:"Pre Installed S/W"`
	LicenseModel    string `json:"License Model"`
}

// Collect reads the instance type documentation and the component price maps, then every region and Local Zone file in
// region code order, adding each location's component records to its instances.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	accels, aErr := c.fetchDocs(ctx)

	if aErr != nil {
		return nil, aErr
	}

	locs, lErr := c.locations(ctx)

	if lErr != nil {
		return nil, lErr
	}

	cm, mErr := c.fetchComponents(ctx)

	if mErr != nil {
		return nil, mErr
	}

	offers := []*model.CloudOffer{}
	seen := map[string]bool{}
	types := map[string]bool{}
	total, capped := tally{}, false
	parts := componentCounts{}

	for i, loc := range locs {
		got, t, fErr := c.locationOffers(ctx, loc, accels)

		if fErr != nil {
			return nil, fErr
		}

		for _, o := range got {
			types[o.GetSku()] = true
		}

		comps, n, cErr := cm.components(loc)

		if cErr != nil {
			return nil, cErr
		}

		got = append(got, comps...)

		for _, o := range got {
			if seen[o.GetId()] {
				return nil, collector.Fail(collector.ClassFormat)
			}

			seen[o.GetId()] = true
		}

		offers = append(offers, got...)
		total.rows += t.rows
		total.oddStorage += t.oddStorage
		parts = parts.add(n)

		if c.client.PageCapReached(i + 1) {
			capped = i+1 < len(locs)

			break
		}
	}

	if err := checkTotals(len(offers)-parts.total(), len(types), total, capped); err != nil {
		return nil, err
	}

	if err := checkComponents(parts, capped); err != nil {
		return nil, err
	}

	return &collector.Result{Offers: offers}, nil
}

// tally counts the rows of location files and the offers whose Storage value did not parse.
type tally struct {
	rows       int
	oddStorage int
}

// checkTotals fails with format_changed when fewer than minCoverage of the rows became offers, more than maxOddStorage of
// the offers have a Storage value that does not parse, or a full run yields implausibly few offers or instance types.
// Fixture recording and replay read a few locations only (capped), so the run-wide floors apply to full runs.
func checkTotals(offers int, types int, t tally, capped bool) error {
	if float64(offers) < minCoverage*float64(t.rows) || float64(t.oddStorage) > maxOddStorage*float64(offers) {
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

	if !md.Manifest.valid() {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var index map[string]location

	if err := c.client.GetJSON(ctx, locationsURL, nil, &index); err != nil {
		return nil, err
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

// locationOffers returns the offers of one location and a tally of its file. A missing file fails the source: the plan's
// metadata lists only locations it has files for.
func (c *Collector) locationOffers(ctx context.Context, loc location, accels map[string]accelerator) ([]*model.CloudOffer, tally, error) {
	var f priceFile

	if err := c.client.GetJSON(ctx, locationURL(loc.Name), nil, &f); err != nil {
		return nil, tally{}, err
	}

	rows, ok := f.Regions[loc.Name]

	if !f.Manifest.valid() || !ok {
		return nil, tally{}, collector.Fail(collector.ClassFormat)
	}

	// Row keys are not stable identifiers; sorting them keeps the output independent of map order. Since 2026-12-28 every row is
	// listed twice, under a descriptive key ("c5 24xlarge Africa Cape Town Linux") and under its RegionlessRateCode, so a row
	// identical to one already read is skipped; two rows that differ but price one instance type still publish one id twice.
	keys := slices.Sorted(maps.Keys(rows))
	offers := make([]*model.CloudOffer, 0, len(rows))
	read := make(map[row]bool, len(rows))
	t := tally{}

	for _, k := range keys {
		if read[rows[k]] {
			continue
		}

		read[rows[k]] = true
		t.rows++
		o, oErr := offer(rows[k], loc, accels)

		if oErr != nil {
			return nil, tally{}, oErr
		}

		if o == nil {
			continue
		}

		offers = append(offers, o)

		if _, parsed := parseStorage(rows[k].Storage); !parsed {
			t.oddStorage++
		}
	}

	if loc.Type == "AWS Region" && len(offers) < minRegionOffers {
		return nil, tally{}, collector.Fail(collector.ClassFormat)
	}

	return offers, t, nil
}

// offer converts a row, or returns nil for a row outside the dataset: not a Linux on-demand rate without pre-installed
// software, from another location, unpriced, or without vCPUs, memory or (for a GPU instance) documented GPUs. Rows carry no
// tenancy; the plan's rates are the Price List's shared-tenancy ones (every eu-west-3 rate code and price matched on 2026-12-17).
// A Storage value that does not parse leaves storage_gb unset (locationOffers counts it).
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
	disk, _ := parseStorage(r.Storage)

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
		Resources: &model.Resources{Vcpu: vcpu, MemoryGib: mem, StorageGb: disk},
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

		// Per accelerator, in GiB: the documentation states these accelerators' memory in GiB (see sizeGB).
		if a.memoryGB > 0 {
			o.Attrs["accelerator_memory_gib"] = strconv.FormatFloat(collector.GiB.In(a.memoryGB), 'f', -1, 64)
		}
	}

	if _, instanceSize, _ := strings.Cut(r.InstanceType, "."); o.Class == model.ResourceClass_RESOURCE_CLASS_VM && strings.HasPrefix(instanceSize, "metal") {
		o.Class = model.ResourceClass_RESOURCE_CLASS_BAREMETAL
	}

	return o, nil
}

// TrimFixture keeps only what the collector reads, so the location files and price maps fit in fixtures: the manifest and
// each row's read fields, without the page's display sets, and each price map's read rows. The documentation and the
// location indexes are recorded as they are.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if read := mapSpecFor(req); read != nil {
		return trimMap(body, read)
	}

	if req.URL.Host != host || !strings.HasSuffix(req.URL.Path, "/"+osSelector+"/index.json") {
		return body, nil
	}

	var f priceFile

	if err := json.Unmarshal(body, &f); err != nil {
		return nil, collector.Fail(collector.ClassDecode)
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

// parseMemory parses a memory size such as "1536 GiB", "0.5 GiB" or "1,024 GiB"; anything else is 0. The Price List states
// memory in GiB, the published unit, so it is kept as stated.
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

// parseStorage returns the local instance storage of a Storage value, the disk count times the disk size, and whether the
// value parsed: "EBS only" is 0, "2 x 900 GB NVMe SSD" 1,800 and "900 GB NVMe SSD" 900. AWS states disk sizes in GB, with
// or without the unit (the instance type documentation gives the same volumes as "2 x 1900 GB"), so the size is in GB as
// stated, with no conversion.
func parseStorage(s string) (float64, bool) {
	v := strings.TrimSpace(s)

	if v == ebsOnly {
		return 0, true
	}

	m := storage.FindStringSubmatch(v)

	if m == nil {
		return 0, false
	}

	disks, each := 1.0, collector.Number(m[2])

	if m[1] != "" {
		disks = collector.Number(m[1])
	}

	if each <= 0 {
		return 0, false
	}

	return collector.GB.GB(disks * each), true
}
