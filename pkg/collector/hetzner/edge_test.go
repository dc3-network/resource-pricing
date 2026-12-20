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

package hetzner

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

const pricesFile = fixtures + "/www.hetzner.com__resources_app_data_app_live_data_prices.json.json"

// override writes fixtures for the given URLs into a directory that replay reads before the recorded ones.
func override(t *testing.T, bodies map[string]string) *collector.HTTPClient {
	t.Helper()

	dir := t.TempDir()

	for u, body := range bodies {
		req, _ := http.NewRequest(http.MethodGet, u, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return collector.NewReplayClient(dir, fixtures)
}

// editPrices returns the recorded price list after edit has changed it.
func editPrices(t *testing.T, edit func(p map[string]product)) string {
	t.Helper()

	b, rErr := os.ReadFile(pricesFile)

	if rErr != nil {
		t.Fatal(rErr)
	}

	var list priceList

	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}

	edit(list.Products)
	out, mErr := json.Marshal(list)

	if mErr != nil {
		t.Fatal(mErr)
	}

	return string(out)
}

// boxHTML is a location box as the category pages render it.
func boxHTML(locations []string, key string, hidden string, traffic string) string {
	var flags strings.Builder

	for _, l := range locations {
		flags.WriteString(`<span class="location-flag"><i class="fi"></i><span class="flag-text">` + l + `</span></span>`)
	}

	return `<div class="location-box text-caption-2 box-1"><div class="location-details"><span class="location-label">eu-central</span>` + flags.String() + `</div><div class="location-data"><div class="traffic-info"><span class="traffic-info-amount">` + traffic + `</span></div><div class="detail-price"><ho-localization-provider><ho-price-container location="` + strings.Join(locations, ",") + `" product-key="` + key + `"><span class="visually-hidden">` + hidden + `</span></ho-price-container></ho-localization-provider></div></div></div>`
}

// rowHTML is a server type row as the category pages render it; an empty ram leaves the RAM cell out.
func rowHTML(name string, ram string, boxes ...string) string {
	cell := ""

	if ram != "" {
		cell = `<div class="cell ram-cell">` + ram + `</div>`
	}

	return `<div class="cloud-matrix-product not-available" style="order: 1;"><div class="cell name-cell"><div class="no-wrap">` + name + `</div></div><div class="cell cpu-cell">2<div class="arch-type-badge">Intel®/AMD</div></div>` + cell + `<div class="cell drive-cell">40 GB<div><span class="product-cloud-drive-label">NVMe</span></div></div><div class="product-details-container">` + strings.Join(boxes, "") + `</div></div>`
}

func pageHTML(rows ...string) string {
	return "<!doctype html><html><body>" + strings.Join(rows, "\n") + "</body></html>"
}

func TestServerTypes(t *testing.T) {
	eu := boxHTML([]string{"NBG1", "HEL1"}, "CLOUD_132+CLOUD_21", "€ 1,005.99 per month, excl. VAT", "20 TB")
	got, sErr := serverTypes([]byte(pageHTML(rowHTML(" CX23 ", "4 GB", eu))), "cost-optimized")

	if sErr != nil || len(got) != 1 {
		t.Fatalf("got %v %v", got, sErr)
	}

	want := serverType{name: "CX23", category: "cost-optimized", vcpu: "2", cpu: "Intel/AMD", memory: "4 GB", drive: "40 GB", driveType: "NVMe", unavailable: true, boxes: []box{{locations: []string{"NBG1", "HEL1"}, products: []string{"CLOUD_132", "CLOUD_21"}, monthly: "1005.99", traffic: "20 TB"}}}

	if g := got[0]; g.name != want.name || g.category != want.category || g.vcpu != want.vcpu || g.cpu != want.cpu || g.memory != want.memory || g.drive != want.drive || g.driveType != want.driveType || !g.unavailable || len(g.boxes) != 1 {
		t.Fatalf("got %+v", g)
	}

	if b := got[0].boxes[0]; !slices.Equal(b.locations, want.boxes[0].locations) || !slices.Equal(b.products, want.boxes[0].products) || b.monthly != want.boxes[0].monthly || b.traffic != want.boxes[0].traffic {
		t.Fatalf("box %+v", b)
	}

	// A row that does not parse fails the page rather than being skipped.
	bad := map[string]string{
		"no RAM":                       rowHTML("CX23", "", eu),
		"no location box":              rowHTML("CX23", "4 GB"),
		"location not a code":          rowHTML("CX23", "4 GB", boxHTML([]string{"Nuremberg"}, "CLOUD_132+CLOUD_21", "€ 5.99 per month, excl. VAT", "20 TB")),
		"price for other locations":    rowHTML("CX23", "4 GB", strings.Replace(eu, `location="NBG1,HEL1"`, `location="NBG1"`, 1)),
		"price including VAT":          rowHTML("CX23", "4 GB", boxHTML([]string{"NBG1"}, "CLOUD_132+CLOUD_21", "€ 7.13 per month, incl. VAT", "20 TB")),
		"price in another currency":    rowHTML("CX23", "4 GB", boxHTML([]string{"NBG1"}, "CLOUD_132+CLOUD_21", "$ 6.99 per month, excl. VAT", "20 TB")),
		"price without a product key":  rowHTML("CX23", "4 GB", boxHTML([]string{"NBG1"}, "", "€ 5.99 per month, excl. VAT", "20 TB")),
		"product key with empty entry": rowHTML("CX23", "4 GB", boxHTML([]string{"NBG1"}, "CLOUD_132+", "€ 5.99 per month, excl. VAT", "20 TB")),
	}

	for name, row := range bad {
		if _, err := serverTypes([]byte(pageHTML(row)), "x"); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A page without rows, such as load-balancer, has no server types.
	if got, err := serverTypes([]byte(pageHTML("<p>Load Balancer</p>")), "load-balancer"); err != nil || len(got) != 0 {
		t.Errorf("no rows: %v %v", got, err)
	}
}

func TestCategories(t *testing.T) {
	page := `<a href="/cloud/cost-optimized/">a</a><a href="https://www.hetzner.com/cloud/general-purpose">b</a><a href="/cloud/cost-optimized/">c</a><a href="/cloud/#174113">d</a><a href="/cloud-singapore/">e</a><a href="https://example.com/cloud/x/">f</a><a href="/cloud/regular-performance/#x">g</a>`
	got, cErr := categories([]byte(pageHTML(page)))

	if cErr != nil || !slices.Equal(got, []string{"cost-optimized", "general-purpose"}) {
		t.Fatalf("got %v %v", got, cErr)
	}
}

func TestResources(t *testing.T) {
	r, ok := resources(serverType{vcpu: "48", memory: "192 GB", drive: "960 GB"})

	// GB as the page states it: 192 GB is 178.81393432617188 GiB.
	if !ok || r.GetVcpu() != 48 || r.GetMemoryGib() != 178.81393432617188 || r.GetStorageGb() != 960 {
		t.Fatalf("got %v", r)
	}

	if r, ok := resources(serverType{vcpu: "2", memory: "4 GiB", drive: "1 TB"}); !ok || r.GetMemoryGib() != 4 || r.GetStorageGb() != 1000 {
		t.Fatalf("other units: %v", r)
	}

	for name, st := range map[string]serverType{"no vCPUs": {memory: "4 GB", drive: "40 GB"}, "unknown unit": {vcpu: "2", memory: "4 GX", drive: "40 GB"}, "no unit": {vcpu: "2", memory: "4", drive: "40 GB"}, "zero drive": {vcpu: "2", memory: "4 GB", drive: "0 GB"}} {
		if _, ok := resources(st); ok {
			t.Errorf("%s: resolved", name)
		}
	}
}

func TestTraffic(t *testing.T) {
	cases := map[string]string{"20 TB": "20", "0.5 TB": "0.5", "500 GB": "", "TB": "", "0 TB": "", "": ""}

	for in, want := range cases {
		if got, ok := traffic(in); got != want || ok != (want != "") {
			t.Errorf("%q: got %q %v", in, got, ok)
		}
	}
}

// eur returns the EUR prices of a location.
func eur(datacenter string, active bool, hourly string, monthly string) productLocation {
	return productLocation{Datacenter: datacenter, Active: active, Prices: amounts{Hourly: map[string]string{"EUR": hourly, "USD": "9"}, Monthly: map[string]string{"EUR": monthly, "USD": "9"}}}
}

func TestBoxPrice(t *testing.T) {
	prices := priceList{Products: map[string]product{
		"S":    {Locations: []productLocation{eur("NBG1", false, "1", "1"), eur("NBG1", true, "0.0088", "5.49"), eur("SIN", true, "0.0112", "6.99")}},
		"IPV4": {Locations: []productLocation{eur(allLocations, true, "0.0008", "0.50")}},
		"FREE": {Locations: []productLocation{eur("NBG1", true, "0", "5.49")}},
	}}
	p, pErr := boxPrice(box{products: []string{"S", "IPV4"}, monthly: "5.99"}, "NBG1", prices)

	// The server alone, net, hourly with its monthly cap; the inactive NBG1 entry is skipped.
	if pErr != nil || p.GetAmount() != "0.0088" || p.GetMonthlyCap() != "5.49" || p.GetCurrency() != "EUR" {
		t.Fatalf("got %v %v", p, pErr)
	}

	bad := map[string]struct {
		b box
		l string
	}{
		"sum differs":            {box{products: []string{"S", "IPV4"}, monthly: "6.49"}, "NBG1"},
		"server unpriced there":  {box{products: []string{"S", "IPV4"}, monthly: "5.99"}, "HEL1"},
		"unknown product":        {box{products: []string{"S", "X"}, monthly: "5.49"}, "NBG1"},
		"stated sum not decimal": {box{products: []string{"S"}, monthly: "5,49"}, "NBG1"},
		"no hourly price":        {box{products: []string{"FREE"}, monthly: "5.49"}, "NBG1"},
	}

	for name, c := range bad {
		if _, err := boxPrice(c.b, c.l, prices); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAt(t *testing.T) {
	prices := priceList{Products: map[string]product{"P": {Locations: []productLocation{eur(allLocations, true, "2", "2"), eur("NBG1", true, "1", "1"), eur("SIN", false, "3", "3")}}}}

	// A location's own price wins over the price for all locations, which an inactive location falls back to.
	if a, ok := prices.at("P", "NBG1"); !ok || a.Hourly["EUR"] != "1" {
		t.Errorf("own: %v", a)
	}

	if a, ok := prices.at("P", "SIN"); !ok || a.Hourly["EUR"] != "2" {
		t.Errorf("fallback: %v", a)
	}

	if _, ok := prices.at("Q", "NBG1"); ok {
		t.Error("unknown product resolved")
	}
}

// fakeTypes returns n server types each sold in the given locations, priced in a price list.
func fakeTypes(n int, locations []string) ([]serverType, priceList) {
	prices := priceList{Products: map[string]product{"IPV4": {Locations: []productLocation{eur(allLocations, true, "0.0008", "0.5")}}}}
	out := make([]serverType, 0, n)

	for i := range n {
		id := "S" + strconv.Itoa(i)
		p := product{}

		for _, l := range locations {
			p.Locations = append(p.Locations, eur(l, true, "0.01", "6"))
		}

		prices.Products[id] = p
		out = append(out, serverType{name: "T" + strconv.Itoa(i), category: "c", vcpu: "2", memory: "4 GB", drive: "40 GB", boxes: []box{{locations: locations, products: []string{id, "IPV4"}, monthly: "6.5"}}})
	}

	return out, prices
}

// TestOffersFormatChecks fails with format_changed when too few records or locations result or two types share a server
// product.
func TestOffersFormatChecks(t *testing.T) {
	six := []string{"A1", "B1", "C1", "D1", "E1", "F1"}
	ok, okPrices := fakeTypes(10, six)

	if res, err := offers(ok, okPrices); err != nil || len(res.Offers) != 60 || res.Offers[0].GetId() != "hetzner:a1:t0:on_demand" {
		t.Fatalf("baseline: %v", err)
	}

	few, fewPrices := fakeTypes(8, six)
	narrow, narrowPrices := fakeTypes(15, six[:4])
	shared, sharedPrices := fakeTypes(10, six)
	shared[1].boxes[0].products[0] = shared[0].boxes[0].products[0]

	cases := map[string]struct {
		types  []serverType
		prices priceList
	}{"too few records": {few, fewPrices}, "too few locations": {narrow, narrowPrices}, "shared server product": {shared, sharedPrices}}

	for name, c := range cases {
		if _, err := offers(c.types, c.prices); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A type listed again, on another page, keeps its first listing.
	again, againPrices := fakeTypes(10, six)
	again = append(again, serverType{name: "t0", category: "other", vcpu: "4", memory: "8 GB", drive: "80 GB", boxes: again[0].boxes})
	res, aErr := offers(again, againPrices)

	if aErr != nil || len(res.Offers) != 60 || res.Offers[0].GetAttrs()["plan_category"] != "c" {
		t.Fatalf("listed twice: %v", aErr)
	}

	// A type whose specs do not parse fails the source.
	broken, brokenPrices := fakeTypes(10, six)
	broken[3].memory = "4"

	if _, err := offers(broken, brokenPrices); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("broken specs: %v", err)
	}
}

func TestPlausible(t *testing.T) {
	cases := map[[2]int]bool{{3, 20}: true, {2, 26}: false, {3, 19}: false}

	for in, want := range cases {
		if got := plausible(in[0], in[1]); got != want {
			t.Errorf("%v: got %v", in, got)
		}
	}
}

// TestCollectFormatChecks fails the source with format_changed when the pages or the price list change shape.
func TestCollectFormatChecks(t *testing.T) {
	cases := map[string]map[string]string{
		"overview without category links": {overviewURL: pageHTML("<p>Cloud</p>")},
		"category page without rows":      {overviewURL + "general-purpose/": pageHTML("<p>General Purpose</p>")},
		"row that does not parse":         {overviewURL + "cost-optimized/": pageHTML(rowHTML("CX23", "", boxHTML([]string{"NBG1"}, "CLOUD_132+CLOUD_21", "€ 5.99 per month, excl. VAT", "20 TB")))},
		// The primary IPv4 is no longer the 0.50 the pages add to the server price.
		"page price disagrees": {pricesURL: editPrices(t, func(p map[string]product) { p["CLOUD_21"].Locations[0].Prices.Monthly["EUR"] = "0.60" })},
		// The page sells CCX63 in SIN, which the price list no longer prices.
		"location unpriced": {pricesURL: editPrices(t, func(p map[string]product) {
			c := p["CLOUD_152"]
			c.Locations = slices.DeleteFunc(c.Locations, func(l productLocation) bool { return l.Datacenter == "SIN" })
			p["CLOUD_152"] = c
		})},
	}

	for name, bodies := range cases {
		_, cErr := New(override(t, bodies)).Collect(context.Background())

		if cErr == nil || cErr.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, cErr)
		}
	}
}

// TestTrimFixture keeps the rows and category links the collector reads, and the price list's cloud products.
func TestTrimFixture(t *testing.T) {
	c := New(nil).(*Collector)
	row := rowHTML("CX23", "4 GB", boxHTML([]string{"NBG1"}, "CLOUD_132+CLOUD_21", "€ 5.99 per month, excl. VAT", "20 TB"))
	page := pageHTML(`<header><a href="/cloud/cost-optimized/">x</a><a href="/legal/">y</a></header><main><h1>Cost-Optimized</h1>` + row + `</main>`)
	req, _ := http.NewRequest(http.MethodGet, overviewURL+"cost-optimized/", nil)
	trimmed, tErr := c.TrimFixture(req, []byte(page))

	if tErr != nil || strings.Contains(string(trimmed), "legal") || strings.Contains(string(trimmed), "<h1>") {
		t.Fatalf("page: %s %v", trimmed, tErr)
	}

	slugs, _ := categories(trimmed)
	rows, rErr := serverTypes(trimmed, "cost-optimized")

	if !slices.Equal(slugs, []string{"cost-optimized"}) || rErr != nil || len(rows) != 1 || rows[0].boxes[0].monthly != "5.99" {
		t.Fatalf("trimmed page parses to %v %v %v", slugs, rows, rErr)
	}

	pricesReq, _ := http.NewRequest(http.MethodGet, pricesURL, nil)
	list, lErr := c.TrimFixture(pricesReq, []byte(`{"products": {"CLOUD_21": {"locations": []}, "ROBOT_432": {"locations": []}}, "views": [{"dataKey": "1"}]}`))

	if lErr != nil || string(list) != `{"products":{"CLOUD_21":{"locations":[]}}}` {
		t.Fatalf("prices: %s %v", list, lErr)
	}
}
