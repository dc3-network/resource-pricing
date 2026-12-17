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
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

func TestOnDemandPrice(t *testing.T) {
	hour := func(amount string, monthlyCap string) *model.Price {
		return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: amount, MonthlyCap: monthlyCap}
	}
	cases := []struct {
		hourly, monthly string
		want            *model.Price
	}{
		// 5 is 667 hours of 0.0075: a cap
		{"0.0075", "5", hour("0.0075", "5")},
		// 7.5 is 750 hours of 0.01, more than any month: an estimate, not a cap
		{"0.01", "7.5", hour("0.01", "")},
		// exactly 744 hours caps nothing either, nor a 31-day estimate rounded down to the cent (743.97 hours)
		{"1", "744", hour("1", "")},
		{"0.07628", "56.75", hour("0.07628", "")},
		// a four-week cap
		{"0.00893", "6", hour("0.00893", "6")},
		{"1.50", "", hour("1.5", "")},
		{"0", "20.0", &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_MONTH, Currency: "USD", Amount: "20"}},
		// a zero monthly price is no cap
		{"0.5", "0", hour("0.5", "")},
		{"0", "0", nil},
		{"0.0", "", nil},
		{"", "", nil},
	}

	for _, c := range cases {
		got, gErr := OnDemandPrice(c.hourly, c.monthly, "USD")

		if gErr != nil || !proto.Equal(got, c.want) {
			t.Errorf("%q, %q: got %v, %v", c.hourly, c.monthly, got, gErr)
		}
	}

	if _, gErr := OnDemandPrice("1/2", "", "USD"); gErr == nil || gErr.Error() != ClassParse {
		t.Fatalf("bad amount: %v", gErr)
	}
}
