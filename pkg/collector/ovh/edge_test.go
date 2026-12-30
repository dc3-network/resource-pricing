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

// TestFuturePrices skips the price groups of announced future prices, which the catalog does not have yet: the recorded FR
// page lists them for the b3, c3 and r3 flavors. Without their regions the page yields the same offers, and read as today's
// prices they would fail the source.
func TestFuturePrices(t *testing.T) {
	recorded, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	unlisted, asToday, n := recordedPage(t, fr), recordedPage(t, fr), 0

	editPrices(unlisted, func(p *pagePrice) {
		if strings.HasSuffix(p.ID, repricingSuffix) {
			p.Regions = nil
			n++
		}
	})

	editPrices(asToday, func(p *pagePrice) {
		if strings.HasSuffix(p.ID, repricingSuffix) {
			p.ID = "default"
		}
	})

	if n == 0 {
		t.Fatal("the recorded FR page lists no future prices")
	}

	res, uErr := New(override(t, map[string]string{fr.pageURL: encodePage(t, unlisted)})).Collect(context.Background())

	if uErr != nil || len(res.Offers) != len(recorded.Offers) {
		t.Errorf("without future prices: %v", uErr)
	}

	if _, aErr := New(override(t, map[string]string{fr.pageURL: encodePage(t, asToday)})).Collect(context.Background()); aErr == nil || aErr.Error() != collector.ClassFormat {
		t.Errorf("future prices read as today's: %v", aErr)
	}
}

// TestTrimFixture keeps the catalog's hourly Linux flavors and components and the page's compute and component categories,
// and both still parse.
func TestTrimFixture(t *testing.T) {
	c := recordedCatalog(t, fr)
	parts := len(c.parts())
	monthly := addon{PlanCode: "b3-8.monthly.postpaid", Pricings: []pricing{{Description: "monthly prices", Interval: 1, IntervalUnit: "month", Price: 1, Type: "consumption"}}}
	monthlyVolume := monthly
	monthlyVolume.PlanCode = "volume.classic.monthly.postpaid"
	c.Addons = append(c.Addons, monthly, monthlyVolume, addon{PlanCode: "databases.mysql.consumption"})

	catReq, _ := http.NewRequest(http.MethodGet, fr.catalogURL, nil)
	trimmed, tErr := (&Collector{}).TrimFixture(catReq, []byte(encodeCatalog(t, c)))

	if tErr != nil {
		t.Fatal(tErr)
	}

	var got catalog

	if err := json.Unmarshal(trimmed, &got); err != nil {
		t.Fatal(err)
	}

	if len(got.Addons) != len(c.Addons)-3 || got.Locale != c.Locale || len(got.parts()) != parts || parts < 3 {
		t.Errorf("trimmed catalog: %d addons of %d, %d components, locale %v", len(got.Addons), len(c.Addons), len(got.parts()), got.Locale)
	}

	b := recordedPage(t, fr)
	_, wantParts, wErr := parsePage([]byte(encodePage(t, b)))

	if wErr != nil {
		t.Fatal(wErr)
	}

	b.ProductCatalog.Categories = append(b.ProductCatalog.Categories, category{ID: "databases", Products: []product{{PlanCode: "databases.mysql"}}})

	for i := range b.ProductCatalog.Categories {
		if b.ProductCatalog.Categories[i].ID == "storage" {
			b.ProductCatalog.Categories[i].Categories = append(b.ProductCatalog.Categories[i].Categories, category{ID: "object-storage", Products: []product{{PlanCode: "storage-standard"}}})
		}
	}

	pageReq, _ := http.NewRequest(http.MethodGet, fr.pageURL, nil)
	page, pErr := (&Collector{}).TrimFixture(pageReq, []byte("<html><head></head><body>"+encodePage(t, b)+"</body></html>"))

	if pErr != nil {
		t.Fatal(pErr)
	}

	listings, gotParts, lErr := parsePage(page)

	if lErr != nil || len(listings) < fr.minListings || len(gotParts) != len(wantParts) || strings.Contains(string(page), "databases") || strings.Contains(string(page), "storage-standard") {
		t.Errorf("trimmed page: %d listings, %d components, %v", len(listings), len(gotParts), lErr)
	}
}

// TestSubsidiaryFloors fails a subsidiary with format_changed when its catalog or page falls just below a floor, or too few
// of its price groups resolve.
func TestSubsidiaryFloors(t *testing.T) {
	for _, s := range subsidiaries {
		listings, _, lErr := parsePage(fixture(t, s.pageURL))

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

// recordedParts returns a subsidiary's recorded components and catalog.
func recordedParts(t *testing.T, s subsidiary) ([]part, *catalog) {
	t.Helper()

	_, parts, pErr := parsePage(fixture(t, s.pageURL))

	if pErr != nil {
		t.Fatal(pErr)
	}

	return parts, recordedCatalog(t, s)
}

// editAddons applies edit to every addon of the catalog whose planCode starts with prefix.
func editAddons(c *catalog, prefix string, edit func(a *addon)) {
	for i := range c.Addons {
		if strings.HasPrefix(c.Addons[i].PlanCode, prefix) {
			edit(&c.Addons[i])
		}
	}
}

// dropCategory removes the categories with id anywhere in the page.
func dropCategory(cs []category, id string) []category {
	out := slices.DeleteFunc(cs, func(c category) bool { return c.ID == id })

	for i := range out {
		out[i].Categories = dropCategory(out[i].Categories, id)
	}

	return out
}

// TestComponentChecks fails with format_changed when a component category leaves the page, a component planCode cannot be
// a sku, a matched pricing changes unit, or traffic gains a second paid tier.
func TestComponentChecks(t *testing.T) {
	for _, id := range []string{"block-storage", "public-ip", "floating-ips-standard", "instance-public-traffic"} {
		b := recordedPage(t, fr)
		b.ProductCatalog.Categories = dropCategory(b.ProductCatalog.Categories, id)

		if _, _, err := parsePage([]byte(encodePage(t, b))); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s gone: %v", id, err)
		}
	}

	parts, cat := recordedParts(t, fr)
	badCode := append(slices.Clone(parts), part{product: product{PlanCode: "Volume:X"}, category: "block-storage", component: model.Component_COMPONENT_STORAGE_GIB})

	volumeUnit := recordedCatalog(t, fr)
	editAddons(volumeUnit, "volume.", func(a *addon) { a.Blobs.Commercial = &commercial{}; a.Blobs.Commercial.Price.Unit = "GB*h" })

	trafficUnit := recordedCatalog(t, fr)
	editAddons(trafficUnit, "bandwidth_instance_out.", func(a *addon) { a.Blobs.Commercial.Price.Unit = "GB" })

	twoTiers := recordedCatalog(t, fr)
	editAddons(twoTiers, "bandwidth_instance_out.", func(a *addon) {
		last := a.Pricings[len(a.Pricings)-1]
		last.Quantity.Min, last.Price = 10241, 500000
		a.Pricings = append(slices.Clone(a.Pricings), last)
	})

	cases := map[string]struct {
		cat   *catalog
		parts []part
	}{"planCode not a sku": {cat, badCode}, "volume unit": {volumeUnit, parts}, "traffic unit": {trafficUnit, parts}, "two paid traffic tiers": {twoTiers, parts}}

	for name, c := range cases {
		if _, err := fr.components(c.cat, c.parts); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestComponentFloors fails a subsidiary with format_changed when its volume, address or egress records fall just below a
// floor.
func TestComponentFloors(t *testing.T) {
	for _, s := range subsidiaries {
		parts, cat := recordedParts(t, s)
		offers, oErr := s.components(cat, parts)

		if oErr != nil {
			t.Fatalf("%s: %v", s.code, oErr)
		}

		counts := map[model.Component]int{}

		for _, o := range offers {
			counts[o.GetComponent()]++
		}

		volumes, addresses, egress := s, s, s
		volumes.minVolumes = counts[model.Component_COMPONENT_STORAGE_GIB] + 1
		addresses.minAddresses = counts[model.Component_COMPONENT_IPV4] + 1
		egress.minEgress = counts[model.Component_COMPONENT_EGRESS_GIB] + 1

		for name, f := range map[string]subsidiary{"volumes": volumes, "addresses": addresses, "egress": egress} {
			if _, err := f.components(cat, parts); err == nil || err.Error() != collector.ClassFormat {
				t.Errorf("%s %s: %v", s.code, name, err)
			}
		}
	}
}

// TestComponentGroups publishes a paid group once per region and leaves out a group priced 0 or at a price no catalog
// pricing has.
func TestComponentGroups(t *testing.T) {
	hour := func(code string, price int64, unit string) addon {
		a := addon{PlanCode: code, Pricings: []pricing{{Description: hourPrice, IntervalUnit: "none", Price: price, Quantity: quantity{Min: 1}, Type: "consumption"}}}
		a.Blobs.Commercial = &commercial{}
		a.Blobs.Commercial.Price.Unit = unit

		return a
	}
	group := func(price float64, regions ...string) pagePrice {
		var g pagePrice

		g.Prices.Hour.Price, g.Regions = price, regions

		return g
	}
	cat := &catalog{Addons: []addon{hour("publicip.ip.hour.consumption", 270000, ""), hour("publicip.ip.hour.consumption.LZ", 300000, ""), hour("volume.classic.consumption", 5900, volumeUnit)}}
	parts := []part{
		{product{PlanCode: "publicip.ip", Prices: []pagePrice{group(0.0027, "GRA11", "GRA11", "SBG5"), group(0.003, "EU-WEST-LZ-BRU-A"), group(0.004, "WAW1"), group(0, "UK1")}}, "public-ip", model.Component_COMPONENT_IPV4},
		{product{PlanCode: "volume.classic", Prices: []pagePrice{group(0.000059, "GRA11")}}, "block-storage", model.Component_COMPONENT_STORAGE_GIB},
	}

	offers, oErr := subsidiary{code: "FR", currency: "EUR"}.components(cat, parts)

	if oErr != nil {
		t.Fatal(oErr)
	}

	got := map[string]string{}

	for _, o := range offers {
		got[o.GetId()] = o.GetPrice().GetAmount()
	}

	want := map[string]string{
		"ovh:gra11:publicip.ip:on_demand:ipv4":            "0.0027",
		"ovh:sbg5:publicip.ip:on_demand:ipv4":             "0.0027",
		"ovh:eu-west-lz-bru-a:publicip.ip:on_demand:ipv4": "0.003",
		"ovh:gra11:volume.classic:on_demand:storage_gib":  "0.000059",
	}

	if !maps.Equal(got, want) || len(offers) != len(want) {
		t.Errorf("got %v", got)
	}
}

// TestPartAttrs gives traffic the free allowance its catalog prices 0, and nothing when the paid tier starts at the first
// GiB.
func TestPartAttrs(t *testing.T) {
	traffic := func(mins ...int64) addon {
		a := addon{Pricings: []pricing{{Description: hourlyPrices, IntervalUnit: "none", Quantity: quantity{Min: 1}, Type: "consumption"}}}
		a.Blobs.Commercial = &commercial{}
		a.Blobs.Commercial.Price.Unit = trafficUnit

		for _, m := range mins {
			a.Pricings = append(a.Pricings, pricing{Description: hourlyPrices, IntervalUnit: "none", Price: 1000000, Quantity: quantity{Min: m}, Type: "consumption"})
		}

		return a
	}
	egress := model.Component_COMPONENT_EGRESS_GIB

	if attrs, err := partAttrs(egress, traffic(1025)); err != nil || attrs[attrFreeAllowance] != "1024 GiB" {
		t.Errorf("tiered: %v %v", attrs, err)
	}

	if attrs, err := partAttrs(egress, traffic(1)); err != nil || len(attrs) != 0 {
		t.Errorf("flat: %v %v", attrs, err)
	}

	if _, err := partAttrs(egress, traffic()); err == nil {
		t.Error("no paid tier accepted")
	}

	if attrs, err := partAttrs(model.Component_COMPONENT_IPV4, addon{}); err != nil || len(attrs) != 0 {
		t.Errorf("address: %v %v", attrs, err)
	}
}

// TestBaseCode names the planCode an hourly addon prices and its variant.
func TestBaseCode(t *testing.T) {
	cases := map[string][2]string{
		"b3-8.consumption":                              {"b3-8", ""},
		"b3-8.consumption.LZ.EU":                        {"b3-8", "LZ.EU"},
		"publicip.ip.hour.consumption":                  {"publicip.ip", ""},
		"publicip.ip.hour.consumption.US-EAST-LZ-DAL-A": {"publicip.ip", "US-EAST-LZ-DAL-A"},
		"bandwidth_instance_out.consumption.SGP1":       {"bandwidth_instance_out", "SGP1"},
	}

	for code, want := range cases {
		if base, variant := baseCode(code); base != want[0] || variant != want[1] {
			t.Errorf("%s: got %s %s", code, base, variant)
		}
	}
}

// TestRate takes an address's "price for one hour" as its rate, but never as a flavor's hourly price.
func TestRate(t *testing.T) {
	address := addon{PlanCode: "publicip.ip.hour.consumption", Pricings: []pricing{{Description: hourPrice, IntervalUnit: "none", Price: 270000, Type: "consumption"}}}
	monthly := addon{PlanCode: "floatingip.floatingip.month.consumption", Pricings: []pricing{{Description: "price for one month", Interval: 1, IntervalUnit: "month", Price: 197000000, Type: "consumption"}}}

	if address.rate() != 270000 || address.hourly() != 0 || !address.isPart() {
		t.Errorf("address: rate %d hourly %d part %v", address.rate(), address.hourly(), address.isPart())
	}

	if monthly.rate() != 0 || monthly.isPart() {
		t.Errorf("monthly: rate %d part %v", monthly.rate(), monthly.isPart())
	}
}
