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

package linode

import (
	"context"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// TestCollectFixtures parses the recorded API responses in testdata/linode without touching the network.
func TestCollectFixtures(t *testing.T) {
	client := collector.NewReplayClient("../../../testdata/linode")
	res, cErr := New(client).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID := map[string]*model.CloudOffer{}

	for _, o := range res.Offers {
		if byID[o.GetId()] != nil {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		byID[o.GetId()] = o
	}

	if len(byID) < 1000 {
		t.Fatalf("only %d offers", len(byID))
	}

	cases := []struct {
		id, amount, monthlyCap string
		class                  model.ResourceClass
	}{
		// base price
		{"linode:us-east:g6-nanode-1:on_demand", "0.0075", "5", model.ResourceClass_RESOURCE_CLASS_VM},
		// region_prices override
		{"linode:id-cgk:g6-nanode-1:on_demand", "0.009", "6", model.ResourceClass_RESOURCE_CLASS_VM},
		// no monthly price: no cap
		{"linode:us-ord:g8-dedicated-4-2:on_demand", "0.07", "", model.ResourceClass_RESOURCE_CLASS_VM},
		{"linode:us-ord:g2-gpu-rtx4000a1-s:on_demand", "0.52", "", model.ResourceClass_RESOURCE_CLASS_GPU},
	}

	for _, c := range cases {
		o := byID[c.id]

		if o == nil {
			t.Errorf("missing %s", c.id)

			continue
		}

		p := o.GetPrice()

		if p.GetAmount() != c.amount || p.GetMonthlyCap() != c.monthlyCap || o.GetClass() != c.class || p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || p.GetCurrency() != "USD" {
			t.Errorf("%s: got %v", c.id, o)
		}
	}

	gpu := byID["linode:us-ord:g2-gpu-rtx4000a1-s:on_demand"].GetResources().GetGpu()

	if gpu.GetModel() != "RTX 4000 Ada" || gpu.GetCount() != 1 || gpu.GetVramGb() != 20 {
		t.Errorf("gpu: got %v", gpu)
	}

	// The API states memory 4096 and disk 81920 in MB, taken literally.
	if r := byID["linode:us-east:g6-standard-2:on_demand"].GetResources(); r.GetMemoryGib() != 3.814697265625 || r.GetStorageGb() != 81.92 {
		t.Errorf("g6-standard-2 resources: got %v", r)
	}

	// Plans Linode lists as unavailable everywhere (legacy RTX6000) produce no records.
	for id := range byID {
		if o := byID[id]; o.GetSku() == "g1-gpu-rtx6000-1" {
			t.Errorf("unavailable plan emitted: %s", id)
		}
	}
}

// TestHTTPErrorClass fails with a publishable class when an endpoint is missing.
func TestHTTPErrorClass(t *testing.T) {
	client := collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}}), collector.WithBackoff(time.Millisecond))
	_, cErr := New(client).Collect(context.Background())

	if e, ok := cErr.(*collector.Error); !ok || e.Error() != "http_status 404" {
		t.Fatalf("got %v", cErr)
	}
}
