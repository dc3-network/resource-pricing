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
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

func isFormat(err error) bool {
	return err != nil && err.Error() == collector.ClassFormat
}

// codes are minCurrencies ISO 4217 codes, USD first.
var codes = []string{"USD", "JPY", "CZK", "DKK", "GBP", "HUF", "PLN", "RON", "SEK", "CHF", "ISK", "NOK", "TRY", "AUD", "BRL", "CAD", "CNY", "HKD", "IDR", "ILS", "INR", "KRW", "MXN", "MYR", "NZD"}

// envelopeOf is one reference day, date, with a rate of "1.50" for each of currencies.
func envelopeOf(date string, currencies []string) *envelope {
	d := day{Time: date}

	for _, c := range currencies {
		d.Rates = append(d.Rates, rate{Currency: c, Rate: "1.50"})
	}

	return &envelope{Days: []day{d}}
}

func TestRates(t *testing.T) {
	res, rErr := rates(envelopeOf("2026-12-18", codes))

	if rErr != nil || len(res.Rates.GetRates()) != minCurrencies {
		t.Fatalf("got %v", rErr)
	}

	r := res.Rates.GetRates()[0]

	if r.GetId() != "ecb:eur:usd" || r.GetCurrency() != "USD" || r.GetRate() != "1.5" || r.GetSource() != ID {
		t.Fatalf("got %v", r)
	}
}

// TestFormatChecks fails with format_changed when the file holds other than one day, a malformed date, too few currencies, no
// USD, or a currency or rate in a form the collector does not know.
func TestFormatChecks(t *testing.T) {
	twoDays := envelopeOf("2026-12-18", codes)
	twoDays.Days = append(twoDays.Days, twoDays.Days[0])
	withoutUSD := append([]string{"ZAR"}, codes[1:]...)
	envelopes := map[string]*envelope{
		"no day":             {},
		"two days":           twoDays,
		"date missing":       envelopeOf("", codes),
		"date malformed":     envelopeOf("18/12/2026", codes),
		"date not a day":     envelopeOf("2026-02-30", codes),
		"too few currencies": envelopeOf("2026-12-18", codes[:minCurrencies-1]),
		"no USD":             envelopeOf("2026-12-18", withoutUSD),
		"duplicate currency": envelopeOf("2026-12-18", append(codes, "JPY")),
		"base listed":        envelopeOf("2026-12-18", append(codes, "EUR")),
		"code lowercase":     envelopeOf("2026-12-18", append(codes, "zar")),
	}

	for name, e := range envelopes {
		if _, err := rates(e); !isFormat(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	for _, v := range []string{"", "0", "-1.2", "1,5", "n/a"} {
		e := envelopeOf("2026-12-18", codes)
		e.Days[0].Rates[3].Rate = v

		if _, err := rates(e); !isFormat(err) {
			t.Errorf("rate %q: %v", v, err)
		}
	}
}

// TestDecodeError fails with decode_error when the file is not the gesmes envelope.
func TestDecodeError(t *testing.T) {
	for name, body := range map[string]string{"not XML": "{\"rates\": []}", "other root": "<?xml version=\"1.0\"?><html><Cube/></html>"} {
		dir := t.TempDir()
		req, _ := http.NewRequest(http.MethodGet, dailyURL, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}

		if _, err := New(collector.NewReplayClient(dir)).Collect(context.Background()); err == nil || !strings.HasPrefix(err.Error(), collector.ClassDecode) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
