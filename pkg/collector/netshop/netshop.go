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

// Package netshop collects NetShop ISP's Cyprus VPS and dedicated server list prices from its public website
// (netshop-isp.com.cy), whose Cyprus VPS hosting and Cyprus dedicated servers pages embed their plans as page data (see
// page.go). NetShop sells monthly only, in EUR, and its terms state that "All prices quoted on our Website ... are exclusive
// of VAT". The order portal (my.netshop-isp.com.cy) disallows every robot and is never read.
package netshop

import (
	"context"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID           = "netshop"
	provider     = "netshop"
	host         = "netshop-isp.com.cy"
	vpsURL       = "https://" + host + "/virtual-servers/cyprus/"
	dedicatedURL = "https://" + host + "/dedicated-servers/cyprus/"
	currency     = "EUR"
	maxPageBytes = 8 << 20
	// country is the location of a plan sold in Cyprus; the pages list no other today.
	country = "Cyprus"
	// vcpuName is the cpuName of a VPS plan, whose cpuCount is its vCPUs.
	vcpuName = "vCPU"
	// linux is the operating system every published plan must offer; a dedicated plan states none.
	linux = "Linux"
	// epyc names the AMD EPYC processors, the only ones whose threads per core are known (see dedicatedResources).
	epyc = "EPYC"
	// threadsPerCore is the hardware threads of an AMD EPYC core: every EPYC has simultaneous multithreading with two threads
	// per core, per AMD's processor specifications.
	threadsPerCore = 2
)

// Sanity floors that catch a change of upstream format: today the VPS page lists 11 plans and the dedicated servers page 32
// (10 Intel, 22 AMD EPYC), which yield 77 records in the 5 Cyprus data centres.
const (
	minVPS       = 8
	minDedicated = 20
	minOffers    = 50
)

// sites maps the data centres a plan's hostingLocation names, as NetShop's Cyprus data centres page codes them, to their
// DC3 Latency Atlas regions.
var sites = map[string]string{
	"LCA1": "cy-larnaca-lca1-netshop",
	"NIC1": "cy-nicosia-nic1",
	"NIC2": "cy-strovolos-nic2",
	"NIC3": "cy-strovolos-nic3",
	"PAF1": "cy-paphos-paf1",
}

// cpuMarks are the trademark signs the pages write in processor names ("AMD EPYC™ 7261", "Intel® Xeon®").
var cpuMarks = strings.NewReplacer("™", "", "®", "")

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for NetShop ISP.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a NetShop ISP collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// Collect emits one on-demand record per Cyprus VPS plan in every Cyprus data centre, one per AMD EPYC dedicated server
// plan in the data centre it states, or in every one when it states none, and the additional IPv4 address component (see
// components.go).
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	pages := map[string][]byte{}
	props := map[string]pageProps{}

	for _, u := range []string{vpsURL, dedicatedURL} {
		body, gErr := c.client.GetBytes(ctx, u, nil, maxPageBytes)

		if gErr != nil {
			return nil, gErr
		}

		p, pErr := pagePlans(body)

		if pErr != nil {
			return nil, pErr
		}

		pages[u], props[u] = body, p
	}

	res, oErr := offers(props[vpsURL].Plans, slices.Concat(props[dedicatedURL].DedicatedPlans, props[dedicatedURL].AMDPlans))

	if oErr != nil {
		return nil, oErr
	}

	ipv4, iErr := ipv4Price(pages[vpsURL])

	if iErr != nil {
		return nil, iErr
	}

	parts, cErr := components(ipv4)

	if cErr != nil {
		return nil, cErr
	}

	res.Offers = append(res.Offers, parts...)

	return res, nil
}

// offers builds the records of the VPS and dedicated plans, failing with format_changed when too few plans are listed or
// records result, a listed plan does not parse, names an unknown data centre, or two plans share an id.
func offers(vps []plan, dedicated []plan) (*collector.Result, error) {
	if len(vps) < minVPS || len(dedicated) < minDedicated {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var out []*model.CloudOffer

	seen := map[string]bool{}

	for _, group := range []struct {
		plans []plan
		class model.ResourceClass
	}{{vps, model.ResourceClass_RESOURCE_CLASS_VM}, {dedicated, model.ResourceClass_RESOURCE_CLASS_BAREMETAL}} {
		for _, p := range group.plans {
			if !sold(p) {
				continue
			}

			o, oErr := offer(p, group.class)

			if oErr != nil {
				return nil, oErr
			}

			// An Intel plan, whose threads the page does not state.
			if o == nil {
				continue
			}

			if seen[o.GetId()] {
				return nil, collector.Fail(collector.ClassFormat)
			}

			seen[o.GetId()] = true
			out = append(out, o)
		}
	}

	out = collector.ExpandGlobal(out, regions())

	if len(out) < minOffers {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Offers: out}, nil
}

// sold reports whether a plan is shown, sold now, in Cyprus and with Linux.
func sold(p plan) bool {
	return p.Visible && !p.Soon && p.Location == country && (p.OperatingSystem == "" || slices.Contains(strings.Split(strings.ReplaceAll(p.OperatingSystem, " ", ""), ","), linux))
}

// regions returns the Atlas regions of NetShop's Cyprus data centres, sorted.
func regions() []string {
	out := make([]string, 0, len(sites))

	for _, r := range sites {
		out = append(out, r)
	}

	slices.Sort(out)

	return out
}

// offer returns the record of plan p, or nil for a dedicated plan whose processor is not an AMD EPYC. It fails with
// format_changed when the plan has no name, its specs or price do not parse, or it names an unknown data centre.
func offer(p plan, class model.ResourceClass) (*model.CloudOffer, error) {
	sku := strings.Join(strings.Fields(p.Name), "-")
	region, rOk := site(p.HostingLocation)
	attrs := map[string]string{}

	if !rOk || sku == "" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var res *model.Resources

	if class == model.ResourceClass_RESOURCE_CLASS_VM {
		r, ok := vpsResources(p)

		if !ok {
			return nil, collector.Fail(collector.ClassFormat)
		}

		res = r
	} else {
		cpu := strings.Join(strings.Fields(cpuMarks.Replace(p.CPUName)), " ")

		if !strings.Contains(strings.ToUpper(cpu), epyc) {
			return nil, nil
		}

		r, ok := dedicatedResources(p)

		if !ok {
			return nil, collector.Fail(collector.ClassFormat)
		}

		res = r
		attrs["cpu_model"], attrs["cpu_count"], attrs["cpu_cores"] = cpu, string(p.CPUCount), strconv.FormatFloat(collector.Number(string(p.CPUCount))*collector.Number(string(p.CPUCores)), 'f', -1, 64)
	}

	pr, stated, pErr := monthlyPrice(string(p.PriceMonth))

	if pErr != nil {
		return nil, pErr
	}

	attrs["stated_price"], attrs["stated_unit"] = stated, "month"

	if p.DiskAType != "" {
		attrs["disk_type"] = p.DiskAType
	}

	if p.OutOfStock {
		attrs["available"] = "false"
	}

	return &model.CloudOffer{
		Id:        provider + ":" + region + ":" + sku + ":on_demand",
		Provider:  provider,
		Region:    region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     class,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     attrs,
		Source:    ID,
	}, nil
}

// site returns the Atlas region of a plan's data centre, collector.Global for a plan that names none, or false for a data
// centre that is not mapped.
func site(hostingLocation string) (string, bool) {
	if hostingLocation == "" {
		return collector.Global, true
	}

	r, ok := sites[hostingLocation]

	return r, ok
}

// vpsResources returns the specs of a VPS plan, or false when its vCPUs, RAM or disk do not parse. RAM and disk are in GB
// (the page renders 0.512 as "512 MB" and 1000 as "1 TB"): 0.512 GB is 0.476837158203125 GiB.
func vpsResources(p plan) (*model.Resources, bool) {
	res := &model.Resources{Vcpu: collector.Number(string(p.CPUCount)), MemoryGib: collector.GB.GiB(collector.Number(string(p.RAM))), StorageGb: collector.GB.GB(collector.Number(string(p.DiskASize)))}

	return res, p.CPUName == vcpuName && res.GetVcpu() > 0 && res.GetMemoryGib() > 0 && res.GetStorageGb() > 0
}

// dedicatedResources returns the specs of an AMD EPYC dedicated plan, or false when its cores or RAM do not parse. The page
// states cpuCount processors of cpuCores cores each, not their threads, so vCPUs (hardware threads, as for other providers'
// bare metal) are the cores times threadsPerCore, which holds for every EPYC; a plan with another processor is left out
// (see offer). RAM and disks are in GB; storage is the sum of the disks whose count and size the plan states (a plan
// configured on order, with "Hybrid" disks, states none and has no storage).
func dedicatedResources(p plan) (*model.Resources, bool) {
	cores := collector.Number(string(p.CPUCount)) * collector.Number(string(p.CPUCores))
	disks := collector.Number(string(p.DiskACount))*collector.Number(string(p.DiskASize)) + collector.Number(string(p.DiskBCount))*collector.Number(string(p.DiskBSize))
	res := &model.Resources{Vcpu: cores * threadsPerCore, MemoryGib: collector.GB.GiB(collector.Number(string(p.RAM))), StorageGb: collector.GB.GB(disks)}

	return res, res.GetVcpu() > 0 && res.GetMemoryGib() > 0
}

// monthlyPrice returns the on-demand price per hour of a positive monthly price in EUR, over collector.MonthHours, and the
// monthly price as stated, normalized. It fails with format_changed when the price is not a positive decimal.
func monthlyPrice(monthly string) (*model.Price, string, error) {
	stated, nErr := decimal.Normalize(monthly)

	if nErr != nil || !decimal.Positive(stated) {
		return nil, "", collector.Fail(collector.ClassFormat)
	}

	r, _ := new(big.Rat).SetString(stated)

	return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: collector.MonthlyToHourly(r)}, stated, nil
}

// TrimFixture keeps only the plan lists of each page's embedded data and its FAQ (see trimPage).
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	return trimPage(body)
}
