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

package vultr

import (
	"context"
	"strconv"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const regionsURL = baseURL + "/regions?per_page=500"

// TestReservedIPFixtures checks the reserved IP records of the recorded regions and FAQ: $3 a month over 728 hours, in each
// of the 33 listed regions.
func TestReservedIPFixtures(t *testing.T) {
	res, cErr := New(collector.NewReplayClient(fixtures)).Collect(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	var ips []*model.CloudOffer

	for _, o := range res.Offers {
		if o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT {
			ips = append(ips, o)
		}
	}

	if len(ips) != 33 {
		t.Fatalf("%d reserved IP records", len(ips))
	}

	want := &model.CloudOffer{
		Id:        "vultr:ams:reserved-ip:on_demand:ipv4",
		Provider:  "vultr",
		Region:    "ams",
		Sku:       "reserved-ip",
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: model.Component_COMPONENT_IPV4,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: "0.004120879121"}},
		Attrs:     map[string]string{"stated_price": "3", "stated_unit": "month", collector.AttrPriceScope: collector.Global},
		Source:    ID,
	}

	if !proto.Equal(ips[0], want) {
		t.Fatalf("got %v", ips[0])
	}
}

// regionIDs returns n region ids.
func regionIDs(n int) []string {
	var out []string

	for i := range n {
		out = append(out, "r"+strconv.Itoa(i))
	}

	return out
}

// TestReservedIPFormatChecks fails with format_changed when the FAQ states no monthly price or two different ones, or too
// few regions are listed.
func TestReservedIPFormatChecks(t *testing.T) {
	answer := "No, reserved IPs are not free and cost $3 per month."
	regions := regionIDs(minRegions)

	if out, oErr := reservedIPOffers([]byte("description: ... and costs $3 per month.\n"+answer), regions); oErr != nil || len(out) != minRegions || out[0].GetPrice().GetAmount() != "0.004120879121" {
		t.Fatalf("baseline: %v %v", out, oErr)
	}

	// A price with cents keeps its stated figure.
	if out, oErr := reservedIPOffers([]byte("They cost $3.50 per month."), regions); oErr != nil || out[0].GetAttrs()["stated_price"] != "3.50" || out[0].GetPrice().GetAmount() != "0.004807692308" {
		t.Fatalf("cents: %v %v", out, oErr)
	}

	cases := map[string]struct {
		faq     string
		regions []string
	}{
		"no price":        {"No, reserved IPs are not free.", regions},
		"per hour":        {"No, reserved IPs are not free and cost $0.004 per hour.", regions},
		"two prices":      {"costs $3 per month. " + answer + " IPv6 ones cost $2 per month.", regions},
		"zero price":      {"They cost $0 per month.", regions},
		"too few regions": {answer, regions[1:]},
	}

	for name, c := range cases {
		if _, err := reservedIPOffers([]byte(c.faq), c.regions); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestRegionsPaging follows the regions listing's cursor.
func TestRegionsPaging(t *testing.T) {
	client := override(t, map[string]string{
		regionsURL:                 `{"regions":[{"id":"ams"}],"meta":{"links":{"next":"abc"}}}`,
		regionsURL + "&cursor=abc": `{"regions":[{"id":"ewr"}],"meta":{"links":{"next":""}}}`,
	})
	got, fErr := fetchRegions(context.Background(), client)

	if fErr != nil || len(got) != 2 || got[0] != "ams" || got[1] != "ewr" {
		t.Fatalf("got %v %v", got, fErr)
	}
}
