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
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/amd-epyc"

// TestCollectFixtures parses the recorded specifications page in testdata/amd-epyc without touching the network.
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

		if p.GetVendor() != vendor || p.GetCategory() != model.HardwareCategory_HARDWARE_CATEGORY_CPU || p.GetSource() != ID || p.GetSourceUrl() != "" || p.GetAsOf() != "" || lp.GetType() != model.ListPriceType_LIST_PRICE_TYPE_LIST || lp.GetCurrency() != "USD" || lp.GetQuantityBasis() != 1000 || lp.GetAmountMax() != "" || !strings.HasPrefix(p.GetId(), "amd:cpu:epyc-") {
			t.Fatalf("%s: got %v", p.GetId(), p)
		}
	}

	// Today: 185 EPYCs, every one priced.
	if len(byID) < minPriced || len(byID) > 400 {
		t.Fatalf("%d prices", len(byID))
	}

	cases := []struct {
		id, model, mpn, amount string
		specs                  map[string]string
	}{
		{"amd:cpu:epyc-9355", "EPYC 9355", "100-000001148", "3694", map[string]string{"series": "EPYC 9005 Series", "cores": "32", "threads": "64", "base_clock_ghz": "3.55", "boost_clock_ghz": "4.4", "l3_cache_mb": "256", "tdp_w": "280", "socket": "SP5"}},
		// Two Default TDPs, "155 / 170"; an OPN of another form.
		{"amd:cpu:epyc-7261", "EPYC 7261", "PS7261BEV8RAF", "570", map[string]string{"series": "EPYC 7001 Series", "cores": "8", "threads": "16", "base_clock_ghz": "2.5", "boost_clock_ghz": "2.9", "l3_cache_mb": "64", "tdp_w": "155 / 170", "socket": "SP3"}},
		// The 9006 series states a Default CPU Power instead of a TDP.
		{"amd:cpu:epyc-9996", "EPYC 9996", "100-000001041", "14904", map[string]string{"series": "EPYC 9006 Series", "cores": "256", "threads": "512", "base_clock_ghz": "2.55", "boost_clock_ghz": "4.1", "l3_cache_mb": "1024", "default_cpu_power": "600W (CPU Power Range: 400W-600W)", "socket": "SP7"}},
		// The page's OPN carries a zero-width space: "100-000000504​".
		{"amd:cpu:epyc-7773x", "EPYC 7773X", "100-000000504", "8800", map[string]string{"series": "EPYC 7003 Series", "cores": "64", "threads": "128", "base_clock_ghz": "2.2", "boost_clock_ghz": "3.5", "l3_cache_mb": "768", "tdp_w": "280", "socket": "SP3"}},
		// No tray OPN stated.
		{"amd:cpu:epyc-7371", "EPYC 7371", "", "1550", map[string]string{"series": "EPYC 7001 Series", "cores": "16", "threads": "32", "base_clock_ghz": "3.1", "boost_clock_ghz": "3.8", "l3_cache_mb": "64", "tdp_w": "200", "socket": "SP3"}},
		{"amd:cpu:epyc-4124p", "EPYC 4124P", "100-000001570", "149", map[string]string{"series": "EPYC 4004 Series", "cores": "4", "threads": "8", "base_clock_ghz": "3.8", "boost_clock_ghz": "5.1", "l3_cache_mb": "16", "tdp_w": "65", "socket": "AM5"}},
	}

	for _, c := range cases {
		p := byID[c.id]

		if p == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		if p.GetModel() != c.model || p.GetMpn() != c.mpn || p.GetPrice().GetAmount() != c.amount || !maps.Equal(p.GetSpecs(), c.specs) {
			t.Errorf("%s: got %v", c.id, p)
		}
	}

	// Opterons are listed without a 1kU price.
	for id := range byID {
		if strings.Contains(id, "opteron") {
			t.Errorf("unpriced product emitted: %s", id)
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
