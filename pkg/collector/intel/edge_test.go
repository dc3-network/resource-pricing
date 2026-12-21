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

package intel

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func isFormat(err error) bool {
	return err != nil && err.Error() == collector.ClassFormat
}

// homeHTML is an ARK home page with the Xeon family's label and a panel linking n series pages, plus another family.
func homeHTML(label string, n int) string {
	var links strings.Builder

	for i := range n {
		links.WriteString(`<div class="product"><span class="name"><a class="ark-accessible-color" href="/content/www/us/en/ark/products/series/` + strconv.Itoa(1000+i) + `/intel-xeon-series.html">Series</a></span></div>`)
	}

	return `<!doctype html><html><body><div class="product-category Processors" data-panel-key="PanelLabel29035"><span class="name">Intel Atom® Processor</span></div><div class="product-category Processors" data-panel-key="PanelLabel595"><span class="name">` + label + `</span></div><div class="products processors" data-parent-panel-key="PanelLabel29035"><a href="/content/www/us/en/ark/products/series/1/intel-atom.html">Atom</a></div><div class="products processors" data-parent-panel-key="PanelLabel595">` + links.String() + `<a href="/content/www/us/en/ark/products/series/1000/intel-xeon-series.html">duplicate</a><a href="/content/www/us/en/products/details/processors/xeon.html">not a series</a></div></body></html>`
}

func TestXeonSeries(t *testing.T) {
	got, sErr := xeonSeries([]byte(homeHTML(xeonFamily, minSeries)))

	if sErr != nil || len(got) != minSeries || got[0] != "/content/www/us/en/ark/products/series/1000/intel-xeon-series.html" {
		t.Fatalf("got %v %v", got, sErr)
	}

	for name, page := range map[string]string{"no Xeon family": homeHTML("Intel® Xeon® Server Processors", minSeries), "too few series": homeHTML(xeonFamily, minSeries-1)} {
		if _, err := xeonSeries([]byte(page)); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Trimming keeps what xeonSeries reads.
	trimmed, tErr := trimHome([]byte(homeHTML(xeonFamily, minSeries)))
	again, aErr := xeonSeries(trimmed)

	if tErr != nil || aErr != nil || !slices.Equal(again, got) || strings.Contains(string(trimmed), "Atom") {
		t.Fatalf("trimmed %s: %v %v %v", trimmed, again, tErr, aErr)
	}
}

// rowHTML is a series page row as ARK renders it.
func rowHTML(id string, linked string, name string) string {
	return `<tr class="blank-table-row seg-server" data-filter="Server" data-product-id="` + id + `"><td class="ark-product-name ark-accessible-color component" data-value="1"><div class="add-compare-wrap"><label class="containerCB component"><input class="compare-checkbox compare-toggle" data-product-id="` + id + `" type="checkbox"></label><a href="/content/www/us/en/products/sku/` + linked + `/intel-xeon-6980p-processor-504m-cache-2-00-ghz/specifications.html">` + name + `</a></div></td><td class="" data-value="">Q3&#39;24</td><td class="" data-value="128">128</td></tr>`
}

func seriesHTML(rows ...string) string {
	return `<!doctype html><html><body><table><thead><tr><th data-col="productName">Product Name</th></tr></thead><tbody>` + strings.Join(rows, "") + `</tbody></table></body></html>`
}

func TestSeriesProducts(t *testing.T) {
	page := seriesHTML(rowHTML("240777", "240777", " Intel® Xeon® 6980P Processor "), rowHTML("246355", "246355", "Intel® Xeon® 6268P-B processor"))
	got, sErr := seriesProducts([]byte(page))

	if sErr != nil || !slices.Equal(got, []product{{id: "240777", name: "Intel® Xeon® 6980P Processor"}, {id: "246355", name: "Intel® Xeon® 6268P-B processor"}}) {
		t.Fatalf("got %v %v", got, sErr)
	}

	for name, row := range map[string]string{"no name": rowHTML("240777", "240777", ""), "links another product": rowHTML("240777", "240778", "Intel® Xeon® 6980P Processor")} {
		if _, err := seriesProducts([]byte(seriesHTML(row))); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}

		// A trimmed page fails as the page does.
		trimmed, tErr := trimSeries([]byte(seriesHTML(row)))

		if _, err := seriesProducts(trimmed); tErr != nil || !isFormat(err) {
			t.Errorf("%s trimmed: %v %v", name, tErr, err)
		}
	}

	trimmed, tErr := trimSeries([]byte(page))
	again, aErr := seriesProducts(trimmed)

	if tErr != nil || aErr != nil || !slices.Equal(again, got) {
		t.Fatalf("trimmed %s: %v %v %v", trimmed, again, tErr, aErr)
	}
}

func TestListPrice(t *testing.T) {
	cases := []struct {
		display, amount, amountMax string
	}{
		{"$13955.00", "13955", ""},
		{"$245.00-$249.00", "245", "249"},
		{"$245.00 - $249.00", "245", "249"},
		{"$99.50", "99.5", ""},
		// A range of one price is that price.
		{"$245.00-$245.00", "245", ""},
	}

	for _, c := range cases {
		p, pErr := listPrice(c.display)

		if pErr != nil || p.GetAmount() != c.amount || p.GetAmountMax() != c.amountMax || p.GetType() != model.ListPriceType_LIST_PRICE_TYPE_RCP || p.GetCurrency() != "USD" || p.GetQuantityBasis() != 0 {
			t.Errorf("%q: got %v %v", c.display, p, pErr)
		}
	}

	// No price, or zero: left out.
	for _, display := range []string{"", "$0.00"} {
		if p, pErr := listPrice(display); p != nil || pErr != nil {
			t.Errorf("%q: got %v %v", display, p, pErr)
		}
	}

	for _, display := range []string{"13955.00", "€13955.00", "$13,955.00", "$249.00-$245.00", "$245.00-", "TBD", "$1e3"} {
		if _, err := listPrice(display); !isFormat(err) {
			t.Errorf("%q: %v", display, err)
		}
	}
}

func TestBatchPrices(t *testing.T) {
	ids := []string{"1", "2", "3"}
	got, bErr := batchPrices(ids, []*rcpItem{{ID: "1", DisplayPrice: "$800.00"}, nil, {ID: "3", DisplayPrice: ""}})

	if bErr != nil || len(got) != 1 || got["1"].GetAmount() != "800" {
		t.Fatalf("got %v %v", got, bErr)
	}

	bad := map[string][]*rcpItem{
		"fewer entries than ids": {{ID: "1", DisplayPrice: "$800.00"}, nil},
		"unrequested product":    {{ID: "1", DisplayPrice: "$800.00"}, {ID: "4", DisplayPrice: "$800.00"}, nil},
		"product twice":          {{ID: "1", DisplayPrice: "$800.00"}, {ID: "1", DisplayPrice: "$800.00"}, nil},
		"price does not parse":   {{ID: "1", DisplayPrice: "800"}, nil, nil},
	}

	for name, items := range bad {
		if _, err := batchPrices(ids, items); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// cell is a compare page's desktop and mobile cells of one product and key.
func cell(id string, key string, value string) string {
	return `<td data-product-id="` + id + `" data-orig-sort="-1" data-sort-value="x" data-key="` + key + `"><span class="tablesaw-cell-content">` + value + `</span></td><td><span class="tablesaw-cell-content" data-product-id="` + id + `" data-key="` + key + `"><span>mobile</span></span></td>`
}

func TestCompareSpecs(t *testing.T) {
	page := `<html><body><table><tr class="CoreCount"><td class="row-title"><div class="row-text">Total Cores</div></td>` + cell("1", "CoreCount", "\n 128 ") + cell("2", "CoreCount", "8") + `</tr><tr>` + cell("1", "Cache", "35 MB Intel&reg; Smart Cache") + cell("1", "VTX", "Yes") + `</tr></table></body></html>`
	got, cErr := compareSpecs(strings.NewReader(page), specKeys)
	want := map[string]map[string]string{"1": {"CoreCount": "128", "Cache": "35 MB Intel® Smart Cache"}, "2": {"CoreCount": "8"}}

	if cErr != nil || !maps.EqualFunc(got, want, maps.Equal) {
		t.Fatalf("got %v %v", got, cErr)
	}

	// A product stating a key twice the same way is fine; two different values fail.
	if _, err := compareSpecs(strings.NewReader(page+cell("2", "CoreCount", "8")), specKeys); err != nil {
		t.Errorf("repeated value: %v", err)
	}

	if _, err := compareSpecs(strings.NewReader(page+cell("2", "CoreCount", "16")), specKeys); !isFormat(err) {
		t.Errorf("conflicting values: %v", err)
	}

	trimmed, tErr := trimCompare([]byte(page))
	again, aErr := compareSpecs(strings.NewReader(string(trimmed)), specKeys)

	if tErr != nil || aErr != nil || !maps.EqualFunc(again, want, maps.Equal) || strings.Contains(string(trimmed), "mobile") {
		t.Fatalf("trimmed %s: %v %v %v", trimmed, again, tErr, aErr)
	}
}

func TestPublishedSpecs(t *testing.T) {
	got := publishedSpecs(map[string]string{"CoreCount": "128", "ThreadCount": "256", "ClockSpeed": "2.00 GHz", "ClockSpeedMax": "800 MHz", "Cache": "35 MB Intel® Smart Cache", "MaxTDP": "500 W", "ProcessorBasePower": "200 W"})
	want := map[string]string{"cores": "128", "threads": "256", "base_frequency_ghz": "2.00", "max_turbo_frequency_mhz": "800", "cache_mb": "35", "tdp_w": "500", "processor_base_power_w": "200"}

	if !maps.Equal(got, want) {
		t.Fatalf("got %v", got)
	}

	// Values in another form are left out: a cache without a unit, a count that is not one.
	if got := publishedSpecs(map[string]string{"Cache": "10240", "CoreCount": "8 + 4", "MaxTDP": "W", "ClockSpeed": "2 GHzs"}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestCovered(t *testing.T) {
	ids := make([]string, 10)
	specs := map[string]map[string]string{}

	for i := range ids {
		ids[i] = strconv.Itoa(i)
		specs[ids[i]] = map[string]string{"cores": "8", "threads": "16"}
	}

	if !covered(ids, specs) {
		t.Fatal("all stated")
	}

	delete(specs["0"], "threads")

	if !covered(ids, specs) {
		t.Fatal("90% stated")
	}

	delete(specs, "1")

	if covered(ids, specs) {
		t.Fatal("80% stated")
	}
}

func TestModelName(t *testing.T) {
	cases := map[string]string{
		"Intel® Xeon® 6980P Processor":          "Xeon 6980P",
		"Intel® Xeon® 6268P-B processor":        "Xeon 6268P-B",
		"Intel® Xeon® Processor E5-2690 v4":     "Xeon E5-2690 v4",
		"Intel® Xeon® Platinum 8480+ Processor": "Xeon Platinum 8480+",
		"Intel® Xeon® CPU Max 9480 Processor":   "Xeon CPU Max 9480",
		"Intel® Processor":                      "",
	}

	for name, want := range cases {
		if got := modelName(name); got != want {
			t.Errorf("%q: got %q", name, got)
		}
	}
}

// productsAndPrices returns n products priced 100 each.
func productsAndPrices(n int) ([]product, map[string]*model.ListPrice) {
	products := make([]product, n)
	prices := map[string]*model.ListPrice{}

	for i := range products {
		id := strconv.Itoa(i)
		products[i] = product{id: id, name: "Intel® Xeon® Gold " + id + " Processor"}
		prices[id] = &model.ListPrice{Type: model.ListPriceType_LIST_PRICE_TYPE_RCP, Currency: currency, Amount: "100"}
	}

	return products, prices
}

func TestRecords(t *testing.T) {
	products, prices := productsAndPrices(minProducts)
	products = append(products, product{id: "x", name: "Intel® Xeon® Unpriced Processor"})
	res, rErr := records(products, prices, map[string]map[string]string{"0": {"cores": "8"}}, false)

	if rErr != nil || len(res.Prices) != minProducts {
		t.Fatalf("got %v", rErr)
	}

	if p := res.Prices[0]; p.GetId() != "intel:cpu:xeon-gold-0" || p.GetModel() != "Xeon Gold 0" || p.GetSpecs()["cores"] != "8" || p.GetPrice() != prices["0"] {
		t.Fatalf("got %v", p)
	}

	few, fewPrices := productsAndPrices(minPriced - 1)
	bad := map[string]func() error{
		"too few products": func() error {
			_, err := records(products[:minProducts-1], prices, nil, false)
			return err
		},
		"too few prices": func() error {
			// minProducts products, the ones after the first minPriced-1 unpriced.
			_, err := records(append(few, products[minPriced-1:minProducts]...), fewPrices, nil, false)
			return err
		},
		"no model": func() error {
			_, err := records([]product{{id: "0", name: "Intel® Processor"}}, prices, nil, true)
			return err
		},
		"two products, one id": func() error {
			_, err := records([]product{{id: "0", name: "Intel® Xeon® Gold 5 Processor"}, {id: "1", name: "Intel® Xeon® Processor Gold 5"}}, prices, nil, true)
			return err
		},
	}

	for name, run := range bad {
		if err := run(); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A capped run (fixture recording and replay) reads a few series only.
	if res, err := records(few, fewPrices, nil, true); err != nil || len(res.Prices) != minPriced-1 {
		t.Errorf("capped: %v", err)
	}
}
