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

package sandisk

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func isFormat(err error) bool {
	return err != nil && err.Error() == collector.ClassFormat
}

// features is an SSD classification with the features fs (short code to values), as the API states them.
func features(fs map[string][]string) classification {
	cl := classification{Code: "cc_ssd"}

	for k, vals := range fs {
		f := feature{CodeShort: k, Name: k}

		if k == featEndurance {
			f.Name = enduranceName
		}

		for _, s := range vals {
			f.FeatureValues = append(f.FeatureValues, featureValue{Value: s})
		}

		cl.Features = append(cl.Features, f)
	}

	return cl
}

// ssd is a priced variant n as the product endpoint states it.
func ssd(n int) variant {
	return variant{
		Code:            "SDSP8" + strconv.Itoa(1000+n) + "TAH-000E0",
		Name:            "SANDISK Optimus GX PRO 850X NVMe™ SSD with Heatsink - 1TB",
		PriceData:       &price{CurrencyIso: "USD", PriceType: regularPrice, Value: "349.99"},
		Qualifiers:      []qualifier{{Qualifier: qualThermal, Value: "With Heatsink"}, {Qualifier: qualCapacity, Value: "1 TB"}, {Qualifier: qualFormFactor, Value: "M.2 2280"}},
		Classifications: []classification{features(map[string][]string{featFormFactor: {"M.2 2280 S3-M"}, featInterface: {"PCIe 4.0 x4"}, featNAND: {"Sandisk TLC 3D NAND", "Sandisk 3D NAND"}, featProtocol: {"NVMe"}, featEndurance: {"1,200"}}), {Code: "cc_shipping", Features: []feature{{CodeShort: "weight", FeatureValues: []featureValue{{Value: "5.8"}}}}}},
	}
}

// pricedRecords is n records of distinct priced variants.
func pricedRecords(n int) []*model.HardwarePrice {
	var out []*model.HardwarePrice

	for i := range n {
		v := ssd(i)
		p, _ := record(&v)
		out = append(out, p)
	}

	return out
}

// searchFamily is a family as the search lists it: an SSD of internal drives, priced or not.
func searchFamily(code string, priced bool) family {
	f := family{Code: code, Categories: []category{{Code: "cat_internal"}, {Code: ssdCategory}}}

	if priced {
		f.PriceData = &price{CurrencyIso: "USD", PriceType: regularPrice, Value: "89.99"}
	}

	return f
}

// searchList is minFamilies families, the first priced of them priced.
func searchList(priced int) []family {
	var out []family

	for i := range minFamilies {
		out = append(out, searchFamily("family-"+strconv.Itoa(i), i < priced))
	}

	return out
}

func TestRecords(t *testing.T) {
	outlet := ssd(1)
	outlet.Classifications = append(outlet.Classifications, classification{Code: "cc_optionalProductFilter", Features: []feature{{CodeShort: featCondition, Name: "Condition", FeatureValues: []featureValue{{Value: "Outlet"}}}}})
	unpriced := ssd(2)
	unpriced.PriceData = nil
	recs, rErr := familyRecords(&family{Code: "f", Variants: []variant{ssd(0), outlet, unpriced}})

	if rErr != nil || len(recs) != 1 {
		t.Fatalf("got %d %v", len(recs), rErr)
	}

	p := recs[0]
	want := map[string]string{"capacity": "1 TB", "endurance_tbw": "1200", "form_factor": "M.2 2280 S3-M", "interface": "PCIe 4.0 x4", "nand": "Sandisk TLC 3D NAND, Sandisk 3D NAND", "protocol": "NVMe", "thermal": "With Heatsink"}

	if p.GetId() != "sandisk:ssd:sdsp81000tah-000e0" || p.GetMpn() != "SDSP81000TAH-000E0" || p.GetModel() != "SANDISK Optimus GX PRO 850X NVMe SSD with Heatsink - 1TB" || !maps.Equal(p.GetSpecs(), want) || p.GetPrice().GetAmount() != "349.99" || p.GetPrice().GetQuantityBasis() != 1 || p.GetPrice().GetCurrency() != "USD" || p.GetPrice().GetType() != model.ListPriceType_LIST_PRICE_TYPE_LIST || p.GetCategory() != model.HardwareCategory_HARDWARE_CATEGORY_SSD {
		t.Fatalf("got %v", p)
	}

	// Without the form factor and endurance features: the qualifier's form factor and no endurance; no heatsink qualifier.
	v := ssd(0)
	v.Classifications = []classification{features(map[string][]string{featProtocol: {"SATA"}})}
	v.Qualifiers = []qualifier{{Qualifier: qualCapacity, Value: "1.92 TB"}, {Qualifier: qualFormFactor, Value: "2.5-Inch"}}
	v.PriceData.Value = "1255.90"
	p, rErr = record(&v)

	if rErr != nil || !maps.Equal(p.GetSpecs(), map[string]string{"capacity": "1.92 TB", "form_factor": "2.5-Inch", "protocol": "SATA"}) || p.GetPrice().GetAmount() != "1255.9" {
		t.Fatalf("got %v %v", p, rErr)
	}
}

// TestPricedFamilies keeps each priced SSD family once, in search order.
func TestPricedFamilies(t *testing.T) {
	all := searchList(minPricedFamilies)
	notSSD := searchFamily("hdd", true)
	notSSD.Categories = []category{{Code: "cat_internal"}}
	all = append(all, notSSD, searchFamily("family-0", true))
	codes, pErr := pricedFamilies(all)

	if pErr != nil || len(codes) != minPricedFamilies || codes[0] != "family-0" || strings.Join(codes, ",") != strings.Join(codes[:minPricedFamilies], ",") {
		t.Fatalf("got %v %v", codes, pErr)
	}

	for _, c := range codes {
		if c == "hdd" {
			t.Fatal("family outside Solid State (SSD) kept")
		}
	}
}

// TestFloors fails with format_changed when the search lists implausibly few families or priced families, or implausibly
// few records, or records with a form factor, result.
func TestFloors(t *testing.T) {
	if _, err := pricedFamilies(searchList(minPricedFamilies)[:minFamilies-1]); !isFormat(err) {
		t.Errorf("too few families: %v", err)
	}

	if _, err := pricedFamilies(searchList(minPricedFamilies - 1)); !isFormat(err) {
		t.Errorf("too few priced families: %v", err)
	}

	if _, err := records(pricedRecords(minPriced - 1)); !isFormat(err) {
		t.Errorf("too few records: %v", err)
	}

	recs, coverage := pricedRecords(minPriced), minSpecCoverage
	unstated := int(float64(minPriced)*(1-coverage)) + 1

	for i := range unstated {
		delete(recs[i].Specs, "form_factor")
	}

	if _, err := records(recs); !isFormat(err) {
		t.Errorf("form factor unstated for %d: %v", unstated, err)
	}

	recs = pricedRecords(minPriced)
	delete(recs[0].Specs, "form_factor")

	if res, err := records(recs); err != nil || len(res.Prices) != minPriced {
		t.Errorf("form factor unstated for one: %v", err)
	}
}

// TestFormatChecks fails with format_changed when two records share an id, a family has no code, or a variant's price,
// capacity or endurance is in a form the collector does not know.
func TestFormatChecks(t *testing.T) {
	recs := pricedRecords(minPriced)
	recs[1].Id = recs[0].GetId()

	if _, err := records(recs); !isFormat(err) {
		t.Errorf("duplicate id: %v", err)
	}

	all := searchList(minPricedFamilies)
	all[3].Code = ""

	if _, err := pricedFamilies(all); !isFormat(err) {
		t.Errorf("family without code: %v", err)
	}

	edits := map[string]func(v *variant){
		"sale price":       func(v *variant) { v.PriceData.PriceType = "SALE" },
		"price in EUR":     func(v *variant) { v.PriceData.CurrencyIso = "EUR" },
		"price not number": func(v *variant) { v.PriceData.Value = "TBD" },
		"price zero":       func(v *variant) { v.PriceData.Value = "0" },
		"no part number":   func(v *variant) { v.Code = "" },
		"capacity in TiB":  func(v *variant) { v.Qualifiers[1].Value = "1 TiB" },
		"no capacity":      func(v *variant) { v.Qualifiers = v.Qualifiers[:1] },
		"endurance in DWPD": func(v *variant) {
			v.Classifications[0] = features(map[string][]string{featEndurance: {"1"}})
			v.Classifications[0].Features[0].Name = "Endurance (DWPD)"
		},
		"endurance not TBW": func(v *variant) { v.Classifications[0] = features(map[string][]string{featEndurance: {"1.2K"}}) },
	}

	for name, edit := range edits {
		v := ssd(0)
		edit(&v)

		if _, err := familyRecords(&family{Code: "f", Variants: []variant{v}}); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// pages serves the search as pages of size families, each family priced, and every family with one priced variant.
type pages struct {
	families int
	size     int
	requests int
	omit     bool
}

func (s *pages) RoundTrip(req *http.Request) (*http.Response, error) {
	s.requests++
	var body any

	if strings.HasSuffix(req.URL.Path, "/search") {
		n, _ := strconv.Atoi(req.URL.Query().Get("currentPage"))
		p := searchPage{Pagination: &pagination{TotalPages: (s.families + s.size - 1) / s.size, TotalResults: s.families}}

		for i := n * s.size; i < min((n+1)*s.size, s.families); i++ {
			p.Products = append(p.Products, searchFamily("family-"+strconv.Itoa(i), true))
		}

		if s.omit {
			p.Pagination = nil
		}

		body = p
	} else {
		n, _ := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/wdwebservices/v2/us/products/family-"))
		body = family{Code: "family-" + strconv.Itoa(n), Variants: []variant{ssd(n)}}
	}

	b, _ := json.Marshal(body)

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
}

// TestSearchPages walks the search's pages up to its last, then requests each priced family once.
func TestSearchPages(t *testing.T) {
	s := &pages{families: minPriced, size: 20}
	res, cErr := New(collector.NewHTTPClient(collector.WithTransport(s), collector.WithRateLimit(1000))).Collect(context.Background())

	if cErr != nil || len(res.Prices) != minPriced || s.requests != 3+minPriced {
		t.Fatalf("got %d requests: %v", s.requests, cErr)
	}

	s = &pages{families: minPriced, size: 20, omit: true}

	if _, err := New(collector.NewHTTPClient(collector.WithTransport(s), collector.WithRateLimit(1000))).Collect(context.Background()); !isFormat(err) {
		t.Errorf("no pagination: %v", err)
	}

	// The client's page cap (fixture recording and replay) stops the walk, leaving too few families.
	s = &pages{families: minPriced, size: 20}

	if _, err := New(collector.NewHTTPClient(collector.WithTransport(s), collector.WithRateLimit(1000), collector.WithMaxPages(1))).Collect(context.Background()); !isFormat(err) || s.requests != 1 {
		t.Errorf("page cap: %d requests, %v", s.requests, err)
	}
}

// TestTrimFixture keeps only the fields and features the collector reads, from which the same records result.
func TestTrimFixture(t *testing.T) {
	c := New(nil).(*Collector)
	f := family{Code: "f", Variants: []variant{ssd(0), ssd(1)}}
	raw, _ := json.MarshalIndent(f, "", "   ")
	req := &http.Request{URL: &url.URL{Path: "/wdwebservices/v2/us/products/f"}}
	trimmed, tErr := c.TrimFixture(req, raw)

	if tErr != nil || bytes.Contains(trimmed, []byte("weight")) || len(trimmed) >= len(raw) {
		t.Fatalf("trimmed: %v", tErr)
	}

	var got family

	if err := json.Unmarshal(trimmed, &got); err != nil {
		t.Fatal(err)
	}

	a, aErr := familyRecords(&f)
	b, bErr := familyRecords(&got)

	if aErr != nil || bErr != nil || len(a) != 2 || len(b) != 2 || a[0].String() != b[0].String() {
		t.Fatalf("records differ: %v %v", aErr, bErr)
	}

	search := &http.Request{URL: &url.URL{Path: "/wdwebservices/v2/us/products/search"}}
	raw, _ = json.Marshal(map[string]any{"type": "productCategorySearchPageWsDTO", "pagination": map[string]int{"totalPages": 1}, "products": searchList(minPricedFamilies)})
	trimmed, tErr = c.TrimFixture(search, raw)

	if tErr != nil || bytes.Contains(trimmed, []byte("productCategorySearchPageWsDTO")) || !bytes.Contains(trimmed, []byte(`"totalPages":1`)) {
		t.Fatalf("trimmed search: %s %v", trimmed, tErr)
	}

	if _, err := c.TrimFixture(req, []byte("<html>")); err == nil {
		t.Error("not JSON trimmed")
	}
}
