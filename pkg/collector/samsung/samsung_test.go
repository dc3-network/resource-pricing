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

package samsung

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/samsung"

// TestCollectFixtures parses the recorded sitemap and product pages in testdata/samsung without touching the network. Replay
// caps the pages read at collector.FixturePages, so the fixtures hold the first 5 families in slug order.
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

		if p.GetVendor() != vendor || p.GetCategory() != model.HardwareCategory_HARDWARE_CATEGORY_SSD || p.GetSource() != ID || p.GetSourceUrl() != "" || p.GetAsOf() != "" || lp.GetType() != model.ListPriceType_LIST_PRICE_TYPE_MSRP || lp.GetCurrency() != "USD" || lp.GetQuantityBasis() != 1 || lp.GetAmountMax() != "" || !strings.HasPrefix(p.GetId(), "samsung:ssd:mz-") {
			t.Fatalf("%s: got %v", p.GetId(), p)
		}
	}

	// Today: 870 EVO (6), 9100 PRO with and without heatsink (8), 980 PRO (2), 990 EVO (2) and 990 EVO Plus (3).
	if len(byID) < 15 || len(byID) > 40 {
		t.Fatalf("%d prices", len(byID))
	}

	cases := []struct {
		id, model, mpn, amount string
		specs                  map[string]string
	}{
		{"samsung:ssd:mz-77e1t0b-am", "870 EVO 1 TB", "MZ-77E1T0B/AM", "414.99", map[string]string{"capacity_tb": "1", "interface": "SATA", "form_factor": "2.5 inch"}},
		// Storage "500GB", stated without a space.
		{"samsung:ssd:mz-77e500b-am", "870 EVO 500GB", "MZ-77E500B/AM", "299.99", map[string]string{"capacity_gb": "500", "interface": "SATA", "form_factor": "2.5 inch"}},
		// The product name at the end of the title: "8TB SATA 2.5 inch SSD 870 EVO".
		{"samsung:ssd:mz-77e8t0b-am", "870 EVO 8 TB", "MZ-77E8T0B/AM", "3519.99", map[string]string{"capacity_tb": "8", "interface": "SATA", "form_factor": "2.5 inch"}},
		// The Model attribute; the title's "NVMeTM".
		{"samsung:ssd:mz-vap4t0cw", "9100 PRO w/ Heatsink 4 TB", "MZ-VAP4T0CW", "1399.99", map[string]string{"capacity_tb": "4", "interface": "NVMe", "form_factor": "M.2"}},
		{"samsung:ssd:mz-vap8t0b-am", "9100 PRO 8 TB", "MZ-VAP8T0B/AM", "2719.99", map[string]string{"capacity_tb": "8", "interface": "NVMe", "form_factor": "M.2"}},
		// The 980 PRO's 2 TB is priced below its 1 TB, as Samsung states it.
		{"samsung:ssd:mz-v8p2t0b-am", "980 PRO 2 TB", "MZ-V8P2T0B/AM", "129.99", map[string]string{"capacity_tb": "2", "interface": "NVMe", "form_factor": "M.2"}},
		{"samsung:ssd:mz-v9s4t0b-am", "990 EVO Plus 4 TB", "MZ-V9S4T0B/AM", "1049.99", map[string]string{"capacity_tb": "4", "interface": "NVMe", "form_factor": "M.2"}},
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
}

// TestHTTPErrorClass fails with a publishable class when the sitemap is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
