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

// Package sandisk collects the regular price of every internal SSD SanDisk's US store (www.sandisk.com) sells, from the SAP
// Commerce API its pages load (api.sandisk.com/wdwebservices/v2/us). The product search lists the store's "Internal Drives"
// category (cat_internal) one product family at a time, with the family's lowest regular price when any of its variants has
// one; each such family's variants (one per part number) and their prices come from the product endpoint. A full collection
// is about 17 requests: one search page and one per priced family (measured 2026-12-20).
package sandisk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID          = "sandisk"
	vendor      = "sandisk"
	apiURL      = "https://api.sandisk.com/wdwebservices/v2/us/products/"
	currency    = "USD"
	pageSize    = 100
	quantityOne = 1
	// internalQuery selects the store's "Internal Drives" category, which holds no portable or external drive, memory card or
	// USB flash drive.
	internalQuery = ":relevance:category:cat_internal"
	// ssdCategory is the store's "Solid State (SSD)" category; a family of internal drives outside it is not an SSD.
	ssdCategory = "cat_solid_state_drive"
	// searchFields and familyFields ask only for the fields the collector reads (a family's FULL response is up to 0.6 MB).
	searchFields = "products(code,priceData(FULL),categories(code)),pagination(FULL)"
	familyFields = "code,variantOptions(code,name,priceData(FULL),variantOptionQualifiers(FULL),classifications(FULL))"
	// regularPrice is the priceType of a variant's priceData, its regular price; the store shows it struck through next to
	// a sale price (discountPriceData), which is not read.
	regularPrice = "BUY"
	// maxPages bounds the search walk; today one page holds every family.
	maxPages = 10
	// listSeparator joins the values of a multi-valued feature ("SATA", "SATA 6Gb/s").
	listSeparator = ", "
)

// Sanity floors that catch a change of upstream format: today the search lists 50 families of internal drives, every one an
// SSD, 16 of them priced, whose variants give 63 records (two Outlet variants left out), each with a stated form factor.
const (
	minFamilies       = 35
	minPricedFamilies = 10
	minPriced         = 45
	minSpecCoverage   = 0.9
)

// The qualifiers and features the collector reads.
const (
	qualCapacity   = "vc-capacity"
	qualFormFactor = "vc-form_factor"
	qualThermal    = "vc-thermal"
	featFormFactor = "formFactor"
	featInterface  = "interface"
	featProtocol   = "protocol"
	featNAND       = "nand"
	featEndurance  = "endurance"
	featCondition  = "condition"
	// enduranceName is the name SanDisk gives the endurance feature, which carries its unit.
	enduranceName = "Endurance (TBW)"
)

var (
	// capacity is a capacity as the store states it: "1 TB", "1.92 TB", "500 GB".
	capacity = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)? (?:GB|TB)$`)
	// tbw is an endurance as the store states it, with or without thousands separators: "600", "1,300".
	tbw = regexp.MustCompile(`^[0-9]{1,3}(?:,[0-9]{3})*$|^[0-9]+$`)
	// marks drops the trademark signs from names ("SANDISK Optimus 5100 NVMe™ SSD - 1TB").
	marks = strings.NewReplacer("™", "", "®", "")
	// textSpecs maps the SSD features published as stated to their spec names.
	textSpecs = map[string]string{featInterface: "interface", featProtocol: "protocol", featNAND: "nand"}
	// readFeatures are the features TrimFixture keeps.
	readFeatures = []string{featFormFactor, featInterface, featProtocol, featNAND, featEndurance, featCondition}
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for SanDisk.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a SanDisk collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_HARDWARE }
func (c *Collector) Provider() string           { return vendor }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// searchPage is one page of the product search.
type searchPage struct {
	Pagination *pagination `json:"pagination,omitempty"`
	Products   []family    `json:"products,omitempty"`
}

type pagination struct {
	TotalPages   int `json:"totalPages,omitempty"`
	TotalResults int `json:"totalResults,omitempty"`
}

// family is a product family: its code, its categories and, in the search, its lowest regular price; from the product
// endpoint, its variants.
type family struct {
	Code       string     `json:"code,omitempty"`
	PriceData  *price     `json:"priceData,omitempty"`
	Categories []category `json:"categories,omitempty"`
	Variants   []variant  `json:"variantOptions,omitempty"`
}

type category struct {
	Code string `json:"code,omitempty"`
}

// price is a price as the API states it; the value is kept as its JSON literal ("229.99").
type price struct {
	CurrencyIso string      `json:"currencyIso,omitempty"`
	PriceType   string      `json:"priceType,omitempty"`
	Value       json.Number `json:"value,omitempty"`
}

// variant is one part number of a family.
type variant struct {
	Code            string           `json:"code,omitempty"`
	Name            string           `json:"name,omitempty"`
	PriceData       *price           `json:"priceData,omitempty"`
	Qualifiers      []qualifier      `json:"variantOptionQualifiers,omitempty"`
	Classifications []classification `json:"classifications,omitempty"`
}

// qualifier is what tells a variant from the family's others: its capacity, form factor or heatsink.
type qualifier struct {
	Qualifier string `json:"qualifier,omitempty"`
	Value     string `json:"value,omitempty"`
}

type classification struct {
	Code     string    `json:"code,omitempty"`
	Features []feature `json:"features,omitempty"`
}

type feature struct {
	CodeShort     string         `json:"codeShort,omitempty"`
	Name          string         `json:"name,omitempty"`
	FeatureValues []featureValue `json:"featureValues,omitempty"`
}

type featureValue struct {
	Value string `json:"value,omitempty"`
}

// Collect emits one record per priced internal SSD part number.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	families, sErr := c.search(ctx)

	if sErr != nil {
		return nil, sErr
	}

	var out []*model.HardwarePrice

	for _, code := range families {
		var f family

		if err := c.client.GetJSON(ctx, apiURL+url.PathEscape(code)+"?"+url.Values{"fields": {familyFields}}.Encode(), nil, &f); err != nil {
			return nil, err
		}

		recs, rErr := familyRecords(&f)

		if rErr != nil {
			return nil, rErr
		}

		out = append(out, recs...)
	}

	return records(out)
}

// TrimFixture keeps only the fields the collector reads, compacted: of a family, the features it reads (the API's response
// also states shipping, marketing and performance features, pretty-printed).
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	if strings.HasSuffix(req.URL.Path, "/search") {
		var p searchPage

		if json.Unmarshal(body, &p) != nil {
			return nil, collector.Fail(collector.ClassDecode)
		}

		return json.Marshal(p)
	}

	var f family

	if json.Unmarshal(body, &f) != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	for i := range f.Variants {
		for j := range f.Variants[i].Classifications {
			cl := &f.Variants[i].Classifications[j]
			cl.Features = slices.DeleteFunc(cl.Features, func(x feature) bool { return !slices.Contains(readFeatures, x.CodeShort) })
		}
	}

	return json.Marshal(f)
}

// search returns the codes of the SSD families of internal drives the search prices, in search order, failing with
// format_changed when it lists implausibly few families or prices implausibly few.
func (c *Collector) search(ctx context.Context) ([]string, error) {
	var all []family

	for n := 1; n <= maxPages; n++ {
		var p searchPage

		q := url.Values{"query": {internalQuery}, "pageSize": {strconv.Itoa(pageSize)}, "currentPage": {strconv.Itoa(n - 1)}, "fields": {searchFields}}

		if err := c.client.GetJSON(ctx, apiURL+"search?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}

		if p.Pagination == nil {
			return nil, collector.Fail(collector.ClassFormat)
		}

		all = append(all, p.Products...)

		if n >= p.Pagination.TotalPages || c.client.PageCapReached(n) {
			break
		}
	}

	return pricedFamilies(all)
}

// pricedFamilies returns the codes of the SSD families with a price, each once, failing with format_changed when there are
// implausibly few families or priced families or a family has no code.
func pricedFamilies(all []family) ([]string, error) {
	if len(all) < minFamilies {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var out []string

	for _, f := range all {
		if f.Code == "" {
			return nil, collector.Fail(collector.ClassFormat)
		}

		if f.PriceData != nil && f.isSSD() && !slices.Contains(out, f.Code) {
			out = append(out, f.Code)
		}
	}

	if len(out) < minPricedFamilies {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

func (f *family) isSSD() bool {
	return slices.ContainsFunc(f.Categories, func(c category) bool { return c.Code == ssdCategory })
}

// familyRecords returns the record of each variant with a regular price that states no condition (the store's Outlet and
// Recertified listings state one).
func familyRecords(f *family) ([]*model.HardwarePrice, error) {
	var out []*model.HardwarePrice

	for i := range f.Variants {
		v := &f.Variants[i]

		if v.PriceData == nil || v.feature(featCondition) != nil {
			continue
		}

		p, rErr := record(v)

		if rErr != nil {
			return nil, rErr
		}

		out = append(out, p)
	}

	return out, nil
}

// records fails with format_changed when two variants share an id or implausibly few records, or records with a form
// factor, result.
func records(out []*model.HardwarePrice) (*collector.Result, error) {
	seen, stated := map[string]bool{}, 0

	for _, p := range out {
		if seen[p.GetId()] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[p.GetId()] = true

		if p.GetSpecs()["form_factor"] != "" {
			stated++
		}
	}

	if len(out) < minPriced || float64(stated) < minSpecCoverage*float64(len(out)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Prices: out}, nil
}

// record returns the record of one priced variant: its part number is the mpn and, lowercased, the id's slug (names change
// with SanDisk's branding, and an Outlet part can share its successor's name); its model is its name without trademark
// signs. The regular price must be a positive USD BUY price, or it fails with format_changed.
func record(v *variant) (*model.HardwarePrice, error) {
	amount, aErr := decimal.Normalize(v.PriceData.Value.String())

	if v.Code == "" || aErr != nil || !decimal.Positive(amount) || v.PriceData.PriceType != regularPrice || v.PriceData.CurrencyIso != currency {
		return nil, collector.Fail(collector.ClassFormat)
	}

	specs, sErr := v.specs()

	if sErr != nil {
		return nil, sErr
	}

	return &model.HardwarePrice{
		Id:       vendor + ":ssd:" + strings.ToLower(v.Code),
		Vendor:   vendor,
		Category: model.HardwareCategory_HARDWARE_CATEGORY_SSD,
		Model:    strings.Join(strings.Fields(marks.Replace(v.Name)), " "),
		Mpn:      v.Code,
		Specs:    specs,
		Price:    &model.ListPrice{Type: model.ListPriceType_LIST_PRICE_TYPE_LIST, QuantityBasis: quantityOne, Currency: currency, Amount: amount},
		Source:   ID,
	}, nil
}

// specs returns a variant's specs as the store states them: capacity ("1 TB", which every variant must state in GB or TB),
// form_factor (the SSD feature, "M.2 2280 S3-M", else the qualifier, "M.2 2280"), thermal ("With Heatsink"), interface,
// protocol and nand (multiple values joined, "SATA, SATA 6Gb/s"), and endurance_tbw from "Endurance (TBW)" without
// thousands separators ("1,300" is "1300"). A feature the variant does not state is left out; a capacity or endurance in
// another form fails with format_changed.
func (v *variant) specs() (map[string]string, error) {
	out := map[string]string{}
	size := v.qualifier(qualCapacity)

	if !capacity.MatchString(size) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	out["capacity"] = size

	for key, name := range textSpecs {
		if s := joined(v.feature(key)); s != "" {
			out[name] = s
		}
	}

	out["form_factor"] = joined(v.feature(featFormFactor))

	if out["form_factor"] == "" {
		out["form_factor"] = v.qualifier(qualFormFactor)
	}

	out["thermal"] = v.qualifier(qualThermal)

	if f := v.feature(featEndurance); f != nil {
		e := joined(f)

		if f.Name != enduranceName || !tbw.MatchString(e) {
			return nil, collector.Fail(collector.ClassFormat)
		}

		out["endurance_tbw"] = strings.ReplaceAll(e, ",", "")
	}

	for k, s := range out {
		if s == "" {
			delete(out, k)
		}
	}

	return out, nil
}

// qualifier returns the value of the variant's qualifier q, "" when it has none.
func (v *variant) qualifier(q string) string {
	for _, x := range v.Qualifiers {
		if x.Qualifier == q {
			return strings.TrimSpace(x.Value)
		}
	}

	return ""
}

// feature returns the variant's feature with the short code name, nil when it states none.
func (v *variant) feature(name string) *feature {
	for i := range v.Classifications {
		for j := range v.Classifications[i].Features {
			if f := &v.Classifications[i].Features[j]; f.CodeShort == name {
				return f
			}
		}
	}

	return nil
}

// joined returns a feature's values joined with listSeparator, "" for none.
func joined(f *feature) string {
	if f == nil {
		return ""
	}

	var vals []string

	for _, x := range f.FeatureValues {
		if s := strings.TrimSpace(x.Value); s != "" {
			vals = append(vals, s)
		}
	}

	return strings.Join(vals, listSeparator)
}
