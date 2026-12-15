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

package azure

import (
	"context"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient("../../../testdata/azure")).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}

	for _, o := range res.Offers {
		byID[o.GetId()] = o
	}

	// The recorded pages hold 5,000 rows; three are unpriced.
	if len(byID) != 4997 || len(res.Offers) != len(byID) {
		t.Fatalf("%d offers, %d distinct", len(res.Offers), len(byID))
	}

	cases := []struct {
		id, amount string
		class      model.ResourceClass
	}{
		{"azure:westus3:Standard_ND96isr_H100_v5:on_demand", "98.32", model.ResourceClass_RESOURCE_CLASS_GPU},
		// a non-primary meter region
		{"azure:francecentral:Standard_E32-16ads_v6:on_demand", "2.726", model.ResourceClass_RESOURCE_CLASS_VM},
		// a zero-priced row is dropped
		{"azure:germanywestcentral:Standard_M128bs_2_v4:on_demand", "", model.ResourceClass_RESOURCE_CLASS_VM},
	}

	for _, c := range cases {
		o := byID[c.id]

		if c.amount == "" {
			if o != nil {
				t.Errorf("unpriced row emitted: %s", c.id)
			}

			continue
		}

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || o.GetClass() != c.class || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" || p.GetModel() != model.PricingModel_PRICING_MODEL_ON_DEMAND || o.GetAttrs()["product"] == "" {
			t.Errorf("%s: got %v", c.id, o)
		}
	}
}

func TestHTTPErrorClass(t *testing.T) {
	_, cErr := New(collector.NewReplayClient(t.TempDir())).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
