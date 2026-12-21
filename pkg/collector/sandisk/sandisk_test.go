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
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/sandisk"

// TestCollectFixtures parses the recorded search and family responses in testdata/sandisk without touching the network.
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

		if p.GetVendor() != vendor || p.GetCategory() != model.HardwareCategory_HARDWARE_CATEGORY_SSD || p.GetSource() != ID || p.GetSourceUrl() != "" || p.GetAsOf() != "" || lp.GetType() != model.ListPriceType_LIST_PRICE_TYPE_LIST || lp.GetCurrency() != "USD" || lp.GetQuantityBasis() != 1 || lp.GetAmountMax() != "" || p.GetId() != "sandisk:ssd:"+strings.ToLower(p.GetMpn()) || p.GetSpecs()["capacity"] == "" {
			t.Fatalf("%s: got %v", p.GetId(), p)
		}
	}

	// Today: 63 part numbers in 16 families.
	if len(byID) < minPriced || len(byID) > 200 {
		t.Fatalf("%d prices", len(byID))
	}

	cases := []struct {
		id, model, amount string
		specs             map[string]string
	}{
		// The regular price, $349.99; the store's sale price ($279.99) is not read.
		{"sandisk:ssd:sdsp81100tah-000e0", "SANDISK Optimus GX PRO 850X NVMe SSD with Heatsink - 1TB", "349.99", map[string]string{"capacity": "1 TB", "endurance_tbw": "600", "form_factor": "M.2 2280 S3-M", "interface": "PCIe 4.0 x4", "nand": "Sandisk TLC 3D NAND, Sandisk 3D NAND", "protocol": "NVMe", "thermal": "With Heatsink"}},
		// Endurance with a thousands separator, "1,300".
		{"sandisk:ssd:sdsns2200tab-000g0", "SANDISK NAS 600 SATA SSD - 2TB", "624.99", map[string]string{"capacity": "2 TB", "endurance_tbw": "1300", "form_factor": "2.5-Inch(7mm)", "interface": "SATA III 6 Gb/s"}},
		// No form factor feature: the qualifier's.
		{"sandisk:ssd:sdsp51100tan-000e0", "SANDISK Optimus 5100 NVMe SSD - 1TB", "249.99", map[string]string{"capacity": "1 TB", "form_factor": "M.2 2280", "interface": "PCIe 4.0 x4", "nand": "Sandisk QLC 3D NAND, Sandisk 3D NAND", "protocol": "NVMe"}},
		// A name with trademark signs ("NVMe™ SSD for PS5® consoles").
		{"sandisk:ssd:sdsg81100tah-000e0", "SANDISK Optimus GX PRO 850P NVMe SSD for PS5 consoles - 1TB", "387.99", map[string]string{"capacity": "1 TB", "endurance_tbw": "600", "form_factor": "M.2 2280"}},
		// Two interface values; a capacity in TB with decimals.
		{"sandisk:ssd:sdss31100tbb-000g0", "SANDISK 320 SATA SSD - 1TB", "239.99", map[string]string{"capacity": "1 TB", "form_factor": "2.5-Inch(7mm)", "interface": "SATA, SATA 6Gb/s"}},
		{"sandisk:ssd:sdsnp2192tan-000e0", "SANDISK NAS 800 NVMe SSD - 1.92TB", "699.99", map[string]string{"capacity": "1.92 TB", "endurance_tbw": "3500", "form_factor": "M.2 2280"}},
		{"sandisk:ssd:sdssda-1t00-g28", "SanDisk SSD Plus 1TB", "294.99", map[string]string{"capacity": "1 TB", "form_factor": "2.5-Inch", "interface": "SATA", "nand": "Sandisk 3D NAND", "protocol": "SATA"}},
	}

	for _, c := range cases {
		p := byID[c.id]

		if p == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		if p.GetModel() != c.model || p.GetMpn() != strings.ToUpper(strings.TrimPrefix(c.id, "sandisk:ssd:")) || p.GetPrice().GetAmount() != c.amount || !maps.Equal(p.GetSpecs(), c.specs) {
			t.Errorf("%s: got %v", c.id, p)
		}
	}

	// The Outlet SSD Plus (SDSSDA-1T00-G27) states a condition; the WD and data center families are unpriced.
	for id := range byID {
		if id == "sandisk:ssd:sdssda-1t00-g27" || strings.HasPrefix(id, "sandisk:ssd:wds") || strings.HasPrefix(id, "sandisk:ssd:0ts") {
			t.Errorf("unpriced or Outlet product emitted: %s", id)
		}
	}
}

// TestHTTPErrorClass fails with a publishable class when the search is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
