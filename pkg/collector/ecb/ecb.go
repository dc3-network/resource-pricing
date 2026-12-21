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

// Package ecb collects the ECB's euro foreign exchange reference rates from its daily XML file, a gesmes Envelope holding one
// day's Cube: <Cube time="2026-12-18"> with one <Cube currency="USD" rate="1.0704"/> per currency, each rate the units of that
// currency per 1 EUR. One request. The rates are reference data: no price in the dataset is converted with them.
package ecb

import (
	"context"
	"encoding/xml"
	"regexp"
	"strings"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// ID is the source registry id.
	ID        = "ecb-fx"
	publisher = "ecb"
	dailyURL  = "https://www.ecb.europa.eu/stats/eurofxref/eurofxref-daily.xml"
	// base is the currency every rate prices one unit of.
	base     = "EUR"
	maxBytes = 1 << 20
	// required is a currency the file has always carried; without it the file is not the reference rates.
	required = "USD"
)

// minCurrencies is a sanity floor that catches a change of upstream format: today the file carries 29 currencies. The ECB has
// suspended a currency before (RUB, 2022), so the floor leaves room for a few more.
const minCurrencies = 25

// isoCode is an ISO 4217 currency code as the file states it.
var isoCode = regexp.MustCompile(`^[A-Z]{3}$`)

func init() {
	collector.Register(ID, New)
}

// Collector implements collector.Collector for the ECB reference rates.
type Collector struct {
	client *collector.HTTPClient
}

// New returns an ECB reference rates collector using client.
func New(client *collector.HTTPClient) collector.Collector {
	return &Collector{client: client}
}

func (c *Collector) ID() string                 { return ID }
func (c *Collector) Kind() model.FileKind       { return model.FileKind_FILE_KIND_FX }
func (c *Collector) Provider() string           { return publisher }
func (c *Collector) Cadence() collector.Cadence { return collector.Daily }
func (c *Collector) RequiredEnv() []string      { return nil }

// envelope is the daily file: its outer Cube holds one Cube per reference day (one in the daily file).
type envelope struct {
	XMLName xml.Name `xml:"Envelope"`
	Days    []day    `xml:"Cube>Cube"`
}

// day is one reference day: its date and one Cube per currency.
type day struct {
	Time  string `xml:"time,attr"`
	Rates []rate `xml:"Cube"`
}

// rate is one currency's reference rate: units of currency per 1 EUR, as a decimal string.
type rate struct {
	Currency string `xml:"currency,attr"`
	Rate     string `xml:"rate,attr"`
}

// Collect emits one rate per currency of the latest reference day.
func (c *Collector) Collect(ctx context.Context) (*collector.Result, error) {
	b, gErr := c.client.GetBytes(ctx, dailyURL, nil, maxBytes)

	if gErr != nil {
		return nil, gErr
	}

	var e envelope

	if xml.Unmarshal(b, &e) != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	return rates(&e)
}

// rates builds the FX file of the envelope's one reference day, its rates as published, normalized ("24.500" is "24.5"). It
// fails with format_changed unless the file holds exactly one day with a YYYY-MM-DD date and at least minCurrencies distinct
// ISO 4217 currencies other than EUR, USD among them, each with a positive decimal rate.
func rates(e *envelope) (*collector.Result, error) {
	if len(e.Days) != 1 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	d := e.Days[0]

	if _, pErr := time.Parse(time.DateOnly, d.Time); pErr != nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	f := &model.FxRateFile{Publisher: publisher, Base: base, Date: d.Time}
	seen := map[string]bool{}

	for _, r := range d.Rates {
		amount, nErr := decimal.Normalize(r.Rate)

		if nErr != nil || !decimal.Positive(amount) || !isoCode.MatchString(r.Currency) || r.Currency == base || seen[r.Currency] {
			return nil, collector.Fail(collector.ClassFormat)
		}

		seen[r.Currency] = true
		f.Rates = append(f.Rates, &model.FxRate{Id: publisher + ":" + strings.ToLower(base) + ":" + strings.ToLower(r.Currency), Currency: r.Currency, Rate: amount, Source: ID})
	}

	if len(f.Rates) < minCurrencies || !seen[required] {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &collector.Result{Rates: f}, nil
}
