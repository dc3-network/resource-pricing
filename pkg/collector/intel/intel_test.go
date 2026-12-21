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
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/intel-ark"

// TestCollectFixtures parses the recorded pages and prices in testdata/intel-ark without touching the network. Recording
// reads the first 5 of the 25 Xeon series pages (collector.FixturePages), so the run-wide floors do not apply.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.HardwarePrice{}

	for _, p := range res.Prices {
		if byID[p.GetId()] != nil {
			t.Fatalf("duplicate id %s", p.GetId())
		}

		byID[p.GetId()] = p
		lp := p.GetPrice()

		if p.GetVendor() != vendor || p.GetCategory() != model.HardwareCategory_HARDWARE_CATEGORY_CPU || p.GetSource() != ID || p.GetMpn() != "" || p.GetSourceUrl() != "" || p.GetAsOf() != "" || lp.GetType() != model.ListPriceType_LIST_PRICE_TYPE_RCP || lp.GetCurrency() != "USD" || lp.GetQuantityBasis() != 0 || !strings.HasPrefix(p.GetId(), "intel:cpu:xeon-") {
			t.Fatalf("%s: got %v", p.GetId(), p)
		}
	}

	// Today: 232 of the 238 products of the five series pages have an RCP.
	if len(byID) < 150 || len(byID) > 400 {
		t.Fatalf("%d prices", len(byID))
	}

	cases := []struct {
		id, model, amount, amountMax string
		specs                        map[string]string
	}{
		{"intel:cpu:xeon-6980p", "Xeon 6980P", "13955", "", map[string]string{"cores": "128", "threads": "256", "base_frequency_ghz": "2", "max_turbo_frequency_ghz": "3.9", "cache_mb": "504", "tdp_w": "500"}},
		// A range: "$6159.00-$6169.00". The workstation parts also state Processor Base Power.
		{"intel:cpu:xeon-696x", "Xeon 696X", "6159", "6169", map[string]string{"cores": "64", "threads": "128", "base_frequency_ghz": "2.4", "max_turbo_frequency_ghz": "4.8", "cache_mb": "336", "tdp_w": "350", "processor_base_power_w": "350"}},
		// Figures as stated: "2.00 GHz", "52.5 MB".
		{"intel:cpu:xeon-platinum-8480+", "Xeon Platinum 8480+", "11995", "", map[string]string{"cores": "56", "threads": "112", "base_frequency_ghz": "2.00", "max_turbo_frequency_ghz": "3.80", "cache_mb": "105", "tdp_w": "350"}},
		{"intel:cpu:xeon-gold-5512u", "Xeon Gold 5512U", "1476", "", map[string]string{"cores": "28", "threads": "56", "base_frequency_ghz": "2.1", "max_turbo_frequency_ghz": "3.7", "cache_mb": "52.5", "tdp_w": "185"}},
		// "Intel® Xeon® 6960E+ processor", from the Xeon 6+ series.
		{"intel:cpu:xeon-6960e+", "Xeon 6960E+", "4608", "", map[string]string{"cores": "144", "threads": "144", "base_frequency_ghz": "2.4", "max_turbo_frequency_ghz": "3.2", "cache_mb": "432", "tdp_w": "330"}},
	}

	for _, c := range cases {
		p := byID[c.id]

		if p == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		if p.GetModel() != c.model || p.GetPrice().GetAmount() != c.amount || p.GetPrice().GetAmountMax() != c.amountMax || !maps.Equal(p.GetSpecs(), c.specs) {
			t.Errorf("%s: got %v", c.id, p)
		}
	}

	// ARK lists the 6979P without an RCP.
	if byID["intel:cpu:xeon-6979p"] != nil {
		t.Error("unpriced product emitted")
	}
}

// TestHTTPErrorClass fails with a publishable class when a page is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}

// flaky answers the price endpoint with 404 the first fails times, then serves the fixtures.
type flaky struct {
	replay *collector.ReplayTransport
	fails  int
	tries  int
}

func (f *flaky) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == rcpPath {
		f.tries++

		if f.tries <= f.fails {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Header: http.Header{}, Request: req}, nil
		}
	}

	return f.replay.RoundTrip(req)
}

// TestNotFoundRetried retries the price endpoint's 404 up to notFoundAttempts requests, then fails.
func TestNotFoundRetried(t *testing.T) {
	for fails, want := range map[int]string{notFoundAttempts - 1: "", notFoundAttempts: "http_status 404"} {
		client := collector.NewHTTPClient(collector.WithTransport(&flaky{replay: &collector.ReplayTransport{Dirs: []string{fixtures}}, fails: fails}), collector.WithBackoff(time.Millisecond), collector.WithRateLimit(1000), collector.WithMaxPages(collector.FixturePages))
		_, cErr := New(client).Collect(context.Background())

		if got := errorText(cErr); got != want {
			t.Errorf("%d 404s: got %q, want %q", fails, got, want)
		}
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}
