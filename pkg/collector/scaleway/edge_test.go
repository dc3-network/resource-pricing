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

package scaleway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func eur(units, nanos int64) money {
	return money{CurrencyCode: "EUR", Units: units, Nanos: nanos}
}

func TestHourlyPrice(t *testing.T) {
	hour, _ := hourlyPrice(eur(0, 73500000), unitOfMeasure{Unit: "hour", Size: 1})
	minute, _ := hourlyPrice(eur(0, 13125000), unitOfMeasure{Unit: "minute", Size: 1})
	whole, _ := hourlyPrice(eur(36, 0), unitOfMeasure{Unit: "hour", Size: 1})
	pair, _ := hourlyPrice(eur(1, 0), unitOfMeasure{Unit: "hour", Size: 2})
	free, freeErr := hourlyPrice(eur(0, 0), unitOfMeasure{Unit: "hour", Size: 1})
	negative, negErr := hourlyPrice(eur(-1, 0), unitOfMeasure{Unit: "hour", Size: 1})
	_, monthErr := hourlyPrice(eur(75, 0), unitOfMeasure{Unit: "month", Size: 1})
	_, sizeErr := hourlyPrice(eur(1, 0), unitOfMeasure{Unit: "hour"})
	_, currencyErr := hourlyPrice(money{Units: 1}, unitOfMeasure{Unit: "hour", Size: 1})
	_, nanosErr := hourlyPrice(eur(0, 1_000_000_000), unitOfMeasure{Unit: "hour", Size: 1})
	_, thirdErr := hourlyPrice(eur(1, 0), unitOfMeasure{Unit: "hour", Size: 3})

	switch {
	case hour.GetAmount() != "0.0735" || hour.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || hour.GetCurrency() != "EUR" || hour.GetMonthlyCap() != "":
		t.Fatalf("hour: %v", hour)
	case minute.GetAmount() != "0.7875":
		t.Fatalf("minute: %v", minute)
	case whole.GetAmount() != "36" || pair.GetAmount() != "0.5":
		t.Fatalf("whole %v, per 2 hours %v", whole, pair)
	case free != nil || freeErr != nil || negative != nil || negErr != nil:
		t.Fatalf("free %v %v, negative %v %v", free, freeErr, negative, negErr)
	case monthErr == nil || monthErr.Error() != collector.ClassFormat || sizeErr == nil || sizeErr.Error() != collector.ClassFormat || currencyErr == nil || currencyErr.Error() != collector.ClassFormat:
		t.Fatalf("month %v, size %v, currency %v", monthErr, sizeErr, currencyErr)
	case nanosErr == nil || nanosErr.Error() != collector.ClassParse || thirdErr == nil || thirdErr.Error() != collector.ClassParse:
		t.Fatalf("nanos %v, a third %v", nanosErr, thirdErr)
	}
}

// hw returns hardware with vcpu virtual CPUs (none when 0, so threads apply), ram bytes and gpus GPUs of gpuType.
func hw(vcpu, threads int64, ram float64, gpus int32, gpuType string) *hardware {
	h := &hardware{}
	h.CPU.Threads = threads
	h.RAM.Size = ram

	if vcpu > 0 {
		h.CPU.Virtual = &struct {
			Count int64 `json:"count"`
		}{Count: vcpu}
	}

	if gpus > 0 {
		h.GPU = &struct {
			Count int32  `json:"count"`
			Type  string `json:"type"`
		}{Count: gpus, Type: gpuType}
	}

	return h
}

func TestResources(t *testing.T) {
	// ram.size and gpu_memory are bytes: 51539607552 is 48 GiB, 25769803776 is 25.769803776 GB.
	gpu := resources(hw(8, 8, 51539607552, 1, "L4"), 25769803776)

	if g := gpu.GetGpu(); gpu.GetVcpu() != 8 || gpu.GetMemoryGib() != 48 || g.GetModel() != "L4" || g.GetCount() != 1 || g.GetVramGb() != 25.769803776 {
		t.Fatalf("gpu: %v", gpu)
	}

	// No virtual CPUs (Elastic Metal): threads; storage.total in bytes.
	metal := hw(0, 24, 206158430208, 0, "")
	metal.Storage.Total = 2048419086336
	m := resources(metal, 0)

	if m.GetVcpu() != 24 || m.GetMemoryGib() != 192 || m.GetStorageGb() != 2048.419086336 || m.GetGpu() != nil {
		t.Fatalf("metal: %v", m)
	}

	if g := resources(hw(64, 64, 1, 2, "H100"), 0).GetGpu(); g.GetVramGb() != 0 || g.GetCount() != 2 {
		t.Fatalf("gpu without memory: %v", g)
	}

	for name, h := range map[string]*hardware{"no hardware": nil, "no vCPUs": hw(0, 0, 1, 0, ""), "no memory": hw(2, 2, 0, 0, ""), "GPU of no model": hw(8, 8, 1, 1, " ")} {
		if r := resources(h, 0); r != nil {
			t.Errorf("%s: %v", name, r)
		}
	}
}

func TestGPUModel(t *testing.T) {
	cases := map[string]string{"H100-SXM": "H100", "H100-PCIe": "H100", "B300-SXM": "B300", "L40S": "L40S", "P100": "P100", "AMD MI325X": "MI325X", "RTX6000-Blackwell": "RTX PRO 6000", "RTX4500-Blackwell": "RTX PRO 4500", "RTX PRO 6000 Blackwell SE": "RTX PRO 6000", "RTX PRO 4500 Blackwell": "RTX PRO 4500", "NVIDIA H100": "H100"}

	for in, want := range cases {
		if got := gpuModel(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

// inst returns a sold Instance product; metal an Elastic Metal one.
func inst(offerID, zone string) product {
	return product{Product: offerID, Locality: locality{Zone: zone}, Price: price{RetailPrice: eur(0, 73500000)}, Properties: properties{Hardware: hw(2, 2, 8589934592, 0, ""), Instance: &instance{Range: "General Purpose", OfferID: offerID}}, UnitOfMeasure: unitOfMeasure{Unit: "hour", Size: 1}, Status: "general_availability"}
}

func metal(name, zone string) product {
	return product{Product: name, Locality: locality{Zone: zone}, Price: price{RetailPrice: eur(0, 77000000)}, Properties: properties{Hardware: hw(0, 4, 34359738368, 0, ""), ElasticMetal: &elasticMetal{Range: "Aluminium", OfferID: "uuid"}}, UnitOfMeasure: unitOfMeasure{Unit: "hour", Size: 1}, Status: "general_availability"}
}

func gpuInst(offerID, zone string) product {
	p := inst(offerID, zone)
	p.Properties.Hardware = hw(8, 8, 51539607552, 1, "L4")
	p.Properties.Instance.Range = gpuRange
	p.UnitOfMeasure.Unit = "minute"

	return p
}

func TestCandidate(t *testing.T) {
	win, retired, monthly, gone, apple := inst("POP2-2C-8G-WIN", "fr-par-1"), inst("VC1-S", "fr-par-1"), metal("EM-A116X-SSD", "fr-par-1"), metal("EM-A115X-SSD", "nl-ams-1"), inst("M1-M", "fr-par-1")
	retired.Status, monthly.UnitOfMeasure.Unit, gone.Status, apple.Properties.Instance = "retired", "month", "end_of_sale", nil

	if !candidate(inst("POP2-2C-8G", "fr-par-1")) || !candidate(metal("EM-A116X-SSD", "fr-par-1")) || !candidate(gpuInst("L4-1-24G", "fr-par-2")) {
		t.Fatal("sold products are candidates")
	}

	for name, p := range map[string]product{"windows": win, "retired": retired, "monthly": monthly, "end of sale": gone, "neither instance nor elastic metal": apple} {
		if candidate(p) {
			t.Errorf("%s is a candidate", name)
		}
	}
}

// fakeProducts returns instances and metal products spread over zones, gpus GPU Instance types in the first zone, and bad
// Instance products that do not resolve (no hardware).
func fakeProducts(instances, metals, gpus, bad, zones int) []product {
	var out []product

	zone := func(i int) string { return "fr-par-" + strconv.Itoa(i%zones+1) }

	for i := range instances {
		out = append(out, inst("I-"+strconv.Itoa(i), zone(i)))
	}

	for i := range metals {
		out = append(out, metal("EM-"+strconv.Itoa(i), zone(i)))
	}

	for i := range gpus {
		out = append(out, gpuInst("G-"+strconv.Itoa(i), "fr-par-1"))
	}

	for i := range bad {
		p := inst("B-"+strconv.Itoa(i), zone(i))
		p.Properties.Hardware = nil
		out = append(out, p)
	}

	return out
}

// fakeVRAM gives the memory of the GPU types of fakeProducts, but not of the last missing ones.
func fakeVRAM(gpus, missing int) map[string]float64 {
	out := map[string]float64{}

	for i := range gpus - missing {
		out["G-"+strconv.Itoa(i)] = 25769803776
	}

	return out
}

// TestOffersFormatChecks fails with format_changed when too few records, zones or GPU memory sizes resolve, a product is
// not in a zone or two products share an id.
func TestOffersFormatChecks(t *testing.T) {
	ok, okErr := offers(fakeProducts(500, 80, 10, 10, 8), fakeVRAM(10, 0))

	if okErr != nil || len(ok.Offers) != 590 {
		t.Fatalf("baseline: %v", okErr)
	}

	if g := ok.Offers[580].GetResources().GetGpu(); ok.Offers[580].GetClass() != model.ResourceClass_RESOURCE_CLASS_GPU || g.GetVramGb() != 25.769803776 {
		t.Fatalf("gpu: %v", ok.Offers[580])
	}

	regional := fakeProducts(500, 80, 10, 0, 8)
	regional[0].Locality = locality{}
	duplicate := append(fakeProducts(500, 80, 10, 0, 8), inst("I-0", "fr-par-1"))

	cases := map[string]struct {
		products []product
		vram     map[string]float64
	}{
		// 489 CPU and 10 GPU Instances
		"too few instances":     {fakeProducts(489, 80, 10, 0, 8), fakeVRAM(10, 0)},
		"too few metal":         {fakeProducts(500, 79, 10, 0, 8), fakeVRAM(10, 0)},
		"too few zones":         {fakeProducts(500, 80, 10, 0, 7), fakeVRAM(10, 0)},
		"too few GPU types":     {fakeProducts(500, 80, 9, 0, 8), fakeVRAM(9, 0)},
		"GPU memory under 90%":  {fakeProducts(500, 80, 10, 0, 8), fakeVRAM(10, 2)},
		"coverage under 90%":    {fakeProducts(500, 80, 10, 70, 8), fakeVRAM(10, 0)},
		"product not in a zone": {regional, fakeVRAM(10, 0)},
		"duplicate id":          {duplicate, fakeVRAM(10, 0)},
	}

	for name, c := range cases {
		if _, err := offers(c.products, c.vram); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOfferSkus(t *testing.T) {
	spaced := metal("Baremetal Ultimate Performance XL", "nl-ams-1")

	if o, oErr := offer(spaced, nil); o != nil || oErr != nil {
		t.Fatalf("sku with spaces: %v %v", o, oErr)
	}

	upper := inst("POP2-2C-8G", "FR-PAR-1")

	if o, _ := offer(upper, nil); o.GetId() != "scaleway:fr-par-1:POP2-2C-8G:on_demand" || o.GetRegion() != "fr-par-1" {
		t.Fatalf("zone: %v", o)
	}
}

func TestGPUZones(t *testing.T) {
	ps := []product{gpuInst("L4-1-24G", "pl-waw-2"), gpuInst("L4-1-24G", "fr-par-2"), gpuInst("L4-2-24G", "fr-par-2"), inst("POP2-2C-8G", "it-mil-1"), metal("EM-T620E-H100", "nl-ams-1")}

	if got := gpuZones(ps); strings.Join(got, ",") != "fr-par-2,pl-waw-2" {
		t.Fatalf("got %v", got)
	}
}

// TestCatalogPagination reads pages until total_count products are listed, and fails with format_changed when a page lacks
// total_count or the listing ends short of it.
func TestCatalogPagination(t *testing.T) {
	page2 := catalogURL + "?page=2&page_size=500&product_types=instance&product_types=elastic_metal"
	client := override(t, map[string]string{catalogPage1: `{"products": [{"sku": "a"}], "total_count": 2}`, page2: `{"products": [{"sku": "b"}], "total_count": 2}`})
	got, fErr := fetchProducts(context.Background(), client)

	if fErr != nil || len(got) != 2 || got[0].SKU != "a" || got[1].SKU != "b" {
		t.Fatalf("got %v %v", got, fErr)
	}

	cases := map[string]map[string]string{
		"no total_count": {catalogPage1: `{"products": [{"sku": "a"}]}`},
		"ends short":     {catalogPage1: `{"products": [{"sku": "a"}], "total_count": 3}`, page2: `{"products": [], "total_count": 3}`},
	}

	for name, bodies := range cases {
		if _, err := fetchProducts(context.Background(), override(t, bodies)); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// endless answers every catalog request with one product and every server types request with a full page.
type endless struct {
	calls int
}

func (e *endless) RoundTrip(req *http.Request) (*http.Response, error) {
	e.calls++
	body := `{"products": [{"sku": "p` + strconv.Itoa(e.calls) + `"}], "total_count": 1000000}`

	if strings.Contains(req.URL.Path, "/products/servers") {
		types := make([]string, serversPerPage)

		for i := range types {
			types[i] = `"t` + strconv.Itoa(i) + `": {"gpu": 0}`
		}

		body = `{"servers": {` + strings.Join(types, ",") + `}}`
	}

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// TestPaginationLimits stops a listing that never ends after its page limit with parse_error.
func TestPaginationLimits(t *testing.T) {
	rt := &endless{}
	client := collector.NewHTTPClient(collector.WithTransport(rt), collector.WithRateLimit(1e6))
	got, fErr := fetchProducts(context.Background(), client)

	if got != nil || fErr == nil || fErr.Error() != collector.ClassParse || rt.calls != maxPages {
		t.Fatalf("catalog: %d products, %v after %d requests", len(got), fErr, rt.calls)
	}

	rt.calls = 0
	types, tErr := fetchServerTypes(context.Background(), client, "fr-par-2")

	if types != nil || tErr == nil || tErr.Error() != collector.ClassParse || rt.calls != maxServerPages {
		t.Fatalf("server types: %d types, %v after %d requests", len(types), tErr, rt.calls)
	}
}

// serverTypes returns a server types page of n CPU types and the given GPU types with their memory.
func serverTypes(n int, gpus map[string]int64) string {
	var parts []string

	for i := range n {
		parts = append(parts, `"t`+strconv.Itoa(i)+`": {"gpu": 0, "gpu_info": null}`)
	}

	for name, mem := range gpus {
		parts = append(parts, `"`+name+`": {"gpu": 1, "gpu_info": {"gpu_memory": `+strconv.FormatInt(mem, 10)+`}}`)
	}

	return `{"servers": {` + strings.Join(parts, ",") + `}}`
}

func TestFetchVRAM(t *testing.T) {
	par1, par2 := serversURL+"fr-par-1/products/servers?page=1&per_page=100", serversURL+"fr-par-2/products/servers?page=1&per_page=100"
	client := override(t, map[string]string{par1: serverTypes(20, map[string]int64{"L4-1-24G": 25769803776}), par2: serverTypes(20, map[string]int64{"L4-1-24G": 25769803776, "H100-1-80G": 85899345920})})
	got, vErr := fetchVRAM(context.Background(), client, []string{"fr-par-1", "fr-par-2"})

	if vErr != nil || len(got) != 2 || got["L4-1-24G"] != 25769803776 || got["H100-1-80G"] != 85899345920 {
		t.Fatalf("got %v %v", got, vErr)
	}

	cases := map[string]map[string]string{
		"too few types":  {par1: serverTypes(18, map[string]int64{"L4-1-24G": 25769803776})},
		"zones disagree": {par1: serverTypes(20, map[string]int64{"L4-1-24G": 25769803776}), par2: serverTypes(20, map[string]int64{"L4-1-24G": 1})},
	}

	for name, bodies := range cases {
		if _, err := fetchVRAM(context.Background(), override(t, bodies), []string{"fr-par-1", "fr-par-2"}); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// volumeProduct is a Block Storage volume type in a zone, priced per GB.
func volumeProduct(name string, zone string, nanos int64) product {
	return product{Product: name, Locality: locality{Zone: zone}, Price: price{RetailPrice: eur(0, nanos)}, Properties: properties{BlockStorage: &blockStorage{Volume: &struct{}{}}}, UnitOfMeasure: unitOfMeasure{Unit: unitGB, Size: 1}, Status: "general_availability"}
}

// addressProduct is an IPv4 address product in a zone, priced per address.
func addressProduct(name string, zone string, nanos int64) product {
	return product{Product: name, Locality: locality{Zone: zone}, Price: price{RetailPrice: eur(0, nanos)}, UnitOfMeasure: unitOfMeasure{Unit: unitIP, Size: 1}, Status: "general_availability"}
}

func TestComponent(t *testing.T) {
	vol, vErr := component(volumeProduct("Volume Low Latency 5K", "FR-PAR-1", 129999))

	// Per GB-hour as stated, per GiB-hour exactly: 0.000129999 * 1.073741824.
	if vErr != nil || vol.GetId() != "scaleway:fr-par-1:volume-low-latency-5k:on_demand:storage_gib" || vol.GetPrice().GetAmount() != "0.000139585363378176" || vol.GetComponent() != model.Component_COMPONENT_STORAGE_GIB || vol.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || vol.GetAttrs()["stated_price"] != "0.000129999" || vol.GetAttrs()["stated_unit"] != "GB-hour" || vol.GetAttrs()["storage_type"] != "block" {
		t.Fatalf("volume: %v %v", vol, vErr)
	}

	metalIP, mErr := component(addressProduct("Bare Metal Flexible IPv4", "nl-ams-1", 5000000))

	if mErr != nil || metalIP.GetId() != "scaleway:nl-ams-1:bare-metal-flexible-ipv4:on_demand:ipv4" || metalIP.GetPrice().GetAmount() != "0.005" || metalIP.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || metalIP.GetClass() != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || metalIP.GetAttrs()["stated_price"] != "" {
		t.Fatalf("address: %v %v", metalIP, mErr)
	}

	// A price per two addresses is halved.
	pair := addressProduct("Zonal Flexible IPv4", "fr-par-1", 10000000)
	pair.UnitOfMeasure.Size = 2

	if o, err := component(pair); err != nil || o.GetPrice().GetAmount() != "0.005" || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM {
		t.Fatalf("per 2: %v %v", o, err)
	}

	snapshot := volumeProduct("Snapshot", "fr-par-1", 49000)
	snapshot.Properties.BlockStorage.Volume = nil
	retired := volumeProduct("Volume SSD", "fr-par-1", 129999)
	retired.Status = "retired"

	// Products that are not volume types or address products, are no longer sold, or are free produce no record.
	for name, p := range map[string]product{"snapshot": snapshot, "retired": retired, "IPv6": addressProduct("Zonal Flexible IPv6", "fr-par-1", 0), "regional": addressProduct("Regional Flexible IPv4", "fr-par-1", 8000000), "free": addressProduct("Zonal Flexible IPv4", "fr-par-1", 0), "instance": inst("POP2-2C-8G", "fr-par-1")} {
		if o, err := component(p); o != nil || err != nil {
			t.Errorf("%s: %v %v", name, o, err)
		}
	}

	perMonth := volumeProduct("Volume SSD", "fr-par-1", 129999)
	perMonth.UnitOfMeasure.Unit = "month"
	perGBAddress := addressProduct("Zonal Flexible IPv4", "fr-par-1", 5000000)
	perGBAddress.UnitOfMeasure.Unit = unitGB
	noSize := addressProduct("Zonal Flexible IPv4", "fr-par-1", 5000000)
	noSize.UnitOfMeasure.Size = 0
	noCurrency := addressProduct("Zonal Flexible IPv4", "fr-par-1", 5000000)
	noCurrency.Price.RetailPrice.CurrencyCode = ""
	regional := addressProduct("Zonal Flexible IPv4", "", 5000000)
	badNanos := addressProduct("Zonal Flexible IPv4", "fr-par-1", 1_000_000_000)

	bad := map[string]struct {
		p     product
		class string
	}{"volume per month": {perMonth, collector.ClassFormat}, "address per GB": {perGBAddress, collector.ClassFormat}, "no size": {noSize, collector.ClassFormat}, "no currency": {noCurrency, collector.ClassFormat}, "not in a zone": {regional, collector.ClassFormat}, "nanos out of range": {badNanos, collector.ClassParse}}

	for name, c := range bad {
		if _, err := component(c.p); err == nil || err.Error() != c.class {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// fakeComponents returns volumes volume records and addresses records of each address product, in distinct zones.
func fakeComponents(volumes int, addresses int) []product {
	var out []product

	for i := range volumes {
		out = append(out, volumeProduct("Volume Low Latency 5K", "zz-"+strconv.Itoa(i), 129999))
	}

	for i := range addresses {
		out = append(out, addressProduct("Zonal Flexible IPv4", "zz-"+strconv.Itoa(i), 5000000), addressProduct("Bare Metal Flexible IPv4", "zz-"+strconv.Itoa(i), 5000000))
	}

	return out
}

// withoutProduct returns products without those named name.
func withoutProduct(products []product, name string) []product {
	var out []product

	for _, p := range products {
		if p.Product != name {
			out = append(out, p)
		}
	}

	return out
}

// TestComponentsFormatChecks fails with format_changed when too few volume or address records result or two share an id.
func TestComponentsFormatChecks(t *testing.T) {
	if got, err := components(fakeComponents(minVolumes, minAddresses)); err != nil || len(got) != minVolumes+2*minAddresses {
		t.Fatalf("at the floors: %d %v", len(got), err)
	}

	cases := map[string][]product{
		"too few volumes":         fakeComponents(minVolumes-1, minAddresses),
		"too few addresses":       fakeComponents(minVolumes, minAddresses-1),
		"an address product gone": withoutProduct(fakeComponents(minVolumes, minAddresses+1), "Bare Metal Flexible IPv4"),
		"duplicate id":            append(fakeComponents(minVolumes, minAddresses), volumeProduct("Volume Low Latency 5K", "zz-0", 129999)),
	}

	for name, products := range cases {
		if _, err := components(products); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A malformed component fails the source.
	if _, err := components(append(fakeComponents(minVolumes, minAddresses), addressProduct("Zonal Flexible IPv4", "", 5000000))); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("malformed: %v", err)
	}
}

// TestTrimFixture keeps, of the listing of every type, only the volume types and address products, with total_count set
// to their number; other responses are kept whole.
func TestTrimFixture(t *testing.T) {
	c := New(nil).(*Collector)
	all, _ := http.NewRequest(http.MethodGet, catalogURL+"?page=1&page_size=10000", nil)
	body := `{"products": [{"product": "Snapshot", "properties": {"block_storage": {"snapshot": {}}}}, {"product": "Volume SSD", "properties": {"block_storage": {"volume": {"min_size": 1}}}}, {"product": "Domains"}, {"product": "Zonal Flexible IPv4", "unit_of_measure": {"unit": "ip", "size": 1}}], "total_count": 4}`
	trimmed, tErr := c.TrimFixture(all, []byte(body))

	var page catalogPage

	if tErr != nil || json.Unmarshal(trimmed, &page) != nil || page.TotalCount == nil || *page.TotalCount != 2 || len(page.Products) != 2 || page.Products[0].Product != "Volume SSD" || page.Products[1].UnitOfMeasure.Unit != unitIP {
		t.Fatalf("got %s %v", trimmed, tErr)
	}

	typed, _ := http.NewRequest(http.MethodGet, catalogPage1, nil)

	if kept, err := c.TrimFixture(typed, []byte(body)); err != nil || string(kept) != body {
		t.Fatalf("typed listing: %s %v", kept, err)
	}

	if _, err := c.TrimFixture(all, []byte("not json")); err == nil || err.Error() != collector.ClassDecode {
		t.Fatalf("not json: %v", err)
	}
}
