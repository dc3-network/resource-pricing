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

package digitalocean

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

// wantComponent builds an expected component record from the catalog, priced the same in every region.
func wantComponent(region string, sku string, qualifier string, part model.Component, pr *model.Price, attrs map[string]string) *model.CloudOffer {
	attrs[attrPriceSource], attrs[collector.AttrPriceScope] = fromCatalog, collector.Global

	return &model.CloudOffer{
		Id:        "digitalocean:" + region + ":" + sku + ":on_demand:" + qualifier,
		Provider:  "digitalocean",
		Region:    region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     attrs,
		Source:    ID,
	}
}

// TestComponentFixtures checks the add-on records of the recorded catalog and availability page: each add-on in all 16
// regions, which offer both Droplets and Standard Volumes.
func TestComponentFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	byID, regions := map[string]*model.CloudOffer{}, map[model.Component][]string{}

	for _, o := range res.Offers {
		byID[o.GetId()] = o

		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			regions[o.GetComponent()] = append(regions[o.GetComponent()], o.GetRegion())
		}
	}

	for _, part := range []model.Component{model.Component_COMPONENT_STORAGE_GIB, model.Component_COMPONENT_EGRESS_GIB, model.Component_COMPONENT_IPV4} {
		if got := slices.Sorted(slices.Values(regions[part])); !slices.Equal(got, recordedRegions) {
			t.Errorf("%v in %v", part, got)
		}
	}

	hourly := func(amount string, monthlyCap string) *model.Price {
		return &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: amount, MonthlyCap: monthlyCap}
	}

	cases := []*model.CloudOffer{
		// per GiB-hour as the catalog states it, its monthly cap per GiB
		wantComponent("nyc1", "standard-volumes", "storage_gib", model.Component_COMPONENT_STORAGE_GIB, hourly("0.00015", "0.1"), map[string]string{"storage_type": "block", "catalog_sku": "1-SP-BLOCK-VOLUM"}),
		// per GiB beyond the pooled allowance, in a region that offers v5 Droplets only
		wantComponent("mem1", "bandwidth", "egress_gib", model.Component_COMPONENT_EGRESS_GIB, &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_GIB, Currency: "USD", Amount: "0.01"}, map[string]string{"free_allowance": freeAllowance, "catalog_sku": "1-DR-DROPL-BANDW"}),
		// per hour, capped at 5 a month, charged only while unassigned
		wantComponent("ams3", "reserved-ipv4", "ipv4", model.Component_COMPONENT_IPV4, hourly("0.00744", "5"), map[string]string{"charged_when": unassigned, "catalog_sku": "1-NW-0FLIP-00RES"}),
	}

	for _, c := range cases {
		if o := byID[c.GetId()]; !proto.Equal(o, c) {
			t.Errorf("%s: got %v", c.GetId(), o)
		}
	}
}

// recordedAddOns returns the recorded add-on groups of the catalog.
func recordedAddOns(t *testing.T) *addOns {
	t.Helper()

	in, fErr := (&Collector{client: collector.NewReplayClient(fixtures)}).fetchAddOns(context.Background())

	if fErr != nil {
		t.Fatal(fErr)
	}

	return in
}

// TestComponentsFormatChecks fails with format_changed when an add-on group does not hold one SKU priced in its unit and
// in USD, or too few regions offer volumes or Droplets, and with parse_error on a rate that is not a decimal. Each case
// breaks one check only.
func TestComponentsFormatChecks(t *testing.T) {
	regions := recordedRegions

	if out, bErr := components(recordedAddOns(t), regions, regions); bErr != nil || len(out) != 3*len(regions) {
		t.Fatalf("baseline: %d %v", len(out), bErr)
	}

	cases := map[string]func(in *addOns){
		"second volume SKU":      func(in *addOns) { in.volumes = append(in.volumes, in.volumes[0]) },
		"no transfer SKU":        func(in *addOns) { in.bandwidth = nil },
		"reserved IPs elsewhere": func(in *addOns) { in.reserved[0].Group.ID = "networking" },
		"volume per GiB-month":   func(in *addOns) { in.volumes[0].Prices[0].Unit = "GIB_PER_MONTH" },
		"transfer in EUR":        func(in *addOns) { in.bandwidth[0].Prices[0].Currency = "EUR" },
		"two reserved prices":    func(in *addOns) { in.reserved[0].Prices = append(in.reserved[0].Prices, in.reserved[0].Prices[0]) },
	}

	for name, breakIt := range cases {
		in := recordedAddOns(t)
		breakIt(in)

		if _, err := components(in, regions, regions); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	few := regions[:minRegions-1]

	if _, err := components(recordedAddOns(t), few, regions); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("few volume regions: %v", err)
	}

	if _, err := components(recordedAddOns(t), regions, few); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("few Droplet regions: %v", err)
	}

	bad := recordedAddOns(t)
	bad.bandwidth[0].Prices[0].Rate = "1/100"

	if _, err := components(bad, regions, regions); err == nil || err.Error() != collector.ClassParse {
		t.Errorf("bad rate: %v", err)
	}

	// A free add-on has no record.
	free := recordedAddOns(t)
	free.reserved[0].Prices[0].Rate, free.reserved[0].Prices[0].MonthlyCap = "0", "0.00"

	if out, fErr := components(free, regions, regions); fErr != nil || len(out) != 2*len(regions) {
		t.Errorf("free reserved IPs: %d %v", len(out), fErr)
	}
}

// productTable is a table titled Product with a Standard Volumes row offered in every region but NYC1, and a row whose
// notes parse rejects.
func productTable(t *testing.T) table {
	dropletRows, _ := recordedTables(t)
	p := table{header: append([]string{"Product"}, dropletRows.header[1:]...)}
	standard, preview := []string{volumesRow, ""}, []string{"High Performance Volumes", ""}

	for _, h := range p.header[2:] {
		standard, preview = append(standard, h+": Available"), append(preview, h+": Available: Private preview")
	}

	p.rows = [][]string{preview, standard}

	return p
}

func TestVolumeRegions(t *testing.T) {
	dropletRows, gpuRows := recordedTables(t)
	bareMetal := table{header: []string{"Product", "NYC1"}, rows: [][]string{{"Bare Metal GPUs", "NYC1: Available"}}}
	got, vErr := volumeRegions(availabilityPage(dropletRows, bareMetal, productTable(t)))

	if vErr != nil || len(got) != len(dropletRows.header)-2 || slices.Contains(got, "nyc1") || got[0] != "nyc2" {
		t.Fatalf("regions %v %v", got, vErr)
	}

	noted := productTable(t)
	noted.rows[1][2] = "NYC2: Limited availability: Only in the console."
	pages := map[string][]byte{
		"no volumes row":  availabilityPage(dropletRows, gpuRows),
		"unknown note":    availabilityPage(noted),
		"region not code": availabilityPage(table{header: []string{"Product", "New York"}, rows: [][]string{{volumesRow, "New York: Available"}}}),
	}

	for name, page := range pages {
		if _, err := volumeRegions(page); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOffered(t *testing.T) {
	a := &availability{regions: []string{"nyc1", "nyc2", "sfo2", "mem1"}, rows: map[string]map[string]string{"Basic": {"nyc1": "", "sfo2": ""}, "v5": {"mem1": "", "nyc1": ""}}}

	if got := a.offered(); !slices.Equal(got, []string{"nyc1", "sfo2", "mem1"}) {
		t.Fatalf("got %v", got)
	}
}

// TestTrimFixtureKeepsVolumesRow keeps the table with the Standard Volumes row, without its other rows.
func TestTrimFixtureKeepsVolumesRow(t *testing.T) {
	dropletRows, gpuRows := recordedTables(t)
	req, _ := http.NewRequest(http.MethodGet, availabilityURL, nil)
	trimmed, tErr := (&Collector{}).TrimFixture(req, availabilityPage(dropletRows, gpuRows, productTable(t)))

	if tErr != nil || strings.Contains(string(trimmed), "High Performance") || !strings.Contains(string(trimmed), volumesRow) {
		t.Fatalf("trimmed: %s %v", trimmed, tErr)
	}

	if again, aErr := (&Collector{}).TrimFixture(req, trimmed); aErr != nil || string(again) != string(trimmed) {
		t.Fatalf("trimmed again: %v", aErr)
	}

	if got, vErr := volumeRegions(trimmed); vErr != nil || len(got) != len(dropletRows.header)-2 {
		t.Fatalf("regions %v %v", got, vErr)
	}
}
