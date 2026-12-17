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

// monthHours is the most hours a month has (31 days). A monthly price below that many hourly charges caps the month's bill.
const monthHours = 744

// OnDemandPrice returns the on-demand price of an hourly and a monthly amount as an upstream states them ("" when absent):
// hourly with the monthly amount as monthly_cap when it is a cap, else monthly, else nil when neither is a positive amount.
// It fails with parse_error on an amount that is not a decimal.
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
	case m != "":
		return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_MONTH, Currency: currency, Amount: m}, nil
	}

	return nil, nil
}

// IsMonthlyCap reports whether a positive monthly amount is below monthHours charges of a positive hourly amount, so that it
// caps the month's bill rather than estimating it. Both are normalized decimals.
func IsMonthlyCap(hourly string, monthly string) bool {
	h, hErr := decimal.Parse(hourly)
	m, mErr := decimal.Parse(monthly)

	return hErr == nil && mErr == nil && h.Sign() > 0 && m.Sign() > 0 && m.Cmp(new(big.Rat).Mul(h, big.NewRat(monthHours, 1))) < 0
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
