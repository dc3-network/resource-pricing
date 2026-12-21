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

package hqserv

import (
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// rowHTML is a plan table row as the Cyprus page renders it; an empty memory leaves the Memory cell out.
func rowHTML(cpu string, clock string, memory string, price string, href string) string {
	cell := ""

	if memory != "" {
		cell = `<td class="hq-spec" data-label="Memory"><div><b>` + memory + `</b><span>DDR4 ECC</span></div></td>`
	}

	return `<tr><td><span class="hq-flag">Deployed in 4 hours</span><div class="hq-cpu">` + cpu + `</div><div class="hq-clock">` + clock + `</div></td>` + cell + `<td class="hq-spec" data-label="Storage"><div><b>2&times; 800 GB</b><span>SSD</span></div></td><td class="hq-spec" data-label="IPv4"><div><b>1</b><span>usable</span></div></td><td class="hq-c-price"><div class="hq-price">` + price + `<i>/mo</i></div></td><td class="hq-c-buy"><a class="hq-buy" href="` + href + `">Order now</a></td></tr>`
}

// offerJSON is an Offer of the JSON-LD catalog.
func offerJSON(link string, price string, currency string, unit string) string {
	return `{"@type":"Offer","name":"x","url":"` + link + `","price":"` + price + `","priceCurrency":"` + currency + `","priceSpecification":{"@type":"UnitPriceSpecification","price":"` + price + `","priceCurrency":"` + currency + `","unitCode":"` + unit + `"}}`
}

// pageHTML is a Cyprus page with the given table rows and catalog offers.
func pageHTML(rows []string, offers ...string) string {
	return `<!doctype html><html><head><script type="application/ld+json">{"@context":"https://schema.org","@type":"BreadcrumbList","itemListElement":[]}</script><script type="application/ld+json">{"@context":"https://schema.org","@type":"Service","hasOfferCatalog":{"@type":"OfferCatalog","itemListElement":[` + strings.Join(offers, ",") + `]}}</script></head><body><table><tbody>` + strings.Join(rows, "\n") + `</tbody></table></body></html>`
}

var (
	goldRow   = rowHTML("2&times; Intel Xeon Gold 5120", "28 cores, 2.2 GHz, 56 threads", "128 GB", "€340", "https://www.hqserv.co.il/clients/store/dedicated-servers/cy-s005")
	goldOffer = offerJSON("https://www.hqserv.co.il/clients/store/dedicated-servers/cy-s005", "340", "EUR", "MON")
	cartRow   = rowHTML("Intel Xeon E5-2690", "8 cores, 2.9 GHz", "16 GB", "€110", "/clients/cart.php?a=add&amp;pid=20")
	cartOffer = offerJSON("https://www.hqserv.co.il/clients/cart.php?a=add&pid=20", "110.00", "EUR", "MON")
)

func TestPlans(t *testing.T) {
	got, pErr := plans([]byte(pageHTML([]string{goldRow, cartRow}, cartOffer, goldOffer)))

	if pErr != nil || len(got) != 2 {
		t.Fatalf("got %+v %v", got, pErr)
	}

	want := plan{cpu: "2× Intel Xeon Gold 5120", clock: "28 cores, 2.2 GHz, 56 threads", memory: "128 GB", storage: "2× 800 GB", diskType: "SSD", price: "€340 /mo", href: "https://www.hqserv.co.il/clients/store/dedicated-servers/cy-s005"}

	if got[0] != want || got[1].href != "/clients/cart.php?a=add&pid=20" {
		t.Fatalf("got %+v", got)
	}

	// A row that does not parse, or a catalog that does not list exactly the table's plans at their prices per month in EUR,
	// fails the page.
	bad := map[string]string{
		"no memory cell":       pageHTML([]string{rowHTML("Intel Xeon E5-2690", "8 cores, 2.9 GHz", "", "€110", "/clients/cart.php?a=add&amp;pid=20")}, cartOffer),
		"no order link":        pageHTML([]string{rowHTML("Intel Xeon E5-2690", "8 cores, 2.9 GHz", "16 GB", "€110", "")}, cartOffer),
		"no catalog":           pageHTML([]string{cartRow}),
		"plan not in catalog":  pageHTML([]string{goldRow, cartRow}, goldOffer, offerJSON("https://www.hqserv.co.il/clients/cart.php?a=add&pid=21", "110", "EUR", "MON")),
		"plan not in table":    pageHTML([]string{cartRow}, cartOffer, goldOffer),
		"catalog price":        pageHTML([]string{cartRow}, offerJSON("https://www.hqserv.co.il/clients/cart.php?a=add&pid=20", "99", "EUR", "MON")),
		"catalog currency":     pageHTML([]string{cartRow}, offerJSON("https://www.hqserv.co.il/clients/cart.php?a=add&pid=20", "110", "USD", "MON")),
		"catalog unit":         pageHTML([]string{cartRow}, offerJSON("https://www.hqserv.co.il/clients/cart.php?a=add&pid=20", "110", "EUR", "ANN")),
		"table price per year": pageHTML([]string{strings.Replace(cartRow, "/mo", "/yr", 1)}, cartOffer),
	}

	for name, page := range bad {
		if _, err := plans([]byte(page)); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, err := plans([]byte(strings.Replace(pageHTML([]string{cartRow}, cartOffer), `"@type":"Service",`, `"@type":"Service",,`, 1))); err == nil || err.Error() != collector.ClassDecode {
		t.Errorf("catalog not JSON: %v", err)
	}
}

func TestTaxIncluded(t *testing.T) {
	qa := func(q string, a string) []byte {
		return []byte(`<html><body><div class="hq-qa"><h3>Are there any hidden fees?</h3><p>No.</p></div><div class="hq-qa"><h3>` + q + `</h3><p>` + a + `</p></div></body></html>`)
	}

	if err := taxIncluded(qa("Are taxes included?", "For customers outside Israel, prices include all taxes and no VAT is added. Customers in Israel are charged VAT on top of the listed price.")); err != nil {
		t.Fatalf("got %v", err)
	}

	bad := map[string][]byte{
		"VAT added":    qa("Are taxes included?", "Prices exclude VAT, which is added at checkout."),
		"no question":  qa("Do you have a reseller program?", "For customers outside Israel, prices include all taxes and no VAT is added."),
		"no FAQ block": []byte(`<html><body><p>For customers outside Israel, prices include all taxes.</p></body></html>`),
	}

	for name, page := range bad {
		if err := taxIncluded(page); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// gold is a plan as the table states it.
func gold() plan {
	return plan{cpu: "2× Intel Xeon Gold 5120", clock: "28 cores, 2.2 GHz, 56 threads", memory: "128 GB", storage: "2× 800 GB", diskType: "SSD", price: "€340 /mo", href: "/x"}
}

func TestOffers(t *testing.T) {
	cart, e5 := gold(), gold()
	cart.cpu, e5.cpu = "Intel Xeon E5-2690", "Intel Xeon E5-2637 v3"

	res, oErr := offers([]plan{gold(), cart, e5})

	if oErr != nil || len(res.Offers) != 3 {
		t.Fatalf("got %v %v", res, oErr)
	}

	// Fewer plans than today's floor, two plans with one processor, or a plan that does not resolve fails the source.
	with := func(edit func(p *plan)) []plan {
		p := gold()
		edit(&p)

		return []plan{cart, e5, p}
	}

	bad := map[string][]plan{
		"two plans":       {gold(), cart},
		"duplicate sku":   {gold(), cart, gold()},
		"clock":           with(func(p *plan) { p.clock = "28 cores" }),
		"zero cores":      with(func(p *plan) { p.clock = "0 cores, 2.2 GHz" }),
		"memory unit":     with(func(p *plan) { p.memory = "128 PB" }),
		"storage":         with(func(p *plan) { p.storage = "2× SSD" }),
		"price":           with(func(p *plan) { p.price = "€340 /yr" }),
		"price not euros": with(func(p *plan) { p.price = "$340 /mo" }),
		"zero price":      with(func(p *plan) { p.price = "€0 /mo" }),
		"no processor":    with(func(p *plan) { p.cpu = " " }),
	}

	for name, list := range bad {
		if _, err := offers(list); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSize(t *testing.T) {
	cases := map[string]float64{"500 GB": 500, "1 TB": 1000, "2× 800 GB": 1600, "1,000 GB": 0}

	for in, want := range cases {
		got, ok := size(in)

		if got.unit.GB(got.n) != want || ok != (want > 0) {
			t.Errorf("%q: got %v %v", in, got, ok)
		}
	}
}
