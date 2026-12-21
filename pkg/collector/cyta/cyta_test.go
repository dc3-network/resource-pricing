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

package cyta

import (
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/cyta"

// TestCollectFixtures parses the recorded page in testdata/cyta without touching the network.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	regionCounts := map[string]int{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o
		regionCounts[o.GetRegion()]++
	}

	// Today: the standard package and 4 add-ons in each of the 3 Atlas regions.
	if len(byID) != 15 {
		t.Fatalf("%d offers", len(byID))
	}

	if got := slices.Sorted(maps.Keys(regionCounts)); !slices.Equal(got, regions) {
		t.Fatalf("regions %v", got)
	}

	// 27.00 a month over 728 hours, VAT included as stated; 1 GB of RAM is 0.931322574615478515625 GiB.
	server := byID["cyta:cy-latsia-1:Cloud-Server-Linux:on_demand"]

	if p, r, a := server.GetPrice(), server.GetResources(), server.GetAttrs(); p.GetAmount() != "0.037087912088" || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || server.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || server.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || r.GetVcpu() != 1 || r.GetMemoryGib() != 0.9313225746154785 || r.GetStorageGb() != 0 || a["stated_price"] != "27.00" || a["stated_unit"] != "month" || a["tax_included"] != "true" || a[collector.AttrPriceScope] != collector.Global {
		t.Errorf("server: got %v", server)
	}

	cases := []struct {
		id, amount, stated, unit string
		part                     model.Component
	}{
		// 10.00 per core-month over 728 hours.
		{"cyta:cy-larnaca-1:Cloud-Server-Linux:on_demand:vcpu", "0.013736263736", "10.00", "core-month", model.Component_COMPONENT_VCPU},
		// 10.00 per GB-month is 10.00 * 1.073741824 / 728 per GiB-hour.
		{"cyta:cy-larnaca-1:Cloud-Server-Linux:on_demand:memory_gib", "0.014749200879", "10.00", "GB-month", model.Component_COMPONENT_MEMORY_GIB},
		// 1.50 per 50 GB-month is 0.03 * 1.073741824 / 728 per GiB-hour.
		{"cyta:cy-nicosia-platy:Storage-HDD:on_demand:storage_gib", "0.000044247603", "1.50", "50 GB-month", model.Component_COMPONENT_STORAGE_GIB},
		{"cyta:cy-nicosia-platy:Storage-SSD:on_demand:storage_gib", "0.000103244406", "0.07", "GB-month", model.Component_COMPONENT_STORAGE_GIB},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, a := o.GetPrice(), o.GetAttrs()

		if o.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT || o.GetComponent() != c.part || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || p.GetAmount() != c.amount || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || a["stated_price"] != c.stated || a["stated_unit"] != c.unit || a["tax_included"] != "true" || a[collector.AttrPriceScope] != collector.Global {
			t.Errorf("%s: got %v", c.id, o)
		}

		if storage := c.part == model.Component_COMPONENT_STORAGE_GIB; storage != (a["storage_type"] == "block") {
			t.Errorf("%s: storage_type %q", c.id, a["storage_type"])
		}
	}
}

// TestHTTPErrorClass fails with a publishable class when the page is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}

// pageHTML is a pricing table as the page renders it, with rows of label, Windows and Linux cells, and the VAT note.
func pageHTML(note string, rows ...[3]string) string {
	var b strings.Builder

	b.WriteString(`<html><body><table class="table"><thead class="thead-dark"><tr><th scope="col">Cloud Servers</th><th scope="col"><div class="text-center">Operating System<br>Windows</div></th><th scope="col"><div class="text-center">Operating System<br>Linux</div></th></tr></thead><tr><td colspan="3"><strong>Features</strong></td></tr>`)

	for _, r := range rows {
		b.WriteString(`<tr><td>` + r[0] + `</td><td align="center">` + r[1] + `</td><td align="center">` + r[2] + `</td></tr>`)
	}

	b.WriteString(`</table><p><strong>Notes:</strong></p><ol><li> ` + note + `</li></ol></body></html>`)

	return b.String()
}

// standard returns the rows of today's table.
func standard() [][3]string {
	return [][3]string{
		{"Monthly Subscription", "€33,59", "€27,00"},
		{"CPU Core", "1", "1"},
		{"GB Guaranteed RAM", "1", "1"},
		{"GB Effective HDD Storage", "&nbsp;", "&nbsp;"},
		{"Add-ons", "Monthly Subscription", "Monthly Subscription"},
		{"Storage HDD (per 50 GB)", "€1,50", "€1,50"},
		{"Storage SSD (ανά GB)", "€0,07", "€0,07"},
		{"CPU per Core", "€16,60", "€10,00"},
		{"Ram per GB", "€10,00", "€10,00"},
	}
}

// edit returns today's rows with the row labelled label replaced by row, or removed when row is empty.
func edit(label string, row [3]string) [][3]string {
	var out [][3]string

	for _, r := range standard() {
		switch {
		case r[0] != label:
			out = append(out, r)
		case row[0] != "":
			out = append(out, row)
		}
	}

	return out
}

func TestLinuxPrices(t *testing.T) {
	rows, rErr := linuxPrices([]byte(pageHTML(vatNote, standard()...)))

	if rErr != nil || rows[rowSubscription] != "€27,00" || rows[rowCPUAddOn] != "€10,00" || rows[rowStorage] != "" || rows["Features"] != "" {
		t.Fatalf("got %v %v", rows, rErr)
	}

	bad := map[string]string{
		"no VAT note":         pageHTML("Prices exclude VAT.", standard()...),
		"no Linux column":     strings.Replace(pageHTML(vatNote, standard()...), "<br>Linux", "<br>Unix", 1),
		"two Linux columns":   strings.Replace(pageHTML(vatNote, standard()...), "<br>Windows", "<br>Linux", 1),
		"no subscription row": pageHTML(vatNote, edit(rowSubscription, [3]string{})...),
		"challenge page":      `<html><head></head><body><script type="text/javascript">eval(function(p,a,c,k,e,d){})</script></body></html>`,
	}

	for name, page := range bad {
		if _, err := linuxPrices([]byte(page)); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestOffersFormatChecks fails with format_changed when a price or spec does not parse or an add-on is missing.
func TestOffersFormatChecks(t *testing.T) {
	cases := map[string][][3]string{
		"price without cents":   edit(rowSubscription, [3]string{rowSubscription, "€33,59", "€27"}),
		"price with a point":    edit(rowSubscription, [3]string{rowSubscription, "€33,59", "€27.00"}),
		"price in another unit": edit(rowSubscription, [3]string{rowSubscription, "€33,59", "$27,00"}),
		"price zero":            edit(rowCPUAddOn, [3]string{rowCPUAddOn, "€16,60", "€0,00"}),
		"no cores":              edit(rowCores, [3]string{}),
		"RAM not a number":      edit(rowRAM, [3]string{rowRAM, "1", "one"}),
		"no CPU add-on":         edit(rowCPUAddOn, [3]string{}),
		"no RAM add-on":         edit(rowRAMAddOn, [3]string{}),
		"storage add-on price":  edit("Storage SSD (ανά GB)", [3]string{"Storage SSD (ανά GB)", "€0,07", "-"}),
		"storage per zero GB":   edit("Storage HDD (per 50 GB)", [3]string{"Storage HDD (per 0 GB)", "€1,50", "€1,50"}),
		"no storage add-on": func() [][3]string {
			rows := edit("Storage HDD (per 50 GB)", [3]string{})

			return slices.DeleteFunc(rows, func(r [3]string) bool { return strings.HasPrefix(r[0], "Storage SSD") })
		}(),
	}

	for name, rows := range cases {
		table, lErr := linuxPrices([]byte(pageHTML(vatNote, rows...)))

		if lErr != nil {
			t.Fatalf("%s: %v", name, lErr)
		}

		if _, err := offers(table); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A storage figure in the standard package is published in GB; a storage add-on in another unit is not a storage row.
	rows := edit(rowStorage, [3]string{rowStorage, "&nbsp;", "40"})
	rows = append(rows, [3]string{"Storage SSD (per TB)", "€70,00", "€70,00"})
	table, _ := linuxPrices([]byte(pageHTML(vatNote, rows...)))
	got, oErr := offers(table)

	if oErr != nil || len(got) != 5 || got[0].GetResources().GetStorageGb() != 40 {
		t.Fatalf("storage: %v %v", got, oErr)
	}
}

// TestTrimFixture keeps the tables and the VAT note and drops the rest of the page.
func TestTrimFixture(t *testing.T) {
	page := strings.Replace(pageHTML(vatNote, standard()...), "<body>", "<body><h1>Cloud Servers</h1><ol><li>Pay-per-use</li></ol>", 1)
	req, _ := http.NewRequest(http.MethodGet, pageURL, nil)
	trimmed, tErr := New(nil).(*Collector).TrimFixture(req, []byte(page))

	if tErr != nil || strings.Contains(string(trimmed), "<h1>") || strings.Contains(string(trimmed), "Pay-per-use") {
		t.Fatalf("got %s %v", trimmed, tErr)
	}

	rows, rErr := linuxPrices(trimmed)

	if rErr != nil || rows[rowSubscription] != "€27,00" {
		t.Fatalf("trimmed page parses to %v %v", rows, rErr)
	}
}

// TestCollectFormatChecks fails the source with format_changed when the page no longer has the pricing table.
func TestCollectFormatChecks(t *testing.T) {
	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, pageURL, nil)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(pageHTML(vatNote)), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := New(collector.NewReplayClient(dir, fixtures)).Collect(context.Background()); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("got %v", err)
	}
}
