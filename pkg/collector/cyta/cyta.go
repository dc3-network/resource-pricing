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

// Package cyta collects Cyta's Cloud Servers list prices from its public business Cloud Servers page
// (www.cyta.com.cy/business-cloud-servers/en), whose pricing tab is a server-rendered table: a Windows and a Linux column,
// each with the monthly subscription of the standard package and its specs, then the monthly prices of add-ons (storage
// per 50 GB of HDD or per GB of SSD, CPU per core, RAM per GB). Cyta sells monthly, in EUR, and states only prices that
// include VAT ("Prices include VAT."), so every record is published as stated with attrs.tax_included true. The Linux
// standard package is published as an instance and the Linux add-ons as components; Cyta does not say which of its data
// centres hosts a server, so each record is published in every Cyta region of the DC3 Latency Atlas.
package cyta

import (
	"bytes"
	"context"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	// ID is the source registry id.
	ID           = "cyta"
	provider     = "cyta"
	pageURL      = "https://www.cyta.com.cy/business-cloud-servers/en"
	currency     = "EUR"
	maxPageBytes = 8 << 20
	// sku names the Linux Cloud Server: the standard package and the per-core and per-GB add-ons that resize it.
	sku = "Cloud-Server-Linux"
	// linuxColumn is the header text of the Linux column ("Operating System Linux").
	linuxColumn = "Linux"
	// vatNote is the pricing tab's note that its prices include VAT, the only prices it states.
	vatNote = "Prices include VAT."
)

// The pricing table's row labels, as the page writes them.
const (
	rowSubscription = "Monthly Subscription"
	rowCores        = "CPU Core"
	rowRAM          = "GB Guaranteed RAM"
	rowStorage      = "GB Effective HDD Storage"
	rowCPUAddOn     = "CPU per Core"
	rowRAMAddOn     = "Ram per GB"
)

// regions are Cyta's regions in the DC3 Latency Atlas, sorted.
var regions = []string{"cy-larnaca-1", "cy-latsia-1", "cy-nicosia-platy"}

var (
	// euro is a price cell, in EUR with a decimal comma: "€27,00".
	euro = regexp.MustCompile(`^€\s*([0-9]+),([0-9]{2})$`)
	// storageRow is a storage add-on's label, the type and the GB it is priced per ("Storage HDD (per 50 GB)") or, without a
	// quantity, per one GB ("Storage SSD (ανά GB)", ανά being Greek for per).
	storageRow = regexp.MustCompile(`^Storage (HDD|SSD) \((?:per|ανά) (?:([0-9]+) )?GB\)$`)
)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for Cyta.
type Collector struct {
	client *collector.HTTPClient
}

// New returns a Cyta collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (c *Collector) Provider() string           { return provider }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// Collect emits the Linux standard package and its CPU, RAM and storage add-ons in every Cyta region.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	page, gErr := c.client.GetBytes(ctx, pageURL, nil, maxPageBytes)

	if gErr != nil {
		return nil, gErr
	}

	rows, rErr := linuxPrices(page)

	if rErr != nil {
		return nil, rErr
	}

	out, oErr := offers(rows)

	if oErr != nil {
		return nil, oErr
	}

	return &collector.Result{Offers: collector.ExpandGlobal(out, regions)}, nil
}

// linuxPrices returns the Linux column of the pricing table by row label, failing with format_changed when the page has no
// table with exactly one Linux column and a monthly subscription, or does not state that its prices include VAT. A
// challenge page, which the site serves now and then instead of the page, fails the same way.
func linuxPrices(page []byte) (map[string]string, error) {
	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	if !strings.Contains(text(doc), vatNote) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.DataAtom != atom.Table {
			continue
		}

		if rows := column(n); rows[rowSubscription] != "" {
			return rows, nil
		}
	}

	return nil, collector.Fail(collector.ClassFormat)
}

// column returns the cells of a table's Linux column by row label, or nil when the table does not have exactly one header
// cell naming Linux. Only rows with a cell in every column are read; a label repeated in a later row is ignored.
func column(table *html.Node) map[string]string {
	var grid [][]string

	for n := range table.Descendants() {
		if n.Type == html.ElementNode && n.DataAtom == atom.Tr {
			grid = append(grid, cells(n))
		}
	}

	if len(grid) == 0 {
		return nil
	}

	index := -1

	for i, h := range grid[0] {
		if !slices.Contains(strings.Fields(h), linuxColumn) {
			continue
		}

		if index >= 0 {
			return nil
		}

		index = i
	}

	if index <= 0 {
		return nil
	}

	out := map[string]string{}

	for _, row := range grid[1:] {
		if _, ok := out[row[0]]; !ok && len(row) == len(grid[0]) {
			out[row[0]] = row[index]
		}
	}

	return out
}

// cells returns the text of a row's cells, th or td.
func cells(tr *html.Node) []string {
	var out []string

	for c := tr.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (c.DataAtom == atom.Td || c.DataAtom == atom.Th) {
			out = append(out, text(c))
		}
	}

	return out
}

// text is the text of n with runs of white space, non-breaking spaces included, collapsed.
func text(n *html.Node) string {
	var b strings.Builder

	for d := range n.Descendants() {
		if d.Type == html.TextNode {
			b.WriteString(d.Data + " ")
		}
	}

	return strings.Join(strings.Fields(b.String()), " ")
}

// offers builds the Linux standard package's record and the add-ons' components in region collector.Global, failing with
// format_changed when a price or spec does not parse or an add-on is missing.
func offers(rows map[string]string) ([]*model.CloudOffer, error) {
	monthly, stated, mErr := price(rows[rowSubscription])
	cores := collector.Number(rows[rowCores])
	ram := collector.Number(rows[rowRAM])

	if mErr != nil || cores <= 0 || ram <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	// The standard package states RAM in GB, taken as stated: 1 GB is 0.931322574615478515625 GiB. Its storage row is empty
	// today; a figure there is in GB.
	res := &model.Resources{Vcpu: cores, MemoryGib: collector.GB.GiB(ram), StorageGb: collector.GB.GB(collector.Number(rows[rowStorage]))}
	out := []*model.CloudOffer{{
		Id:        provider + ":" + collector.Global + ":" + sku + ":on_demand",
		Provider:  provider,
		Region:    collector.Global,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_INSTANCE,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Resources: res,
		Pricing:   &model.CloudOffer_Price{Price: hourly(monthly)},
		Attrs:     attrs(stated, "month"),
		Source:    ID,
	}}

	parts, pErr := addOns(rows)

	if pErr != nil {
		return nil, pErr
	}

	return append(out, parts...), nil
}

// addOns returns the components of the Linux add-ons: CPU per core (a vCPU) and RAM per GB at their monthly prices over
// collector.MonthHours, RAM per GiB (times 1.073741824, as stated per GB), and each storage type per GiB the same way, from
// its price per the GB its label states. Storage is on Cyta's central SAN, so it is block storage. It fails with
// format_changed when the CPU or RAM add-on, or any storage add-on, is missing or does not parse.
func addOns(rows map[string]string) ([]*model.CloudOffer, error) {
	cpu, cpuStated, cErr := price(rows[rowCPUAddOn])
	ram, ramStated, rErr := price(rows[rowRAMAddOn])

	if cErr != nil || rErr != nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	gib := new(big.Rat).SetFrac64(int64(collector.GiB), int64(collector.GB))
	out := []*model.CloudOffer{
		component(sku, model.Component_COMPONENT_VCPU, "vcpu", cpu, attrs(cpuStated, "core-month")),
		component(sku, model.Component_COMPONENT_MEMORY_GIB, "memory_gib", new(big.Rat).Mul(ram, gib), attrs(ramStated, "GB-month")),
	}

	labels := make([]string, 0, len(rows))

	for label := range rows {
		labels = append(labels, label)
	}

	slices.Sort(labels)

	storage := 0

	for _, label := range labels {
		m := storageRow.FindStringSubmatch(label)

		if m == nil {
			continue
		}

		amount, stated, sErr := price(rows[label])
		per, unit := big.NewRat(1, 1), "GB-month"

		if m[2] != "" {
			per.SetString(m[2])
			unit = m[2] + " " + unit
		}

		if sErr != nil || per.Sign() <= 0 {
			return nil, collector.Fail(collector.ClassFormat)
		}

		a := attrs(stated, unit)
		a["storage_type"] = "block"
		amount.Mul(amount, gib).Quo(amount, per)
		out = append(out, component("Storage-"+m[1], model.Component_COMPONENT_STORAGE_GIB, "storage_gib", amount, a))
		storage++
	}

	if storage == 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// component returns a component record in region collector.Global at a monthly amount per unit, per hour.
func component(name string, part model.Component, qualifier string, monthly *big.Rat, a map[string]string) *model.CloudOffer {
	return &model.CloudOffer{
		Id:        provider + ":" + collector.Global + ":" + name + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    collector.Global,
		Sku:       name,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: hourly(monthly)},
		Attrs:     a,
		Source:    ID,
	}
}

// price parses a price cell, "€27,00", into its amount and the amount as stated with a decimal point ("27.00"), failing
// with format_changed on any other cell or a price that is not positive.
func price(cell string) (*big.Rat, string, error) {
	m := euro.FindStringSubmatch(cell)

	if m == nil {
		return nil, "", collector.Fail(collector.ClassFormat)
	}

	stated := m[1] + "." + m[2]
	r, pErr := decimal.Parse(stated)

	if pErr != nil || r.Sign() <= 0 {
		return nil, "", collector.Fail(collector.ClassFormat)
	}

	return r, stated, nil
}

// hourly returns the on-demand price per hour of a monthly amount, over collector.MonthHours.
func hourly(monthly *big.Rat) *model.Price {
	return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: collector.MonthlyToHourly(monthly)}
}

// attrs returns the attributes every record carries: the price as stated, its unit, and that it includes VAT.
func attrs(stated string, unit string) map[string]string {
	return map[string]string{"stated_price": stated, "stated_unit": unit, "tax_included": "true"}
}

// TrimFixture keeps what the collector reads of the page: its tables and its VAT note.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	doc, pErr := html.Parse(bytes.NewReader(body))

	if pErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	var b bytes.Buffer

	b.WriteString("<!doctype html><html><body>\n")

	for n := range doc.Descendants() {
		note := n.Type == html.ElementNode && n.DataAtom == atom.Li && text(n) == vatNote

		if n.Type != html.ElementNode || n.DataAtom != atom.Table && !note {
			continue
		}

		if err := html.Render(&b, n); err != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		b.WriteString("\n")
	}

	b.WriteString("</body></html>\n")

	return b.Bytes(), nil
}
