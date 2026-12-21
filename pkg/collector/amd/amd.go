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

// Package amd collects the 1kU price of every AMD EPYC processor from AMD's server processor specifications page, which
// embeds every server processor it lists, with its specifications and "1kU Pricing", as an HTML-escaped JSON attribute
// (data-json). One request; www.amd.com refuses a User-Agent that carries a URL, so the shared client's names none.
package amd

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID           = "amd-epyc"
	vendor       = "amd"
	pageURL      = "https://www.amd.com/en/products/specifications/server-processor.html"
	currency     = "USD"
	maxPageBytes = 32 << 20
	// priceSuffix is the currency AMD appends to a 1kU price ("3694 USD").
	priceSuffix = " USD"
	// tdpSuffix is the unit AMD appends to a Default TDP ("280W").
	tdpSuffix = "W"
	// quantityBasis is the units a 1kU ("1,000 units") price applies to.
	quantityBasis = 1000
	// epycPrefix starts the name of an EPYC processor without its trademark sign ("AMD EPYC 9355"); the page also lists
	// Opterons, which have no 1kU price.
	epycPrefix = "AMD EPYC "
	// notStated is the value AMD gives a product ID it does not state.
	notStated = "n/a"
	// listSeparator joins the values of a multi-valued field that names no separator of its own.
	listSeparator = " / "
)

// Sanity floors that catch a change of upstream format: today the page lists 242 server processors, 185 of them EPYCs with
// a 1kU price in 10 series, and states the cores and threads of every one.
const (
	minItems        = 180
	minPriced       = 140
	minSeries       = 8
	minSpecCoverage = 0.9
)

// The page's field keys the collector reads.
const (
	keyName      = "name"
	keySeries    = "series"
	keyCores     = "numOfCpuCores"
	keyThreads   = "numOfThreads"
	keyBase      = "baseClock"
	keyBoost     = "maxBoostClock"
	keyL3        = "l3Cache"
	keySocket    = "cpuSocket"
	keyTDP       = "defaultTdp"
	keyCPUPower  = "defaultCpuPower2"
	keyOPN       = "productIdTray"
	keyOneKPrice = "oneKuPricing"
)

var (
	// readKeys are the fields TrimFixture keeps.
	readKeys = []string{keyName, keySeries, keyCores, keyThreads, keyBase, keyBoost, keyL3, keySocket, keyTDP, keyCPUPower, keyOPN, keyOneKPrice}
	dataJSON = regexp.MustCompile(`data-json="([^"]*)"`)
	// count is a count as the page displays it: "32".
	count = regexp.MustCompile(`^[0-9]+$`)
	// ghz is a clock as the page displays it: "3.55 GHz", "Up to 4.4 GHz".
	ghz = regexp.MustCompile(`^(?:Up to )?([0-9]+(?:\.[0-9]+)?) GHz$`)
	// mb is a cache size as the page displays it: "256 MB".
	mb = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) MB$`)
	// clean drops the trademark signs from names and the invisible characters some product IDs carry ("100-000000504​").
	clean = strings.NewReplacer("™", "", "®", "", "​", "", " ", " ")
	// textSpecs maps the fields published as displayed to their spec names.
	textSpecs = map[string]string{keySeries: "series", keySocket: "socket", keyCPUPower: "default_cpu_power", keyCores: "cores", keyThreads: "threads", keyTDP: "tdp_w"}
	// measureSpecs maps the fields published as a figure to their spec names, which carry the unit, and displayed forms.
	measureSpecs = map[string]measure{keyBase: {name: "base_clock_ghz", pattern: ghz}, keyBoost: {name: "boost_clock_ghz", pattern: ghz}, keyL3: {name: "l3_cache_mb", pattern: mb}}
)

// measure is a spec published as the figure of its displayed form.
type measure struct {
	name    string
	pattern *regexp.Regexp
}

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for AMD EPYC.
type Collector struct {
	client *collector.HTTPClient
}

// New returns an AMD EPYC collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_HARDWARE }
func (c *Collector) Provider() string           { return vendor }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// listing is the page's data-json attribute: one item per processor.
type listing struct {
	Items []item `json:"items"`
}

// item is one processor: its fields by key. A field the processor does not state has no formatValue.
type item struct {
	Elements map[string]element `json:"elements"`
}

// element is one field: its display value, a string or a list of strings, and the suffix and separator the page displays
// it with. Its raw value (MHz for a clock) is not read.
type element struct {
	FormatValue json.RawMessage `json:"formatValue,omitempty"`
	Suffix      string          `json:"suffix,omitempty"`
	Separator   string          `json:"separator,omitempty"`
}

// Collect emits one record per EPYC processor with a 1kU price.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	page, gErr := c.client.GetBytes(ctx, pageURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	l, pErr := parse(page)

	if pErr != nil {
		return nil, pErr
	}

	return records(l)
}

// TrimFixture keeps only the listing, with only the fields the collector reads (the page is 2.9 MB).
func (c *Collector) TrimFixture(_ *http.Request, body []byte) ([]byte, error) {
	l, pErr := parse(body)

	if pErr != nil {
		return nil, pErr
	}

	for i, it := range l.Items {
		kept := map[string]element{}

		for _, k := range readKeys {
			if e, ok := it.Elements[k]; ok {
				kept[k] = e
			}
		}

		l.Items[i].Elements = kept
	}

	b, mErr := json.Marshal(l)

	if mErr != nil {
		return nil, mErr
	}

	return []byte(`<!doctype html><html><body><div data-json="` + html.EscapeString(string(b)) + `"></div></body></html>` + "\n"), nil
}

// parse returns the page's listing, the first data-json attribute that holds items, failing with format_changed when there
// is none or it lists implausibly few processors.
func parse(page []byte) (*listing, error) {
	for _, m := range dataJSON.FindAllSubmatch(page, -1) {
		var l listing

		if json.Unmarshal([]byte(html.UnescapeString(string(m[1]))), &l) != nil || len(l.Items) == 0 {
			continue
		}

		if len(l.Items) < minItems {
			return nil, collector.Fail(collector.ClassFormat)
		}

		return &l, nil
	}

	return nil, collector.Fail(collector.ClassFormat)
}

// records builds the record of each EPYC with a 1kU price, failing with format_changed when a field does not parse, two
// processors share an id, or implausibly few records, series or stated cores and threads result.
func records(l *listing) (*collector.Result, error) {
	var out []*model.HardwarePrice

	seen, series, stated := map[string]bool{}, map[string]bool{}, 0

	for _, it := range l.Items {
		p, rErr := record(it.Elements)

		if rErr != nil {
			return nil, rErr
		}

		if p == nil {
			continue
		}

		if seen[p.GetId()] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[p.GetId()], series[p.GetSpecs()["series"]] = true, true
		out = append(out, p)

		if p.GetSpecs()["cores"] != "" && p.GetSpecs()["threads"] != "" {
			stated++
		}
	}

	if len(out) < minPriced || len(series) < minSeries || float64(stated) < minSpecCoverage*float64(len(out)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Prices: out}, nil
}

// record returns the record of one processor, nil for one that is not an EPYC or has no 1kU price. Its model is the name
// without the trademark sign and "AMD" ("AMD EPYC™ 9355" is "EPYC 9355"), its mpn the tray OPN. The price must carry
// priceSuffix and parse, or it fails with format_changed.
func record(e map[string]element) (*model.HardwarePrice, error) {
	name, nErr := text(e[keyName])

	if nErr != nil {
		return nil, nErr
	}

	name = strings.Join(strings.Fields(clean.Replace(name)), " ")
	amount, aErr := text(e[keyOneKPrice])

	if aErr != nil {
		return nil, aErr
	}

	if !strings.HasPrefix(name, epycPrefix) || amount == "" {
		return nil, nil
	}

	price, pErr := decimal.Normalize(amount)

	if pErr != nil || !decimal.Positive(price) || e[keyOneKPrice].Suffix != priceSuffix {
		return nil, collector.Fail(collector.ClassFormat)
	}

	specs, sErr := publishedSpecs(e)

	if sErr != nil {
		return nil, sErr
	}

	opn, oErr := text(e[keyOPN])

	if oErr != nil {
		return nil, oErr
	}

	if strings.EqualFold(opn, notStated) {
		opn = ""
	}

	modelName := strings.TrimPrefix(name, "AMD ")

	return &model.HardwarePrice{
		Id:       vendor + ":cpu:" + strings.ToLower(strings.ReplaceAll(modelName, " ", "-")),
		Vendor:   vendor,
		Category: model.HardwareCategory_HARDWARE_CATEGORY_CPU,
		Model:    modelName,
		Mpn:      opn,
		Specs:    specs,
		Price:    &model.ListPrice{Type: model.ListPriceType_LIST_PRICE_TYPE_LIST, QuantityBasis: quantityBasis, Currency: currency, Amount: price},
		Source:   ID,
	}, nil
}

// publishedSpecs returns a processor's specs as the page displays them, the unit in the key: counts as is ("cores": "32"),
// a clock's GHz ("base_clock_ghz": "3.55" from "3.55 GHz", "boost_clock_ghz": "4.4" from "Up to 4.4 GHz"), the L3 cache's MB
// ("l3_cache_mb": "256" from "256 MB"), the Default TDP in W as displayed ("tdp_w": "280", or "155 / 170" where AMD gives
// two) and the series, socket and, for processors that state it instead of a TDP, the "Default CPU Power" as displayed. A
// field the processor does not state is left out; one in another form (another unit) fails with format_changed.
func publishedSpecs(e map[string]element) (map[string]string, error) {
	out := map[string]string{}

	for key, name := range textSpecs {
		v, tErr := text(e[key])

		if tErr != nil {
			return nil, tErr
		}

		if v != "" {
			out[name] = v
		}
	}

	for key, spec := range measureSpecs {
		v, tErr := text(e[key])

		if tErr != nil {
			return nil, tErr
		}

		if v == "" {
			continue
		}

		m := spec.pattern.FindStringSubmatch(v)

		if m == nil {
			return nil, collector.Fail(collector.ClassFormat)
		}

		out[spec.name] = m[1]
	}

	if !countOrEmpty(out["cores"]) || !countOrEmpty(out["threads"]) || (out["tdp_w"] != "" && e[keyTDP].Suffix != tdpSuffix) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

func countOrEmpty(s string) bool {
	return s == "" || count.MatchString(s)
}

// text returns a field's display value without invisible characters: a string, or a list joined with the field's separator.
// It is "" for a field the processor does not state, and fails with format_changed on any other shape.
func text(e element) (string, error) {
	if len(e.FormatValue) == 0 {
		return "", nil
	}

	var s string

	if json.Unmarshal(e.FormatValue, &s) == nil {
		return strings.TrimSpace(clean.Replace(s)), nil
	}

	var list []string

	if json.Unmarshal(e.FormatValue, &list) != nil {
		return "", collector.Fail(collector.ClassFormat)
	}

	sep := e.Separator

	if sep == "" {
		sep = listSeparator
	}

	return strings.TrimSpace(clean.Replace(strings.Join(list, sep))), nil
}
