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
	"google.golang.org/protobuf/proto"
)

func TestCollectFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient("../../../testdata/azure")).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}
	instances := 0

	for _, o := range res.Offers {
		byID[o.GetId()] = o

		if o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE {
			instances++
		}
	}

	// The recorded pages hold 5,000 rows: three are unpriced and 162 are sizes without specs. The rest are components (see
	// TestCollectComponentFixtures).
	if instances != 4835 || len(res.Offers) != len(byID) {
		t.Fatalf("%d instances, %d offers, %d distinct", instances, len(res.Offers), len(byID))
	}

	cases := []struct {
		id, amount string
		class      model.ResourceClass
		resources  *model.Resources
	}{
		{"azure:westus3:Standard_ND96isr_H100_v5:on_demand", "98.32", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 96, MemoryGib: 1900, Gpu: &model.Gpu{Model: "H100", Count: 8, VramGb: 80}}},
		// a partition of a GPU
		{"azure:eastus:Standard_NV6ads_A10_v5:on_demand", "0.454", model.ResourceClass_RESOURCE_CLASS_GPU, &model.Resources{Vcpu: 6, MemoryGib: 55, Gpu: &model.Gpu{Model: "A10", Fraction: 1.0 / 6, VramGb: 4}}},
		// a constrained-vCPU size of Standard_E32ads_v6, in a non-primary meter region; its page states "Memory (GB)": 256 GB
		{"azure:francecentral:Standard_E32-16ads_v6:on_demand", "2.726", model.ResourceClass_RESOURCE_CLASS_VM, &model.Resources{Vcpu: 16, MemoryGib: 238.4185791015625}},
		// a zero-priced row is dropped
		{"azure:germanywestcentral:Standard_M128bs_2_v4:on_demand", "", model.ResourceClass_RESOURCE_CLASS_VM, nil},
		// a size Microsoft does not document is dropped
		{"azure:northcentralus:Standard_ND96is_MI300X_v5:on_demand", "", model.ResourceClass_RESOURCE_CLASS_GPU, nil},
	}

	for _, c := range cases {
		o := byID[c.id]

		if c.amount == "" {
			if o != nil {
				t.Errorf("emitted: %s", c.id)
			}

			continue
		}

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || o.GetClass() != c.class || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" || !proto.Equal(o.GetResources(), c.resources) {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	for _, o := range res.Offers {
		if o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE && (o.GetResources().GetVcpu() <= 0 || o.GetResources().GetMemoryGib() <= 0) {
			t.Fatalf("offer without resources: %v", o)
		}
	}
}

func TestHTTPErrorClass(t *testing.T) {
	_, cErr := New(collector.NewReplayClient(t.TempDir())).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
