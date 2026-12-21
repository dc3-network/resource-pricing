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

package melita

import (
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/melita"

// TestCollectFixtures parses the recorded page in testdata/melita without touching the network.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o
	}

	// Today: Server A to F.
	if len(byID) != 6 {
		t.Fatalf("%d offers", len(byID))
	}

	cases := []struct {
		id, amount, stated    string
		vcpu, memory, storage float64
	}{
		// The Linux price, 58 a month over 728 hours; 1 GB of RAM is 0.931322574615478515625 GiB.
		{"melita:mt-madliena:Server-A:on_demand", "0.07967032967", "58", 1, 0.9313225746154785, 50},
		{"melita:mt-madliena:Server-F:on_demand", "0.29532967033", "215", 4, 7.450580596923828, 400},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p, r := o.GetPrice(), o.GetResources()
		want := map[string]string{"stated_price": c.stated, "stated_unit": "month", "tax_included": "unknown", collector.AttrPriceScope: collector.Global}

		if o.GetKind() != model.OfferKind_OFFER_KIND_INSTANCE || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM || p.GetAmount() != c.amount || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "EUR" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage || !maps.Equal(o.GetAttrs(), want) {
			t.Errorf("%s: got %v", c.id, o)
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

// cardHTML is a pricing card as the page renders it.
func cardHTML(name string, specs []string, from string, linux string, unit string) string {
	var b strings.Builder

	for _, s := range specs {
		b.WriteString(`<li class="check-icon">` + s + `</li> `)
	}

	return `<div class="card-wrap offer-card"><div class="card column between-xs"> <div class="card-details"> <h4 class="pricing-table-title"><span class="os">Linux</span> ` + name + `</h4> <ul class="check-list-bullets"> ` + b.String() + `</ul> </div> <div class="price-container price-wrap text-center"> <p class="price-from">` + from + `</p> <h4 class="price"> <span class="show" data-os="Linux">` + linux + `</span> <span data-os="Windows">€92</span> </h4> <p class="font-primary">` + unit + `</p> </div> </div></div>`
}

// specs are Server A's spec lines.
var specs = []string{"1 CPU Core", "1GB RAM", "50GB Encrypted Disk Capacity", "0.5TB Monthly Bandwidth", "1 Public IP"}

func pageHTML(cards ...string) string {
	return `<html><body><div class="os-toggle"><div data-os="Linux"><span>Linux</span></div></div>` + strings.Join(cards, "") + `</body></html>`
}

func TestServers(t *testing.T) {
	got, sErr := servers([]byte(pageHTML(cardHTML("Server A", specs, "from", "€58", "per month"))))

	if sErr != nil || len(got) != 1 || got[0].name != "Server A" || len(got[0].specs) != 5 || !got[0].from || !got[0].perMonth || got[0].price != "€58" {
		t.Fatalf("got %+v %v", got, sErr)
	}
}

// TestOffersFormatChecks fails with format_changed when too few servers are offered, two share a name, or a card's specs or
// Linux price do not parse.
func TestOffersFormatChecks(t *testing.T) {
	five := func(edit func(i int) string) []server {
		var cards []string

		for i := range minServers {
			cards = append(cards, edit(i))
		}

		list, _ := servers([]byte(pageHTML(cards...)))

		return list
	}
	card := func(i int) string { return cardHTML("Server "+strconv.Itoa(i), specs, "from", "€58", "per month") }

	if res, err := offers(five(card)); err != nil || len(res.Offers) != minServers {
		t.Fatalf("at the floor: %v", err)
	}

	cases := map[string]func(i int) string{
		"same name":      func(i int) string { return cardHTML("Server A", specs, "from", "€58", "per month") },
		"no name":        func(i int) string { return cardHTML(" ", specs, "from", "€58", "per month") },
		"no from":        func(i int) string { return cardHTML("S"+strconv.Itoa(i), specs, "", "€58", "per month") },
		"not per month":  func(i int) string { return cardHTML("S"+strconv.Itoa(i), specs, "from", "€58", "per year") },
		"no Linux price": func(i int) string { return cardHTML("S"+strconv.Itoa(i), specs, "from", "", "per month") },
		"other currency": func(i int) string { return cardHTML("S"+strconv.Itoa(i), specs, "from", "$58", "per month") },
		"price zero":     func(i int) string { return cardHTML("S"+strconv.Itoa(i), specs, "from", "€0", "per month") },
		"no CPU":         func(i int) string { return cardHTML("S"+strconv.Itoa(i), specs[1:], "from", "€58", "per month") },
		"no RAM": func(i int) string {
			return cardHTML("S"+strconv.Itoa(i), []string{specs[0], specs[2]}, "from", "€58", "per month")
		},
		"no disk": func(i int) string { return cardHTML("S"+strconv.Itoa(i), specs[:2], "from", "€58", "per month") },
		"two RAM lines": func(i int) string {
			return cardHTML("S"+strconv.Itoa(i), append([]string{"2GB RAM"}, specs...), "from", "€58", "per month")
		},
		"zero RAM": func(i int) string {
			return cardHTML("S"+strconv.Itoa(i), []string{specs[0], "0GB RAM", specs[2]}, "from", "€58", "per month")
		},
	}

	for name, edit := range cases {
		if _, err := offers(five(edit)); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	few := five(card)[:minServers-1]

	if _, err := offers(few); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("too few: %v", err)
	}
}

func TestResources(t *testing.T) {
	r, ok := resources([]string{"4 CPU Cores", "512MB RAM", "1TB Encrypted Disk Capacity"})

	if !ok || r.GetVcpu() != 4 || r.GetMemoryGib() != 0.476837158203125 || r.GetStorageGb() != 1000 {
		t.Fatalf("got %v %v", r, ok)
	}
}

// TestTrimFixture keeps the pricing cards and drops the rest of the page.
func TestTrimFixture(t *testing.T) {
	page := strings.Replace(pageHTML(cardHTML("Server A", specs, "from", "€58", "per month")), "<body>", "<body><h1>Your server</h1>", 1)
	req, _ := http.NewRequest(http.MethodGet, pageURL, nil)
	trimmed, tErr := New(nil).(*Collector).TrimFixture(req, []byte(page))

	if tErr != nil || strings.Contains(string(trimmed), "<h1>") || strings.Contains(string(trimmed), "os-toggle") {
		t.Fatalf("got %s %v", trimmed, tErr)
	}

	if got, err := servers(trimmed); err != nil || len(got) != 1 || got[0].price != "€58" || !got[0].perMonth {
		t.Fatalf("trimmed page parses to %+v %v", got, err)
	}
}

// TestCollectFormatChecks fails the source with format_changed when the page no longer has its pricing cards.
func TestCollectFormatChecks(t *testing.T) {
	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, pageURL, nil)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(pageHTML()), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := New(collector.NewReplayClient(dir, fixtures)).Collect(context.Background()); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("got %v", err)
	}
}
