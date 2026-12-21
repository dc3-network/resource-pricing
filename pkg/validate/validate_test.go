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

package validate

import (
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
)

func valid() *model.CloudOffer {
	price := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: "0.5", MonthlyCap: "360"}

	return &model.CloudOffer{Id: "acme:r1:Big.Box:on_demand", Provider: "acme", Region: "r1", Sku: "Big.Box", Kind: model.OfferKind_OFFER_KIND_INSTANCE, Class: model.ResourceClass_RESOURCE_CLASS_VM, Resources: &model.Resources{Vcpu: 2, MemoryGib: 4}, Pricing: &model.CloudOffer_Price{Price: price}, Source: "acme"}
}

func TestCloudFileGuards(t *testing.T) {
	if err := CloudFile(&model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{valid()}}); err != nil {
		t.Fatalf("valid file rejected: %v", err)
	}

	breakers := map[string]func(o *model.CloudOffer){
		"zero amount":     func(o *model.CloudOffer) { o.GetPrice().Amount = "0" },
		"negative cap":    func(o *model.CloudOffer) { o.GetPrice().MonthlyCap = "-1" },
		"float amount":    func(o *model.CloudOffer) { o.GetPrice().Amount = "NaN" },
		"padded amount":   func(o *model.CloudOffer) { o.GetPrice().Amount = "0.50" },
		"exponent amount": func(o *model.CloudOffer) { o.GetPrice().Amount = "5e-1" },
		"hex amount":      func(o *model.CloudOffer) { o.GetPrice().Amount = "0x10" },
		"padded cap":      func(o *model.CloudOffer) { o.GetPrice().MonthlyCap = "360.0" },
		"bad id":          func(o *model.CloudOffer) { o.Id = "acme:R1:Big.Box:on_demand" },
		"global region":   func(o *model.CloudOffer) { o.Id, o.Region = "acme:global:Big.Box:on_demand", "global" },
		"no resources":    func(o *model.CloudOffer) { o.Resources = nil },
		"no memory":       func(o *model.CloudOffer) { o.Resources.MemoryGib = 0 },
		"gpu without gpu": func(o *model.CloudOffer) { o.Class = model.ResourceClass_RESOURCE_CLASS_GPU },
		"gpu count and fraction": func(o *model.CloudOffer) {
			o.Class, o.Resources.Gpu = model.ResourceClass_RESOURCE_CLASS_GPU, &model.Gpu{Count: 1, Fraction: 0.5}
		},
		"whole fraction": func(o *model.CloudOffer) {
			o.Class, o.Resources.Gpu = model.ResourceClass_RESOURCE_CLASS_GPU, &model.Gpu{Fraction: 1}
		},
		"id/model mismatch": func(o *model.CloudOffer) { o.Id = "acme:r1:Big.Box:spot" },
		"no pricing":        func(o *model.CloudOffer) { o.Pricing = nil },
		"unspecified class": func(o *model.CloudOffer) { o.Class = model.ResourceClass_RESOURCE_CLASS_UNSPECIFIED },
		"stray component":   func(o *model.CloudOffer) { o.Component = model.Component_COMPONENT_GPU },
		"bad currency":      func(o *model.CloudOffer) { o.GetPrice().Currency = "usd" },
	}

	for name, brk := range breakers {
		o := valid()
		brk(o)

		if err := CloudFile(&model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{o}}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	dup := &model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{valid(), valid()}}

	if err := CloudFile(dup); err == nil {
		t.Error("duplicate ids accepted")
	}

	if err := CloudFile(&model.CloudOfferFile{Provider: "acme"}); err == nil || err.(*GuardError).Class != ClassNoRecords {
		t.Error("empty file accepted")
	}
}

// TestPerHourGuard rejects a cloud price or market aggregate in any unit but PRICE_UNIT_HOUR, and an egress price in any unit
// but PRICE_UNIT_GIB.
func TestPerHourGuard(t *testing.T) {
	market := func(unit model.PriceUnit) *model.CloudOffer {
		agg := &model.MarketAggregate{Unit: unit, Currency: "USD", Min: "1", P25: "1.5", Median: "2", Offers: 40}

		return &model.CloudOffer{Id: "vast:us:H100:market", Provider: "vast", Region: "us", Sku: "H100", Kind: model.OfferKind_OFFER_KIND_MARKET_AGGREGATE, Class: model.ResourceClass_RESOURCE_CLASS_GPU, Pricing: &model.CloudOffer_Market{Market: agg}, Source: "vast"}
	}
	egress := func(unit model.PriceUnit) *model.CloudOffer {
		p := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: unit, Currency: "USD", Amount: "0.09"}

		return &model.CloudOffer{Id: "acme:r1:internet:on_demand:egress_gib", Provider: "acme", Region: "r1", Sku: "internet", Kind: model.OfferKind_OFFER_KIND_COMPONENT, Class: model.ResourceClass_RESOURCE_CLASS_VM, Component: model.Component_COMPONENT_EGRESS_GIB, Pricing: &model.CloudOffer_Price{Price: p}, Source: "acme"}
	}

	for value := range model.PriceUnit_name {
		unit := model.PriceUnit(value)
		priced := valid()
		priced.GetPrice().Unit = unit
		priceErr := CloudFile(&model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{priced}})
		marketErr := CloudFile(&model.CloudOfferFile{Provider: "vast", Offers: []*model.CloudOffer{market(unit)}})
		egressErr := CloudFile(&model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{egress(unit)}})

		if (unit == model.PriceUnit_PRICE_UNIT_GIB) != (egressErr == nil) {
			t.Errorf("egress %s: got %v", unit, egressErr)
		}

		if unit == model.PriceUnit_PRICE_UNIT_HOUR {
			if priceErr != nil || marketErr != nil {
				t.Errorf("%s rejected: %v %v", unit, priceErr, marketErr)
			}

			continue
		}

		for name, gErr := range map[string]error{"price": priceErr, "market": marketErr} {
			g, ok := gErr.(*GuardError)

			if !ok || g.Class != ClassRecord || !strings.Contains(g.Detail, name+".unit is not PRICE_UNIT_HOUR") {
				t.Errorf("%s %s: got %v", name, unit, gErr)
			}
		}
	}
}

func TestCountDrop(t *testing.T) {
	if CountDrop(100, 70) != nil || CountDrop(0, 1) != nil || CountDrop(100, 69) == nil {
		t.Fatal("count drop threshold is not 30%")
	}
}

func TestFileDrops(t *testing.T) {
	prev := map[string]int{"a": 10, "b": 100, "c": 9, "d": 20}
	cases := []struct {
		next map[string]int
		note string
	}{
		{map[string]int{"a": 7, "b": 70, "c": 9, "d": 14, "new": 1}, ""},
		// A file under MinFileRecords may shrink or go.
		{map[string]int{"a": 10, "b": 100, "d": 20}, ""},
		{map[string]int{"a": 6, "b": 100, "c": 9, "d": 20}, "1 file"},
		{map[string]int{"b": 69, "c": 1}, "3 files"},
	}

	for i, c := range cases {
		fErr := FileDrops(prev, c.next)

		if c.note == "" && fErr != nil {
			t.Errorf("case %d: rejected: %v", i, fErr)
		}

		if g, ok := fErr.(*GuardError); c.note != "" && (!ok || g.Class != ClassCountDrop || g.Note != c.note) {
			t.Errorf("case %d: %v; want note %q", i, fErr, c.note)
		}
	}

	if FileDrops(nil, map[string]int{"a": 1}) != nil {
		t.Error("a first import rejected")
	}
}

func TestSchemaRejectsWrongShape(t *testing.T) {
	schemas, lErr := LoadSchemas("../../schema")

	if lErr != nil {
		t.Fatal(lErr)
	}

	file := &model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{valid()}}
	b, mErr := store.Marshal(file)

	if mErr != nil {
		t.Fatal(mErr)
	}

	if err := schemas.Validate(SchemaFile(file), b); err != nil {
		t.Fatalf("valid file rejected: %v", err)
	}

	for _, bad := range []string{`{"provider": 1}`, `{"offers": [{"price": {"amount": 0.5}}]}`, `{"offers": [{"kind": "NOT_A_KIND"}]}`, `{"unknown": true}`} {
		if err := schemas.Validate(SchemaFile(file), []byte(bad)); err == nil {
			t.Errorf("schema accepted %s", bad)
		}
	}

	if err := schemas.Validate(SchemaFile(&model.Index{}), []byte(`{"generated_at": "yesterday"}`)); err == nil {
		t.Error("schema accepted a non-RFC 3339 timestamp")
	}
}

func TestMarketGuards(t *testing.T) {
	mk := func() *model.CloudOffer {
		agg := &model.MarketAggregate{Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Min: "1", P25: "1.5", Median: "2", Offers: 40}

		return &model.CloudOffer{Id: "vast:us:H100:market", Provider: "vast", Region: "us", Sku: "H100", Kind: model.OfferKind_OFFER_KIND_MARKET_AGGREGATE, Class: model.ResourceClass_RESOURCE_CLASS_GPU, Pricing: &model.CloudOffer_Market{Market: agg}, Source: "vast"}
	}

	if err := CloudFile(&model.CloudOfferFile{Provider: "vast", Offers: []*model.CloudOffer{mk()}}); err != nil {
		t.Fatal(err)
	}

	for name, brk := range map[string]func(o *model.CloudOffer){
		"zero offers":  func(o *model.CloudOffer) { o.GetMarket().Offers = 0 },
		"zero median":  func(o *model.CloudOffer) { o.GetMarket().Median = "0" },
		"padded min":   func(o *model.CloudOffer) { o.GetMarket().Min = "01" },
		"wrong model":  func(o *model.CloudOffer) { o.Id = "vast:us:H100:on_demand" },
		"no unit":      func(o *model.CloudOffer) { o.GetMarket().Unit = model.PriceUnit_PRICE_UNIT_UNSPECIFIED },
		"bad currency": func(o *model.CloudOffer) { o.GetMarket().Currency = "" },
	} {
		o := mk()
		brk(o)

		if err := CloudFile(&model.CloudOfferFile{Provider: "vast", Offers: []*model.CloudOffer{o}}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHardwareGuards(t *testing.T) {
	mk := func() *model.HardwarePrice {
		return &model.HardwarePrice{Id: "intel:cpu:xeon-6980p", Vendor: "intel", Category: model.HardwareCategory_HARDWARE_CATEGORY_CPU, Model: "Xeon 6980P", Price: &model.ListPrice{Type: model.ListPriceType_LIST_PRICE_TYPE_RCP, QuantityBasis: 1000, Currency: "USD", Amount: "12460", AmountMax: "12500"}, Source: "intel-ark"}
	}

	if err := HardwareFile(&model.HardwarePriceFile{Vendor: "intel", Prices: []*model.HardwarePrice{mk()}}); err != nil {
		t.Fatal(err)
	}

	for name, brk := range map[string]func(p *model.HardwarePrice){
		"zero amount":   func(p *model.HardwarePrice) { p.Price.Amount = "0" },
		"bad max":       func(p *model.HardwarePrice) { p.Price.AmountMax = "x" },
		"padded amount": func(p *model.HardwarePrice) { p.Price.Amount = "12460.00" },
		"no type":       func(p *model.HardwarePrice) { p.Price.Type = model.ListPriceType_LIST_PRICE_TYPE_UNSPECIFIED },
		"no category":   func(p *model.HardwarePrice) { p.Category = model.HardwareCategory_HARDWARE_CATEGORY_UNSPECIFIED },
		"wrong vendor":  func(p *model.HardwarePrice) { p.Vendor = "amd" },
		"id not vendor": func(p *model.HardwarePrice) { p.Id = "amd:cpu:x" },
		"bad currency":  func(p *model.HardwarePrice) { p.Price.Currency = "dollars" },
	} {
		p := mk()
		brk(p)

		if err := HardwareFile(&model.HardwarePriceFile{Vendor: "intel", Prices: []*model.HardwarePrice{p}}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	a, b := mk(), mk()
	a.Id = "intel:cpu:z"

	if err := HardwareFile(&model.HardwarePriceFile{Vendor: "intel", Prices: []*model.HardwarePrice{a, b}}); err == nil {
		t.Error("unsorted prices accepted")
	}

	if err := HardwareFile(&model.HardwarePriceFile{Vendor: "intel", Prices: []*model.HardwarePrice{mk(), mk()}}); err == nil {
		t.Error("duplicate ids accepted")
	}

	if err := HardwareFile(&model.HardwarePriceFile{Vendor: "intel"}); err == nil {
		t.Error("empty file accepted")
	}
}

// fxFile is a valid FX file of publisher ecb: EUR rates of USD and JPY.
func fxFile() *model.FxRateFile {
	return &model.FxRateFile{Publisher: "ecb", Base: "EUR", Date: "2026-12-18", Rates: []*model.FxRate{{Id: "ecb:eur:jpy", Currency: "JPY", Rate: "172.87", Source: "ecb-fx"}, {Id: "ecb:eur:usd", Currency: "USD", Rate: "1.0704", Source: "ecb-fx"}}}
}

// TestFxGuards rejects an FX file that breaks any rule the JSON Schema cannot express.
func TestFxGuards(t *testing.T) {
	if err := FxFile(fxFile()); err != nil {
		t.Fatal(err)
	}

	for name, brk := range map[string]func(f *model.FxRateFile){
		"no rates":           func(f *model.FxRateFile) { f.Rates = nil },
		"base lowercase":     func(f *model.FxRateFile) { f.Base = "eur" },
		"base missing":       func(f *model.FxRateFile) { f.Base = "" },
		"date missing":       func(f *model.FxRateFile) { f.Date = "" },
		"date malformed":     func(f *model.FxRateFile) { f.Date = "2026-12-18T00:00:00Z" },
		"date not a day":     func(f *model.FxRateFile) { f.Date = "2026-13-01" },
		"other publisher":    func(f *model.FxRateFile) { f.Publisher = "fed" },
		"id grammar":         func(f *model.FxRateFile) { f.Rates[0].Id = "ecb:eur:jpy:spot" },
		"id uppercase":       func(f *model.FxRateFile) { f.Rates[0].Id = "ecb:EUR:JPY" },
		"id other currency":  func(f *model.FxRateFile) { f.Rates[0].Id = "ecb:eur:jpz" },
		"id other base":      func(f *model.FxRateFile) { f.Rates[0].Id = "ecb:usd:jpy" },
		"currency lowercase": func(f *model.FxRateFile) { f.Rates[0].Currency = "jpy" },
		"currency is base":   func(f *model.FxRateFile) { f.Rates[0].Id, f.Rates[0].Currency = "ecb:eur:eur", "EUR" },
		"zero rate":          func(f *model.FxRateFile) { f.Rates[0].Rate = "0" },
		"negative rate":      func(f *model.FxRateFile) { f.Rates[0].Rate = "-172.87" },
		"padded rate":        func(f *model.FxRateFile) { f.Rates[0].Rate = "172.870" },
		"exponent rate":      func(f *model.FxRateFile) { f.Rates[0].Rate = "1.7287e2" },
		"no source":          func(f *model.FxRateFile) { f.Rates[0].Source = "" },
		"unsorted":           func(f *model.FxRateFile) { f.Rates[0], f.Rates[1] = f.Rates[1], f.Rates[0] },
		"duplicate":          func(f *model.FxRateFile) { f.Rates[1] = f.Rates[0] },
	} {
		f := fxFile()
		brk(f)
		g, ok := FxFile(f).(*GuardError)

		if !ok || (g.Class != ClassRecord && g.Class != ClassNoRecords) {
			t.Errorf("%s: %v", name, g)
		}
	}

	schemas, _ := LoadSchemas("../../schema")
	good, _ := store.Marshal(fxFile())

	if err := File(schemas, "fx/ecb.json", good); err != nil {
		t.Fatal(err)
	}

	// An FX file must sit at fx/<publisher>.json.
	for _, rel := range []string{"fx/fed.json", "fx/ecb/eur.json"} {
		if err := File(schemas, rel, good); err == nil || err.(*GuardError).Class != ClassRecord {
			t.Errorf("%s: %v", rel, err)
		}
	}

	if err := File(schemas, "fx/ecb.json", []byte(`{"publisher": "ecb", "rates": [{"id": "ecb:eur:usd", "rate": 1.07}]}`)); err == nil || err.(*GuardError).Class != ClassSchema {
		t.Errorf("numeric rate: %v", err)
	}
}

func TestUnsortedAndForeignOffers(t *testing.T) {
	a, b := valid(), valid()
	a.Id, a.Region = "acme:r2:Big.Box:on_demand", "r2"

	if err := CloudFile(&model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{a, b}}); err == nil {
		t.Error("unsorted offers accepted")
	}

	if err := CloudFile(&model.CloudOfferFile{Provider: "other", Offers: []*model.CloudOffer{b}}); err == nil {
		t.Error("offer from another provider accepted")
	}

	c := valid()
	c.Source = ""

	if err := CloudFile(&model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{c}}); err == nil {
		t.Error("offer without source accepted")
	}
}

func TestDataTreeAndFile(t *testing.T) {
	schemas, _ := LoadSchemas("../../schema")
	root := t.TempDir()
	good, _ := store.Marshal(&model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{valid()}})

	files := map[string][]byte{"v1/cloud/acme/r1.json": good, "v1/cloud/empty/r1.json": []byte(`{"provider": "empty"}`), "v1/hardware/bad.json": []byte(`{"vendor": 5}`), "v1/odd/x.json": []byte(`{}`), "v1/changes/2026/2026-01-01.json": []byte(`{"date": "2026-01-01"}`)}

	for rel, b := range files {
		if err := store.WriteBytes(root, rel, b); err != nil {
			t.Fatal(err)
		}
	}

	var bad []string

	if n := DataTree(root, schemas, nil, func(rel string, _ error) { bad = append(bad, rel) }); n != 3 {
		t.Fatalf("invalid = %d (%v); want empty/r1.json, bad.json and odd/x.json", n, bad)
	}

	if err := File(schemas, "cloud/acme/r1.json", good); err != nil {
		t.Fatal(err)
	}

	// A cloud file must sit at cloud/<provider>/<region>.json and hold only that provider and region.
	for _, rel := range []string{"cloud/acme.json", "cloud/other/r1.json", "cloud/acme/r2.json", "cloud/acme/r1/x.json"} {
		if err := File(schemas, rel, good); err == nil || err.(*GuardError).Class != ClassRecord {
			t.Errorf("%s: %v", rel, err)
		}
	}
}

func TestLoadSchemasErrors(t *testing.T) {
	if _, err := LoadSchemas(t.TempDir()); err == nil {
		t.Fatal("empty schema dir accepted")
	}

	schemas, _ := LoadSchemas("../../schema")

	if err := schemas.Validate("dc3.pricing.v1.Nope.schema.json", []byte(`{}`)); err == nil {
		t.Fatal("unknown schema accepted")
	}

	if err := schemas.Validate(SchemaFile(&model.Status{}), []byte(`{`)); err == nil {
		t.Fatal("malformed JSON accepted")
	}
}

func TestOwned(t *testing.T) {
	owners := map[string]bool{"cloud/acme": true, "hardware/intel": true, "fx/ecb": true}

	for _, rel := range []string{"cloud/acme/r1.json", "hardware/intel.json", "fx/ecb.json", "changes/2026/2026-01-01.json"} {
		if err := Owned(rel, owners); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
	}

	for _, rel := range []string{"cloud/gone/r1.json", "hardware/amd.json", "fx/fed.json"} {
		if err := Owned(rel, owners); err == nil || err.(*GuardError).Class != ClassUnowned {
			t.Errorf("%s: %v", rel, err)
		}
	}

	if err := Owned("cloud/gone/r1.json", nil); err != nil {
		t.Errorf("nil owners: %v", err)
	}

	root := t.TempDir()
	schemas, _ := LoadSchemas("../../schema")
	good, _ := store.Marshal(&model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{valid()}})
	_ = store.WriteBytes(root, "v1/cloud/acme/r1.json", good)

	if n := DataTree(root, schemas, map[string]bool{"cloud/other": true}, func(string, error) {}); n != 1 {
		t.Fatalf("an unowned file passed DataTree: %d", n)
	}
}
