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
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// recordedCatalog decodes a subsidiary's recorded catalog.
func recordedCatalog(t *testing.T, s subsidiary) *catalog {
	t.Helper()

	var c catalog

	if err := json.Unmarshal(fixture(t, s.catalogURL), &c); err != nil {
		t.Fatal(err)
	}

	return &c
}

// recordedPage decodes a subsidiary's recorded pricing page.
func recordedPage(t *testing.T, s subsidiary) *bootstrap {
	t.Helper()

	b, bErr := pageCatalog(fixture(t, s.pageURL))

	if bErr != nil {
		t.Fatal(bErr)
	}

	return b
}

func encodeCatalog(t *testing.T, c *catalog) string {
	t.Helper()

	b, mErr := json.Marshal(c)

	if mErr != nil {
		t.Fatal(mErr)
	}

	return string(b)
}

func encodePage(t *testing.T, b *bootstrap) string {
	t.Helper()

	j, mErr := json.Marshal(b)

	if mErr != nil {
		t.Fatal(mErr)
	}

	return "<script>" + bootstrapMarker + string(j) + ";</script>"
}

// editPrices applies edit to every price group of every product of the page.
func editPrices(b *bootstrap, edit func(p *pagePrice)) {
	var walk func(cs []category)

	walk = func(cs []category) {
		for i := range cs {
			for j := range cs[i].Products {
				for k := range cs[i].Products[j].Prices {
					edit(&cs[i].Products[j].Prices[k])
				}
			}

			walk(cs[i].Categories)
		}
	}

	walk(b.ProductCatalog.Categories)
}

// subcategory returns the compute subcategory id of the page.
func subcategory(b *bootstrap, id string) *category {
	compute := &b.ProductCatalog.Categories[0]

	for i := range compute.Categories {
		if compute.Categories[i].ID == id {
			return &compute.Categories[i]
		}
	}

	return nil
}

// TestFormatChecks fails the source with format_changed, or decode_error for an unreadable page catalog, when a catalog or
// pricing page changes shape or comes back implausibly small.
func TestFormatChecks(t *testing.T) {
	otherCurrency := recordedCatalog(t, fr)
	otherCurrency.Locale.CurrencyCode = "USD"

	otherSubsidiary := recordedCatalog(t, us)
	otherSubsidiary.Locale.Subsidiary = "CA"

	fewFlavors := recordedCatalog(t, fr)
	fewFlavors.Addons = fewFlavors.Addons[:20]

	noMetal := recordedPage(t, fr)
	compute := &noMetal.ProductCatalog.Categories[0]
	compute.Categories = slices.DeleteFunc(compute.Categories, func(c category) bool { return c.ID == "metal" })

	fewListings := recordedPage(t, us)
	subcategory(fewListings, "virtual-machine-instances").Categories = nil

	oneRegion := recordedPage(t, fr)
	editPrices(oneRegion, func(p *pagePrice) { p.Regions = []string{"GRA11"} })

	repriced := recordedPage(t, fr)
	editPrices(repriced, func(p *pagePrice) { p.Prices.Hour.Price += 1 })

	badRegion := recordedPage(t, fr)
	editPrices(badRegion, func(p *pagePrice) { p.Regions = append(p.Regions, "GRA 12") })

	badPlan := recordedPage(t, us)
	gpus := subcategory(badPlan, "cloud-gpu")
	gpus.Products = append(gpus.Products, product{PlanCode: "B3:8"})

	// Every Linux group keeps a single region, in turn, so each subsidiary still lists all its regions: too few offers in all.
	fewOffers := map[string]string{}

	for _, s := range subsidiaries {
		b := recordedPage(t, s)
		regions, n := map[string]bool{}, 0

		editPrices(b, func(p *pagePrice) {
			for _, r := range p.Regions {
				regions[r] = true
			}
		})

		all := slices.Sorted(maps.Keys(regions))

		editPrices(b, func(p *pagePrice) {
			if p.OS == linux && len(p.Regions) > 0 {
				p.Regions = []string{all[n%len(all)]}
				n++
			}
		})

		fewOffers[s.pageURL] = encodePage(t, b)
	}

	cases := map[string]struct {
		bodies map[string]string
		class  string
	}{
		"catalog currency":         {map[string]string{fr.catalogURL: encodeCatalog(t, otherCurrency)}, collector.ClassFormat},
		"catalog subsidiary":       {map[string]string{us.catalogURL: encodeCatalog(t, otherSubsidiary)}, collector.ClassFormat},
		"too few catalog flavors":  {map[string]string{fr.catalogURL: encodeCatalog(t, fewFlavors)}, collector.ClassFormat},
		"page without catalog":     {map[string]string{fr.pageURL: "<html><body>prices</body></html>"}, collector.ClassFormat},
		"page catalog not JSON":    {map[string]string{fr.pageURL: "<script>" + bootstrapMarker + "{productCatalog: [};</script>"}, collector.ClassDecode},
		"instance category gone":   {map[string]string{fr.pageURL: encodePage(t, noMetal)}, collector.ClassFormat},
		"too few listings":         {map[string]string{us.pageURL: encodePage(t, fewListings)}, collector.ClassFormat},
		"too few regions":          {map[string]string{fr.pageURL: encodePage(t, oneRegion)}, collector.ClassFormat},
		"page prices match none":   {map[string]string{fr.pageURL: encodePage(t, repriced)}, collector.ClassFormat},
		"region not an id segment": {map[string]string{fr.pageURL: encodePage(t, badRegion)}, collector.ClassFormat},
		"planCode not a sku":       {map[string]string{us.pageURL: encodePage(t, badPlan)}, collector.ClassFormat},
		"too few offers":           {fewOffers, collector.ClassFormat},
	}

	for name, c := range cases {
		_, cErr := New(override(t, c.bodies)).Collect(context.Background())

		if cErr == nil || cErr.Error() != c.class {
			t.Errorf("%s: %v", name, cErr)
		}
	}
}

// TestHourly takes the hourly consumption pricing as each catalog states it and nothing else.
func TestHourly(t *testing.T) {
	frHour := pricing{Capacities: []string{"consumption"}, Description: hourlyPrices, Interval: 1, IntervalUnit: "hour", Price: 5120000, Type: "consumption"}
	usHour := pricing{Capacities: []string{"consumption"}, Description: hourlyPrices, IntervalUnit: "none", Price: 6050000, Type: "consumption"}
	monthly := pricing{Description: "monthly prices", Interval: 1, IntervalUnit: "month", Price: 3700000000, Type: "consumption"}
	committed := frHour
	committed.Commitment = 12
	cases := []struct {
		pricings []pricing
		want     int64
	}{
		{[]pricing{frHour}, 5120000},
		{[]pricing{usHour}, 6050000},
		{[]pricing{monthly, frHour}, 5120000},
		{[]pricing{monthly}, 0},
		{[]pricing{committed}, 0},
	}

	for _, c := range cases {
		if got := (addon{Pricings: c.pricings}).hourly(); got != c.want {
			t.Errorf("%v: got %d", c.pricings, got)
		}
	}
}

// TestIsFlavor keeps hourly Linux instance pricings with specs only.
func TestIsFlavor(t *testing.T) {
	hour := []pricing{{Description: hourlyPrices, Interval: 1, IntervalUnit: "hour", Price: 1, Type: "consumption"}}
	linuxSpec := &technical{}
	linuxSpec.CPU.Cores = 2
	linuxSpec.OS.Family = linux
	windowsSpec := &technical{}
	windowsSpec.CPU.Cores = 2
	windowsSpec.OS.Family = windows
	cases := []struct {
		a    addon
		want bool
	}{
		{addon{PlanCode: "b3-8.consumption", Pricings: hour}, false},
		{addon{PlanCode: "win-b2-7.consumption", Pricings: hour}, false},
		{addon{PlanCode: "b3-8.monthly.postpaid", Pricings: hour}, false},
		{addon{PlanCode: "b3-8.consumption"}, false},
	}

	cases[0].a.Blobs.Technical = linuxSpec
	cases[0].want = true
	cases[1].a.Blobs.Technical = windowsSpec
	cases[2].a.Blobs.Technical = linuxSpec
	cases[3].a.Blobs.Technical = linuxSpec

	for _, c := range cases {
		if got := c.a.isFlavor(); got != c.want {
			t.Errorf("%s: got %v", c.a.PlanCode, got)
		}
	}
}

// TestResources converts each size from the unit the catalog states and drops a flavor whose unit is unknown.
func TestResources(t *testing.T) {
	var gpuFlavor technical

	gpuFlavor.CPU.Cores = 4
	gpuFlavor.Memory = size{Size: 28}
	gpuFlavor.Storage = &disks{Disks: []disk{{Capacity: 300}, {Capacity: 2000, Number: 2}}}
	gpuFlavor.GPU = &gpuSpec{Model: "Quadro-RTX5000", Number: 2, Memory: size{Size: 16}}

	res, class := gpuFlavor.resources(false)

	if class != model.ResourceClass_RESOURCE_CLASS_GPU || res.GetVcpu() != 4 || res.GetMemoryGib() != 26.0770320892334 || res.GetStorageGb() != 4300 || res.GetGpu().GetModel() != "Quadro RTX 5000" || res.GetGpu().GetCount() != 2 || res.GetGpu().GetVramGb() != 16 {
		t.Errorf("gpu flavor: %v %v", class, res)
	}

	var metal technical

	metal.CPU.Cores, metal.CPU.Threads = 4, 8
	metal.Memory = size{Size: 32, SizeUnit: "GiB"}

	res, class = metal.resources(true)

	if class != model.ResourceClass_RESOURCE_CLASS_BAREMETAL || res.GetVcpu() != 8 || res.GetMemoryGib() != 32 || res.GetStorageGb() != 0 {
		t.Errorf("metal: %v %v", class, res)
	}

	unknown := metal
	unknown.Memory = size{Size: 32, SizeUnit: "words"}
	noMemory := metal
	noMemory.Memory = size{}
	noCPU := technical{Memory: size{Size: 8}}
	unknownDisk := metal
	unknownDisk.Storage = &disks{Disks: []disk{{Capacity: 1, SizeUnit: "PB"}}}
	unnamedGPU := gpuFlavor
	unnamedGPU.GPU = &gpuSpec{Model: "NVIDIA", Number: 1}

	for name, tc := range map[string]technical{"unknown memory unit": unknown, "no memory": noMemory, "no vCPUs": noCPU, "unknown disk unit": unknownDisk, "unnamed GPU": unnamedGPU} {
		if got, _ := tc.resources(false); got != nil {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// TestAmounts renders micro-cents exactly and matches the page's noisy float price to them.
func TestAmounts(t *testing.T) {
	for price, want := range map[int64]string{5120000: "0.0512", 1917: "0.00001917", 4200000000: "42", 100000000: "1"} {
		if got, aErr := amount(price); aErr != nil || got != want {
			t.Errorf("%d: got %s %v", price, got, aErr)
		}
	}

	var p pagePrice

	p.Prices.Hour.Price = 0.26380000000000003

	if got := p.microCents(); got != 26380000 {
		t.Errorf("micro-cents: %d", got)
	}
}

// TestPriced prices a group from the base pricing, else the first variant at the group's price.
func TestPriced(t *testing.T) {
	at := func(code string, price int64) addon {
		return addon{PlanCode: code, Pricings: []pricing{{Description: hourlyPrices, Interval: 1, IntervalUnit: "hour", Price: price, Type: "consumption"}}}
	}
	addons := []addon{at("b3-8.consumption.LZ.EU", 5120000), at("b3-8.consumption.LZ.AF", 9300000), at("b3-8.consumption", 5120000), at("b3-8.consumption.3AZ", 5120000)}
	cases := []struct {
		addons []addon
		price  int64
		want   string
	}{
		{addons, 5120000, "b3-8.consumption"},
		{addons, 9300000, "b3-8.consumption.LZ.AF"},
		{addons[:1], 5120000, "b3-8.consumption.LZ.EU"},
		{[]addon{addons[3], addons[0]}, 5120000, "b3-8.consumption.3AZ"},
		{addons, 1, ""},
	}

	for _, c := range cases {
		a, ok := priced(c.addons, "b3-8", c.price)

		if ok != (c.want != "") || a.PlanCode != c.want {
			t.Errorf("%d: got %s %v", c.price, a.PlanCode, ok)
		}
	}
}

// TestRegionOwnership publishes a region from the first subsidiary that lists it and a region listed twice once.
func TestRegionOwnership(t *testing.T) {
	usPage := recordedPage(t, us)
	editPrices(usPage, func(p *pagePrice) { p.Regions = append(p.Regions, "GRA11", "US-EAST-VA-1") })

	res, cErr := New(override(t, map[string]string{us.pageURL: encodePage(t, usPage)})).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	seen := map[string]bool{}

	for _, o := range res.Offers {
		if seen[o.GetId()] {
			t.Fatalf("duplicate %s", o.GetId())
		}

		seen[o.GetId()] = true

		if o.GetRegion() == "gra11" && o.GetPrice().GetCurrency() != "EUR" {
			t.Errorf("gra11 from %s: %s", o.GetAttrs()[attrSubsidiary], o.GetId())
		}
	}
}

// TestTrimFixture keeps the catalog's hourly Linux flavors and the page's compute category, and both still parse.
func TestTrimFixture(t *testing.T) {
	c := recordedCatalog(t, fr)
	monthly := addon{PlanCode: "b3-8.monthly.postpaid", Pricings: []pricing{{Description: "monthly prices", Interval: 1, IntervalUnit: "month", Price: 1, Type: "consumption"}}}
	c.Addons = append(c.Addons, monthly, addon{PlanCode: "databases.mysql.consumption"})

	catReq, _ := http.NewRequest(http.MethodGet, fr.catalogURL, nil)
	trimmed, tErr := (&Collector{}).TrimFixture(catReq, []byte(encodeCatalog(t, c)))

	if tErr != nil {
		t.Fatal(tErr)
	}

	var got catalog

	if err := json.Unmarshal(trimmed, &got); err != nil {
		t.Fatal(err)
	}

	if len(got.Addons) != len(c.Addons)-2 || got.Locale != c.Locale {
		t.Errorf("trimmed catalog: %d addons of %d, locale %v", len(got.Addons), len(c.Addons), got.Locale)
	}

	b := recordedPage(t, fr)
	b.ProductCatalog.Categories = append(b.ProductCatalog.Categories, category{ID: "databases", Products: []product{{PlanCode: "databases.mysql"}}})
	pageReq, _ := http.NewRequest(http.MethodGet, fr.pageURL, nil)
	page, pErr := (&Collector{}).TrimFixture(pageReq, []byte("<html><head></head><body>"+encodePage(t, b)+"</body></html>"))

	if pErr != nil {
		t.Fatal(pErr)
	}

	listings, lErr := parsePage(page)

	if lErr != nil || len(listings) < fr.minListings || strings.Contains(string(page), "databases") {
		t.Errorf("trimmed page: %d listings, %v", len(listings), lErr)
	}
}

// TestSubsidiaryFloors fails a subsidiary with format_changed when its catalog or page falls just below a floor, or too few
// of its price groups resolve.
func TestSubsidiaryFloors(t *testing.T) {
	for _, s := range subsidiaries {
		listings, lErr := parsePage(fixture(t, s.pageURL))

		if lErr != nil {
			t.Fatal(lErr)
		}

		cat := recordedCatalog(t, s)
		offers, oErr := s.offers(cat, listings)

		if oErr != nil {
			t.Fatalf("%s: %v", s.code, oErr)
		}

		regions := map[string]bool{}

		for _, o := range offers {
			regions[o.GetRegion()] = true
		}

		flavors, listed, inRegions := s, s, s
		flavors.minFlavors = len(cat.flavors()) + 1
		listed.minListings = len(listings) + 1
		inRegions.minRegions = len(regions) + 1

		// One Linux price group in six no longer matches a catalog price: 83% resolve.
		repriced := slices.Clone(listings)
		n := 0

		for i := range repriced {
			repriced[i].Prices = slices.Clone(repriced[i].Prices)

			for j := range repriced[i].Prices {
				if repriced[i].Prices[j].OS != linux || len(repriced[i].Prices[j].Regions) == 0 {
					continue
				}

				if n%6 == 0 {
					repriced[i].Prices[j].Prices.Hour.Price += 1
				}

				n++
			}
		}

		cases := map[string]struct {
			s        subsidiary
			listings []listing
		}{"flavors": {flavors, listings}, "listings": {listed, listings}, "regions": {inRegions, listings}, "coverage": {s, repriced}}

		for name, c := range cases {
			if _, err := c.s.offers(cat, c.listings); err == nil || err.Error() != collector.ClassFormat {
				t.Errorf("%s %s: %v", s.code, name, err)
			}
		}
	}
}
