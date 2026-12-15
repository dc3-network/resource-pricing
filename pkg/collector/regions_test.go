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
	"slices"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/model"
)

func offerIn(region string, sku string) *model.CloudOffer {
	return &model.CloudOffer{Id: "acme:" + region + ":" + sku + ":on_demand", Provider: "acme", Region: region, Sku: sku, Attrs: map[string]string{"k": "v"}}
}

func TestExpandGlobal(t *testing.T) {
	// "small" is priced only globally; "big" is priced globally and in r1, so its global row is dropped.
	global := offerIn(Global, "small")
	in := []*model.CloudOffer{global, offerIn(Global, "big"), offerIn("r1", "big"), {Id: "acme:global:bare:on_demand", Provider: "acme", Region: Global, Sku: "bare"}}
	out := ExpandGlobal(in, []string{"r1", "r2"})

	var ids []string

	for _, o := range out {
		ids = append(ids, o.GetId())

		if o.GetRegion() == Global {
			t.Errorf("global offer published: %s", o.GetId())
		}
	}

	want := []string{"acme:r1:big:on_demand", "acme:r1:small:on_demand", "acme:r2:small:on_demand", "acme:r1:bare:on_demand", "acme:r2:bare:on_demand"}

	if slices.Sort(ids); !slices.Equal(ids, slices.Sorted(slices.Values(want))) {
		t.Fatalf("ids %v", ids)
	}

	for _, o := range out {
		if o.GetSku() != "big" && (o.GetAttrs()[AttrPriceScope] != Global || (o.GetSku() == "small" && o.GetAttrs()["k"] != "v")) {
			t.Errorf("attrs of %s: %v", o.GetId(), o.GetAttrs())
		}
	}

	if global.GetRegion() != Global || global.GetAttrs()[AttrPriceScope] != "" {
		t.Fatal("the input offer was modified")
	}
}
