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

package amd

import (
	"encoding/json"
	"html"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func isFormat(err error) bool {
	return err != nil && err.Error() == collector.ClassFormat
}

// value is a field with a display value v (a string or a list of strings) and suffix.
func value(v any, suffix string) element {
	b, _ := json.Marshal(v)

	return element{FormatValue: b, Suffix: suffix}
}

// epyc is a priced EPYC processor as the page states it, in series s.
func epyc(n int, s string) item {
	tdp := value([]string{"280"}, "W")
	tdp.Separator = " / "

	return item{Elements: map[string]element{keyName: value("AMD EPYC™ "+strconv.Itoa(9000+n), ""), keySeries: value([]string{s}, ""), keyCores: value("32", ""), keyThreads: value("64", ""), keyBase: value("3.55 GHz", ""), keyBoost: value("Up to 4.4 GHz", ""), keyL3: value("256 MB", ""), keySocket: value([]string{"SP5"}, ""), keyTDP: tdp, keyOPN: value("100-000001148​", ""), keyOneKPrice: value("3694", priceSuffix), "launchDate": value("10/10/2024", "")}}
}

// opteron is an unpriced Opteron as the page states it.
func opteron(n int) item {
	return item{Elements: map[string]element{keyName: value("AMD Opteron™ "+strconv.Itoa(6000+n), ""), keyCores: value("4", ""), keyOPN: value("n/a", ""), keyOneKPrice: {}}}
}

// listingOf has priced EPYCs spread over series series, then unpriced Opterons up to minItems processors.
func listingOf(priced int, series int) *listing {
	l := &listing{}

	for i := range priced {
		l.Items = append(l.Items, epyc(i, "EPYC "+strconv.Itoa(i%series)+" Series"))
	}

	for i := len(l.Items); i < minItems; i++ {
		l.Items = append(l.Items, opteron(i))
	}

	return l
}

// pageOf is a page embedding l as the specifications page does, after another data-json attribute that holds no items.
func pageOf(l *listing) []byte {
	b, _ := json.Marshal(l)

	return []byte(`<html><body><div data-json="{&#34;menu&#34;:[]}"></div><div class="table" data-json="` + html.EscapeString(string(b)) + `"></div></body></html>`)
}

func TestRecords(t *testing.T) {
	l, pErr := parse(pageOf(listingOf(minPriced, minSeries)))

	if pErr != nil {
		t.Fatal(pErr)
	}

	res, rErr := records(l)

	if rErr != nil || len(res.Prices) != minPriced {
		t.Fatalf("got %v", rErr)
	}

	p := res.Prices[0]
	want := map[string]string{"series": "EPYC 0 Series", "cores": "32", "threads": "64", "base_clock_ghz": "3.55", "boost_clock_ghz": "4.4", "l3_cache_mb": "256", "tdp_w": "280", "socket": "SP5"}

	if p.GetId() != "amd:cpu:epyc-9000" || p.GetModel() != "EPYC 9000" || p.GetMpn() != "100-000001148" || !maps.Equal(p.GetSpecs(), want) || p.GetPrice().GetAmount() != "3694" || p.GetPrice().GetQuantityBasis() != quantityBasis || p.GetPrice().GetType() != model.ListPriceType_LIST_PRICE_TYPE_LIST {
		t.Fatalf("got %v", p)
	}

	// Two TDPs are joined as displayed; a product ID AMD does not state is no mpn.
	l.Items[0].Elements[keyTDP] = element{FormatValue: []byte(`["155","170"]`), Suffix: "W", Separator: " / "}
	l.Items[0].Elements[keyOPN] = value("n/a", "")
	res, rErr = records(l)

	if rErr != nil || res.Prices[0].GetSpecs()["tdp_w"] != "155 / 170" || res.Prices[0].GetMpn() != "" {
		t.Fatalf("got %v %v", res.Prices[0], rErr)
	}
}

// TestFloors fails with format_changed when the page lists implausibly few processors, priced EPYCs or series, or states
// the cores and threads of too few.
func TestFloors(t *testing.T) {
	if _, err := parse(pageOf(&listing{Items: listingOf(minPriced, minSeries).Items[:minItems-1]})); !isFormat(err) {
		t.Errorf("too few processors: %v", err)
	}

	for name, l := range map[string]*listing{"too few priced": listingOf(minPriced-1, minSeries), "too few series": listingOf(minPriced, minSeries-1)} {
		if _, err := records(l); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	l := listingOf(minPriced, minSeries)
	unstated := int(float64(minPriced)*(1-minSpecCoverage)) + 1

	for i := range unstated {
		delete(l.Items[i].Elements, keyCores)
	}

	if _, err := records(l); !isFormat(err) {
		t.Errorf("cores unstated for %d: %v", unstated, err)
	}

	l = listingOf(minPriced, minSeries)
	delete(l.Items[0].Elements, keyCores)

	if res, err := records(l); err != nil || res.Prices[0].GetSpecs()["cores"] != "" {
		t.Errorf("cores unstated for one: %v", err)
	}
}

// TestFormatChecks fails with format_changed when the page has no listing or a field is in a form the collector does not
// know.
func TestFormatChecks(t *testing.T) {
	for name, page := range map[string]string{"no listing": `<html><div data-json="{&#34;menu&#34;:[]}"></div></html>`, "not JSON": `<html><div data-json="{items"></div></html>`} {
		if _, err := parse([]byte(page)); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	fields := map[string]element{
		"price in EUR":     value("3694", " EUR"),
		"price not number": value("TBD", priceSuffix),
		"clock in MHz":     value("3550 MHz", ""),
		"cache in MiB":     value("256 MiB", ""),
		"cores not count":  value("32 cores", ""),
		"TDP in kW":        value([]string{"0.28"}, "kW"),
		"object value":     {FormatValue: []byte(`{"v":1}`)},
	}
	keys := map[string]string{"price in EUR": keyOneKPrice, "price not number": keyOneKPrice, "clock in MHz": keyBase, "cache in MiB": keyL3, "cores not count": keyCores, "TDP in kW": keyTDP, "object value": keySocket}

	for name, e := range fields {
		l := listingOf(minPriced, minSeries)
		l.Items[3].Elements[keys[name]] = e

		if _, err := records(l); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	l := listingOf(minPriced, minSeries)
	l.Items[1].Elements[keyName] = l.Items[0].Elements[keyName]

	if _, err := records(l); !isFormat(err) {
		t.Errorf("duplicate id: %v", err)
	}
}

// TestTrimFixture keeps only the listing's read fields, from which the same records result.
func TestTrimFixture(t *testing.T) {
	page := pageOf(listingOf(minPriced, minSeries))
	trimmed, tErr := New(nil).(*Collector).TrimFixture(nil, page)

	if tErr != nil || strings.Contains(string(trimmed), "launchDate") || strings.Contains(string(trimmed), "menu") {
		t.Fatalf("trimmed: %v", tErr)
	}

	want, _ := parse(page)
	got, gErr := parse(trimmed)

	if gErr != nil {
		t.Fatal(gErr)
	}

	a, aErr := records(want)
	b, bErr := records(got)

	if aErr != nil || bErr != nil || len(a.Prices) != len(b.Prices) || a.Prices[0].String() != b.Prices[0].String() {
		t.Fatalf("records differ: %v %v", aErr, bErr)
	}

	if _, err := New(nil).(*Collector).TrimFixture(nil, []byte("<html></html>")); !isFormat(err) {
		t.Errorf("no listing: %v", err)
	}
}
