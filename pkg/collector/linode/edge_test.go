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
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func num(s string) *json.Number {
	n := json.Number(s)

	return &n
}

func TestToPrice(t *testing.T) {
	hourlyOnly, _ := toPrice(price{Hourly: num("1.50")})
	monthlyOnly, monthlyErr := toPrice(price{Monthly: num("20.0")})
	none, noneErr := toPrice(price{})
	_, badErr := toPrice(price{Hourly: num("1/2")})

	switch {
	case hourlyOnly.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || hourlyOnly.GetAmount() != "1.5" || hourlyOnly.GetMonthlyCap() != "":
		t.Fatalf("hourly only: %v", hourlyOnly)
	case monthlyOnly != nil || monthlyErr != nil:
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

	if g := base.GetResources().GetGpu(); g.GetModel() != "Quadro RTX 6000" || g.GetCount() != 2 || g.GetVramGb() != 24 || base.GetClass() != model.ResourceClass_RESOURCE_CLASS_GPU || base.GetResources().GetMemoryGib() != 61.03515625 {
		t.Fatalf("gpu: %v", base)
	}

	// The API states memory and disk in MB, taken literally: 65,536 MB is 61.03515625 GiB and 1,310,720 MB is 1,310.72 GB.
	if got := base.GetResources().GetStorageGb(); got != 1310.72 {
		t.Errorf("storage_gb = %v", got)
	}

	free, _ := offer(linodeType{ID: "x", Price: price{}}, "us-east")

	if free != nil {
		t.Fatal("a plan without a price produced a record")
	}
}

func TestOfferGPUModel(t *testing.T) {
	ada, _ := offer(linodeType{ID: "g2-gpu-rtx4000a2-s", Label: "RTX4000 Ada x2 Small", Price: price{Hourly: num("1.04")}, Memory: 32768, VCPUs: 8, GPUs: 2}, "us-ord")

	if g := ada.GetResources().GetGpu(); g.GetModel() != "RTX 4000 Ada" || g.GetCount() != 2 || g.GetVramGb() != 20 {
		t.Fatalf("ada: %v", ada)
	}

	// A GPU plan whose label names no GPU gpuModel recognizes is left out rather than published without a model.
	if o, oErr := offer(linodeType{ID: "g3-gpu-x", Label: "Blackwell x1", Price: price{Hourly: num("2")}, Memory: 1024, VCPUs: 1, GPUs: 1}, "us-ord"); o != nil || oErr != nil {
		t.Fatalf("unrecognized GPU: %v %v", o, oErr)
	}
}

// fakeListing returns n priced plans and gpus GPU plans labelled label, each available in regions regions, plan by plan.
func fakeListing(n, gpus, regions int, label string) ([]linodeType, []availability) {
	var types []linodeType
	var avail []availability

	for i := range n + gpus {
		lt := linodeType{ID: "p" + strconv.Itoa(i), Price: price{Hourly: num("0.01")}, Memory: 1024, VCPUs: 1}

		if i >= n {
			lt.Label, lt.GPUs = label, 1
		}

		types = append(types, lt)

		for r := range regions {
			avail = append(avail, availability{Region: "r" + strconv.Itoa(r), Plan: lt.ID, Available: true})
		}
	}

	return types, avail
}

// withUnknown returns avail plus n available rows naming a plan the types listing does not have.
func withUnknown(avail []availability, n int) []availability {
	out := append([]availability(nil), avail...)

	for range n {
		out = append(out, availability{Region: "r0", Plan: "gone", Available: true})
	}

	return out
}

// TestOffersFormatChecks fails with format_changed when the listing is implausibly small or does not match the plan types.
// Each case breaks one check only.
func TestOffersFormatChecks(t *testing.T) {
	types, avail := fakeListing(60, 2, 30, "RTX6000 GPU x1")

	if res, bErr := offers(types, avail); bErr != nil || len(res.Offers) != 62*30 {
		t.Fatalf("baseline: %v", bErr)
	}

	// Up to maxUnknownPlans available rows may name a plan types does not list; they produce no records.
	if res, uErr := offers(types, withUnknown(avail, maxUnknownPlans)); uErr != nil || len(res.Offers) != 62*30 {
		t.Fatalf("tolerated unknown plans: %v", uErr)
	}

	// One GPU plan of three with an unrecognized label is left out; the other two resolve.
	mixed, mixedAvail := fakeListing(60, 3, 30, "RTX6000 GPU x1")
	mixed[60].Label = "Blackwell x1"

	if res, mErr := offers(mixed, mixedAvail); mErr != nil || len(res.Offers) != 62*30 {
		t.Fatalf("one unrecognized GPU plan: %v", mErr)
	}

	// Every other plan unavailable: 31 plans in all 30 regions.
	halfAvail := append([]availability(nil), avail...)

	for i := range halfAvail {
		halfAvail[i].Available = (i/30)%2 == 0
	}

	fewRowsTypes, fewRows := fakeListing(45, 0, 30, "")
	fewRegionsTypes, fewRegions := fakeListing(100, 0, 20, "")
	gpuTypes, gpuAvail := fakeListing(60, 2, 30, "Blackwell x1")

	cases := map[string]struct {
		types []linodeType
		avail []availability
	}{
		"too few rows":            {fewRowsTypes, fewRows},
		"too few available":       {types, halfAvail},
		"too few regions":         {fewRegionsTypes, fewRegions},
		"unknown plans":           {types, withUnknown(avail, maxUnknownPlans+1)},
		"GPU labels unrecognized": {gpuTypes, gpuAvail},
	}

	for name, c := range cases {
		if _, err := offers(c.types, c.avail); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestTypesFloor fails with format_changed when /linode/types lists implausibly few plans, before fetching availability
// (which the replay directory lacks, so fetching it would fail with http_status 404).
func TestTypesFloor(t *testing.T) {
	dir := t.TempDir()
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/linode/types?page=1&page_size=500", nil)
	body := `{"data": [{"id": "g6-nanode-1", "price": {"hourly": 0.0075}, "memory": 1024, "vcpus": 1}], "page": 1, "pages": 1, "results": 1}`

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	_, cErr := New(collector.NewReplayClient(dir)).Collect(context.Background())

	if cErr == nil || cErr.Error() != collector.ClassFormat {
		t.Fatalf("got %v", cErr)
	}
}
