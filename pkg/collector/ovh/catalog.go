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

package ovh

import (
	"encoding/json"
	"math/big"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// consumption marks the hourly flavors of an instance: "b3-8.consumption", and its region-group variants
	// "b3-8.consumption.3AZ", "b3-8.consumption.LZ.EU" or "b3-8.consumption.US-EAST-LZ-DAL-A". "b3-8.monthly.postpaid" is
	// the monthly commitment, left out.
	consumption = ".consumption"
	// hourlyPrices is the description of an hourly pricing; the US catalog gives it interval unit "none". The addresses'
	// hourly pricings are described as hourPrice.
	hourlyPrices = "hourly prices"
	hourPrice    = "price for one hour"
	// hourSuffix ends the planCode an address's hourly addon prices: "publicip.ip.hour.consumption" prices "publicip.ip".
	hourSuffix = ".hour"
	windows    = "windows"
)

// partPrefixes start the planCodes of the addons that price the components the pricing pages list (block storage
// volumes, public and floating IPv4 addresses, outgoing public traffic), which trimCatalog keeps.
var partPrefixes = []string{"volume.", "publicip.", "floatingip.", "bandwidth_instance_out."}

// microCents is how many units of a catalog price make one unit of currency: the API schema (order.catalog.public.Pricing)
// documents price as "Price, in micro-cents", so b3-8's 5120000 is 0.0512 EUR, as the pricing page shows it.
var microCents = big.NewInt(100_000_000)

// catalog is GET /order/catalog/public/cloud, reduced to what the collector reads: the currency and the addons, whose
// planCode, hourly pricing and technical blob describe each instance flavor. Plans and addon families only list planCodes.
type catalog struct {
	Locale struct {
		CurrencyCode string `json:"currencyCode"`
		Subsidiary   string `json:"subsidiary"`
	} `json:"locale"`
	Addons []addon `json:"addons"`
}

type addon struct {
	PlanCode string    `json:"planCode"`
	Pricings []pricing `json:"pricings"`
	Blobs    struct {
		Commercial *commercial `json:"commercial,omitempty"`
		Technical  *technical  `json:"technical,omitempty"`
	} `json:"blobs"`
}

// pricing is one of an addon's pricings. Tiered pricings apply from their quantity's min: outgoing traffic in Singapore and
// Sydney is priced 0 from 1 to 1024 (GiB) and 1000000 from 1025.
type pricing struct {
	Capacities   []string `json:"capacities"`
	Commitment   int64    `json:"commitment"`
	Description  string   `json:"description"`
	Interval     int64    `json:"interval"`
	IntervalUnit string   `json:"intervalUnit"`
	Price        int64    `json:"price"`
	Quantity     quantity `json:"quantity"`
	Type         string   `json:"type"`
}

type quantity struct {
	Min int64 `json:"min,omitempty"`
}

// commercial is an addon's commercial blob, of which the collector reads the unit its price is per: "GiB*h" for a volume
// (per GiB per hour), "GiB" for traffic; the addresses state none.
type commercial struct {
	Price struct {
		Unit string `json:"unit,omitempty"`
	} `json:"price"`
}

// technical is a flavor's specs. The API schema states the unit of a size beside it: memory "Size of the RAM in Gb" unless
// sizeUnit says otherwise (the metal flavors' "GiB"), disk "Disk capacity in Gb"; GPU memory is a memory blob. "Gb" is read
// as GB, gigabytes: the pricing pages state the same figures in GB ("8 GB", "400 GB NVMe", "1x L4 (24 GB GDDR6)").
type technical struct {
	CPU struct {
		Cores   float64 `json:"cores"`
		Threads float64 `json:"threads,omitempty"`
	} `json:"cpu"`
	Memory  size     `json:"memory"`
	Storage *disks   `json:"storage,omitempty"`
	NVMe    *disks   `json:"nvme,omitempty"`
	GPU     *gpuSpec `json:"gpu,omitempty"`
	OS      struct {
		Family string `json:"family"`
	} `json:"os"`
}

type size struct {
	Size     float64 `json:"size"`
	SizeUnit string  `json:"sizeUnit,omitempty"`
}

type disks struct {
	Disks []disk `json:"disks"`
}

type disk struct {
	Capacity float64 `json:"capacity"`
	Number   float64 `json:"number,omitempty"`
	SizeUnit string  `json:"sizeUnit,omitempty"`
}

type gpuSpec struct {
	Model  string `json:"model"`
	Number int32  `json:"number"`
	Memory size   `json:"memory"`
}

// hourly returns the addon's on-demand price per hour in micro-cents, or 0 when it has none: its first paid pricing
// described as hourly, as every instance flavor's is.
func (a addon) hourly() int64 {
	for _, p := range a.paid() {
		if p.Description == hourlyPrices {
			return p.Price
		}
	}

	return 0
}

// rate returns the addon's on-demand price in micro-cents (per hour, or per unit consumed in the hour), or 0 when it has
// none: its first paid pricing, the hourly price of a flavor.
func (a addon) rate() int64 {
	if p := a.paid(); len(p) > 0 {
		return p[0].Price
	}

	return 0
}

// paid returns the addon's positive on-demand pricings: consumption pricings described as hourly (or, for an address, as
// the price for one hour), without commitment, per one hour (the FR catalog's flavors) or with interval unit "none" (the
// US catalog's flavors, and every component).
func (a addon) paid() []pricing {
	var out []pricing

	for _, p := range a.Pricings {
		perHour := (p.IntervalUnit == "hour" && p.Interval == 1) || p.IntervalUnit == "none"

		if p.Type == "consumption" && (p.Description == hourlyPrices || p.Description == hourPrice) && p.Commitment == 0 && perHour && p.Price > 0 {
			out = append(out, p)
		}
	}

	return out
}

// unit is the unit the addon's commercial blob states its price per, "" when it states none.
func (a addon) unit() string {
	if a.Blobs.Commercial == nil {
		return ""
	}

	return a.Blobs.Commercial.Price.Unit
}

// isPart reports whether the addon is the paid hourly pricing of a component the pricing pages list.
func (a addon) isPart() bool {
	return strings.Contains(a.PlanCode, consumption) && a.rate() > 0 && slices.ContainsFunc(partPrefixes, func(p string) bool { return strings.HasPrefix(a.PlanCode, p) })
}

// baseCode returns the planCode an hourly addon prices and its variant, "" for the base pricing: "b3-8.consumption.LZ.EU"
// prices b3-8 in variant LZ.EU, "publicip.ip.hour.consumption" prices publicip.ip.
func baseCode(code string) (string, string) {
	base, variant, _ := strings.Cut(code, consumption)

	return strings.TrimSuffix(base, hourSuffix), strings.TrimPrefix(variant, ".")
}

// isFlavor reports whether the addon is the hourly, Linux pricing of an instance flavor with specs.
func (a addon) isFlavor() bool {
	t := a.Blobs.Technical

	return strings.Contains(a.PlanCode, consumption) && a.hourly() > 0 && t != nil && t.OS.Family != windows && (t.CPU.Cores > 0 || t.CPU.Threads > 0)
}

// flavors indexes the catalog's flavor addons by the planCode they price, the part before ".consumption".
func (c *catalog) flavors() map[string][]addon {
	out := map[string][]addon{}

	for _, a := range c.Addons {
		if !a.isFlavor() {
			continue
		}

		base, _ := baseCode(a.PlanCode)
		out[base] = append(out[base], a)
	}

	return out
}

// parts indexes the catalog's component addons by the planCode they price (see baseCode).
func (c *catalog) parts() map[string][]addon {
	out := map[string][]addon{}

	for _, a := range c.Addons {
		if !a.isPart() {
			continue
		}

		base, _ := baseCode(a.PlanCode)
		out[base] = append(out[base], a)
	}

	return out
}

// amount renders a price in micro-cents as a decimal amount of currency.
func amount(price int64) (string, error) {
	s, fErr := decimal.Format(new(big.Rat).SetFrac(big.NewInt(price), microCents), "")

	if fErr != nil {
		return "", collector.Fail(collector.ClassParse)
	}

	return s, nil
}

// resources returns the flavor's resources and class, or nil when it lacks vCPUs or memory or a stated unit is unknown. A
// metal flavor's vCPUs are its hardware threads (bm-s1: 4 cores, 8 threads), as for other providers' bare metal. Storage is
// the local disks plus the NVMe disks of the IOPS flavors, each capacity times its number of disks.
func (t *technical) resources(metal bool) (*model.Resources, model.ResourceClass) {
	class := model.ResourceClass_RESOURCE_CLASS_VM
	vcpu := t.CPU.Cores

	if metal {
		class = model.ResourceClass_RESOURCE_CLASS_BAREMETAL
	}

	if t.CPU.Threads > 0 {
		vcpu = t.CPU.Threads
	}

	memUnit, mOK := unitOf(t.Memory.SizeUnit)

	if !mOK {
		return nil, class
	}

	res := &model.Resources{Vcpu: vcpu, MemoryGib: memUnit.GiB(t.Memory.Size)}

	if res.GetVcpu() <= 0 || res.GetMemoryGib() <= 0 {
		return nil, class
	}

	for _, set := range []*disks{t.Storage, t.NVMe} {
		if set == nil {
			continue
		}

		for _, d := range set.Disks {
			u, dOK := unitOf(d.SizeUnit)

			if !dOK {
				return nil, class
			}

			res.StorageGb += u.GB(d.Capacity * max(d.Number, 1))
		}
	}

	if t.GPU == nil || t.GPU.Number <= 0 {
		return res, class
	}

	gpuUnit, gOK := unitOf(t.GPU.Memory.SizeUnit)
	name := collector.GPUModel(strings.ReplaceAll(t.GPU.Model, "-", " "))

	if !gOK || name == "" {
		return nil, class
	}

	res.Gpu = &model.Gpu{Model: name, Count: t.GPU.Number, VramGb: gpuUnit.GB(t.GPU.Memory.Size)}

	return res, model.ResourceClass_RESOURCE_CLASS_GPU
}

// unitOf is the unit a size states, GB when it states none (see technical).
func unitOf(sizeUnit string) (collector.Unit, bool) {
	if sizeUnit == "" {
		return collector.GB, true
	}

	return collector.ParseUnit(sizeUnit)
}

// trimCatalog keeps the catalog's locale, its hourly Linux flavor addons and its component addons.
func trimCatalog(body []byte) ([]byte, error) {
	var c catalog

	if err := json.Unmarshal(body, &c); err != nil {
		return nil, err
	}

	c.Addons = slices.DeleteFunc(c.Addons, func(a addon) bool { return !a.isFlavor() && !a.isPart() })

	return json.Marshal(c)
}
