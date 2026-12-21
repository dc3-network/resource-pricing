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

package ecb

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

const fixtures = "../../../testdata/ecb-fx"

// TestCollectFixtures parses the recorded daily file in testdata/ecb-fx without touching the network.
func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	f := res.Rates

	if f.GetPublisher() != publisher || f.GetBase() != "EUR" || f.GetDate() != "2026-12-18" || len(res.Offers)+len(res.Prices) != 0 {
		t.Fatalf("got %v", f)
	}

	// The file of 2026-12-18, every rate as published with trailing zeros dropped (CZK "24.500", HUF "365.70").
	want := map[string]string{"USD": "1.0704", "JPY": "172.87", "CZK": "24.5", "DKK": "7.4756", "GBP": "0.83648", "HUF": "365.7", "PLN": "4.4383", "RON": "5.3497", "SEK": "11.283", "CHF": "0.9293", "ISK": "136.4", "NOK": "10.7", "TRY": "55.0372", "AUD": "1.6548", "BRL": "6.0752", "CAD": "1.5453", "CNY": "7.1757", "HKD": "8.3868", "IDR": "19717.36", "ILS": "3.5508", "INR": "98.813", "KRW": "1439.74", "MXN": "21.3959", "MYR": "4.4807", "NZD": "1.9989", "PHP": "68.66", "SGD": "1.3933", "THB": "36.608", "ZAR": "18.9676"}
	got := map[string]string{}

	for _, r := range f.GetRates() {
		if r.GetId() != "ecb:eur:"+strings.ToLower(r.GetCurrency()) || r.GetSource() != ID {
			t.Errorf("%s: got %v", r.GetCurrency(), r)
		}

		got[r.GetCurrency()] = r.GetRate()
	}

	if len(f.GetRates()) != len(want) || !maps.Equal(got, want) {
		t.Fatalf("rates: got %v", got)
	}
}

// TestHTTPErrorClass fails with a publishable class when the file is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
