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

package collector

import (
	"math/big"

	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// capHours separates a monthly cap from a monthly estimate. Providers that cap hourly billing do so at about 672 hours (four
// weeks) or 714 (Vultr, whose hourly price is rounded); providers that estimate a month quote 744 hourly charges (31 days),
// rounded down to the cent, which can land a fraction of an hour below 744. A monthly price below capHours hourly charges is
// a cap; at or above it, the bill never reaches it.
const capHours = 740

// MonthHours is the hours in a month of a component priced per month (block storage per GB-month, an IPv4 address per month):
// 52 weeks of 168 hours over 12 months.
const MonthHours = 52 * 7 * 24 / 12

// hourlyScale is the fractional digits a price per month divided into hours is rounded to: 12 keeps at least six significant
// digits of any price above 0.0001 a GB-month.
const hourlyScale = 12

// MonthlyToHourly returns a positive monthly amount per hour, over MonthHours, rounded half up to hourlyScale places.
func MonthlyToHourly(monthly *big.Rat) string {
	return decimal.Round(new(big.Rat).Quo(monthly, big.NewRat(MonthHours, 1)), hourlyScale)
}

// OnDemandPrice returns the on-demand price per hour of an hourly and a monthly amount as an upstream states them ("" when
// absent): the hourly amount, with the monthly amount as monthly_cap when it is a cap, or nil without a positive hourly
// amount. Every published cloud price is per hour, and none of the providers whose amounts come through here (Vultr,
// Linode, DigitalOcean's pricing pages) documents how many hours its month has, so a monthly amount alone is dropped
// rather than converted by a guessed month. It fails with parse_error on an amount that is not a decimal.
func OnDemandPrice(hourly string, monthly string, currency string) (*model.Price, error) {
	h, hErr := positive(hourly)
	m, mErr := positive(monthly)

	switch {
	case hErr != nil || mErr != nil:
		return nil, Fail(ClassParse)
	case h != "":
		p := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: h}

		if m != "" && IsMonthlyCap(h, m) {
			p.MonthlyCap = m
		}

		return p, nil
	}

	return nil, nil
}

// IsMonthlyCap reports whether a positive monthly amount is below capHours charges of a positive hourly amount, so that it
// caps the month's bill rather than estimating it. Both are normalized decimals.
func IsMonthlyCap(hourly string, monthly string) bool {
	h, hErr := decimal.Parse(hourly)
	m, mErr := decimal.Parse(monthly)

	return hErr == nil && mErr == nil && h.Sign() > 0 && m.Sign() > 0 && m.Cmp(new(big.Rat).Mul(h, big.NewRat(capHours, 1))) < 0
}

// positive normalizes s and returns "" for an empty, zero or negative amount.
func positive(s string) (string, error) {
	if s == "" {
		return "", nil
	}

	n, nErr := decimal.Normalize(s)

	if nErr != nil {
		return "", nErr
	}

	if !decimal.Positive(n) {
		return "", nil
	}

	return n, nil
}
