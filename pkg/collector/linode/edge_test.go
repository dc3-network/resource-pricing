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
	"encoding/json"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/model"
)

func num(s string) *json.Number {
	n := json.Number(s)

	return &n
}

func TestToPrice(t *testing.T) {
	hourlyOnly, _ := toPrice(price{Hourly: num("1.50")})
	monthlyOnly, _ := toPrice(price{Monthly: num("20.0")})
	none, noneErr := toPrice(price{})
	_, badErr := toPrice(price{Hourly: num("1/2")})

	switch {
	case hourlyOnly.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || hourlyOnly.GetAmount() != "1.5" || hourlyOnly.GetMonthlyCap() != "":
		t.Fatalf("hourly only: %v", hourlyOnly)
	case monthlyOnly.GetUnit() != model.PriceUnit_PRICE_UNIT_MONTH || monthlyOnly.GetAmount() != "20":
		t.Fatalf("monthly only: %v", monthlyOnly)
	case none != nil || noneErr != nil:
		t.Fatalf("no price: %v %v", none, noneErr)
	case badErr == nil || badErr.Error() != "parse_error":
		t.Fatalf("bad amount: %v", badErr)
	}
}

func TestOfferRegionOverrideAndGPU(t *testing.T) {
	typ := linodeType{ID: "g1-gpu-rtx6000-2", Label: "Dedicated 64GB + RTX6000 GPU x2", Class: "gpu", Price: price{Hourly: num("3")}, RegionPrices: []regionPrice{{ID: "br-gru", price: price{Hourly: num("3.6"), Monthly: num("2400")}}}, Memory: 65536, Disk: 1310720, VCPUs: 16, GPUs: 2}
	base, _ := offer(typ, "us-east")
	over, _ := offer(typ, "br-gru")

	if base.GetPrice().GetAmount() != "3" || over.GetPrice().GetAmount() != "3.6" || over.GetPrice().GetMonthlyCap() != "2400" {
		t.Fatalf("override: %v / %v", base, over)
	}

	if g := base.GetResources().GetGpu(); g.GetModel() != "RTX6000" || g.GetCount() != 2 || base.GetClass() != model.ResourceClass_RESOURCE_CLASS_GPU || base.GetResources().GetMemoryGib() != 64 {
		t.Fatalf("gpu: %v", base)
	}

	free, _ := offer(linodeType{ID: "x", Price: price{}}, "us-east")

	if free != nil {
		t.Fatal("a plan without a price produced a record")
	}
}
