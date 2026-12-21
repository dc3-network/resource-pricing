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

package gcp

import (
	"maps"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// jspbTiers builds a tiered price cell as observed (see components.go), from bounds and price pairs.
func jspbTiers(tiers ...[2]string) any {
	list := make([]any, len(tiers))

	for i, t := range tiers {
		list[i] = []any{[]any{nil, []any{nil, t[0]}}, []any{nil, []any{nil, t[1]}}}
	}

	return []any{1, 1, nil, nil, 1, nil, []any{list}}
}

// jspbPriceView is a view of a two-column price table whose price cells are given as built (jspbCell or jspbTiers).
func jspbPriceView(label string, view int, rows ...[2]any) any {
	body := make([]any, len(rows))

	for i, r := range rows {
		body[i] = []any{[]any{jspbCell("<p>" + r[0].(string) + "</p>"), r[1]}}
	}

	return []any{[]any{jspbRow("<p>Type</p>", "<p>Price (USD)</p>")}, body, label, []any{view}}
}

// jspbNotedTable is a table whose notes hold note, as the network page's do.
func jspbNotedTable(title any, note string, views ...any) any {
	return []any{[]any{1, 2}, []any{"Iowa (us-central1)"}, []any{[]any{nil, nil, nil, nil, nil, nil, nil, nil, []any{nil, []any{nil, note}}}}, views, []any{3, 2}, nil, nil, title}
}

func TestParseComponents(t *testing.T) {
	freeNote := "<h4>Standard Tier pricing</h4><p>Ingress is free.</p><p>Free Tier</p><ul><li>First 200 GiB per month free (per account, across all regions)</li></ul>"
	ipv4Note := "<p>Free Tier</p><ul><li>Free for one hour per month per account.</li></ul>"
	disks := jspbNotedTable(diskTable, "",
		jspbPriceView("Iowa (us-central1)", 3,
			[2]any{"Standard provisioned space", jspbTiers([2]string{"0 gibibyte month to 30 gibibyte month", "$0.00 (Free) / 1 gibibyte hour, per 1 month / account"}, [2]string{"30 gibibyte month and above", "$0.000054795 / 1 gibibyte hour, per 1 month / account"})},
			[2]any{"SSD provisioned space", jspbCell("$0.000232877 / 1 gibibyte hour")},
			[2]any{"Regional balanced provisioned space", jspbCell("$0.000273973 / 1 gibibyte hour")},
			[2]any{"Hyperdisk Balanced High Availability provisioned space", jspbCell("$0.000219178 / 1 gibibyte hour")},
			// IOPS, storage pools and a type not sold in the region are not read
			[2]any{"Extreme provisioned IOPS", jspbCell("$0.000089041 / 1 hour")},
			[2]any{"Hyperdisk Storage Pool Balanced provisioned space advanced", jspbCell("$0.000191781 / 1 gibibyte hour")},
			[2]any{"Hyperdisk ML provisioned space", jspbCell("<p>N/A</p>")},
		),
		// the monthly view is not read
		jspbPriceView("Iowa (us-central1)", 2, [2]any{"SSD provisioned space", jspbCell("$0.17 / 1 gibibyte month")}),
	)
	// a "provisioned space" row of another table, such as Local SSD, is not a disk type
	localSSD := jspbNotedTable("local-ssd", "", jspbPriceView("Iowa (us-central1)", 3, [2]any{"Local SSD provisioned space", jspbCell("$0.000109589 / 1 gibibyte hour")}))
	premium := jspbNotedTable("internet-egress", "",
		jspbPriceView("Belgium (europe-west1)", 1,
			[2]any{"Network (data transfer out) TO North America (per GiB in USD)", jspbTiers([2]string{"0 gibibyte to 1 gibibyte", "$0.00 (Free) / 1 gibibyte, per 1 month / account"}, [2]string{"1 gibibyte to 1,024 gibibyte", "$0.12 / 1 gibibyte, per 1 month / account"}, [2]string{"10,240 gibibyte and above", "$0.08 / 1 gibibyte, per 1 month / account"})},
			[2]any{"Network (data transfer out) TO China destinations (excluding Hong Kong) (per GiB in USD)", jspbTiers([2]string{"0 gibibyte to 1,024 gibibyte", "$0.23 / 1 gibibyte, per 1 month / account"})},
			[2]any{"Network (data transfer in)", jspbCell("<p>Free</p>")},
		),
	)
	standardTier := jspbNotedTable(nil, freeNote, jspbPriceView("Iowa (us-central1)", 1, [2]any{"Standard Tier Price", jspbTiers([2]string{"200 gibibyte to 10,240 gibibyte", "$0.085 / 1 gibibyte, per 1 month / account"}, [2]string{"153,600 gibibyte and above", "$0.045 / 1 gibibyte, per 1 month / account"})}))
	ipv4 := jspbNotedTable(nil, ipv4Note, jspbPriceView("global", 3,
		[2]any{"Static and ephemeral IP addresses in use on <b>standard VM instances</b>", jspbCell("$0.005 / 1 hour, per 1 month / account")},
		[2]any{"Static and ephemeral IP addresses in use on <b>preemptible and Spot VM instances</b>", jspbCell("$0.0025 / 1 hour")},
	))
	// an unused static address is priced per region and not read
	unused := jspbNotedTable(nil, "", jspbPriceView("Iowa (us-central1)", 3, [2]any{"Static IP address (assigned but unused)", jspbCell("$0.011 / 1 hour, per 1 month / account")}))

	parts, pErr := parseComponents(pageHTML("Iowa (us-central1)", nil, disks, localSSD, premium, standardTier, ipv4, unused))

	if pErr != nil {
		t.Fatal(pErr)
	}

	got := map[string]part{}

	for _, p := range parts {
		got[p.region+":"+p.sku+":"+p.qualifier] = p
	}

	storage, egress := model.Component_COMPONENT_STORAGE_GIB, model.Component_COMPONENT_EGRESS_GIB
	block := map[string]string{"storage_type": "block"}
	na := map[string]string{"network_tier": "premium", "destination": "North America", "free_allowance": "0 gibibyte to 1 gibibyte, per 1 month / account"}
	cn := map[string]string{"network_tier": "premium", "destination": "China destinations (excluding Hong Kong)"}
	std := map[string]string{"network_tier": "standard", "free_allowance": "First 200 GiB per month free (per account, across all regions)"}
	with := func(base map[string]string, kv ...string) map[string]string {
		out := maps.Clone(base)

		for i := 0; i < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}

		return out
	}
	want := map[string]part{
		"us-central1:pd-standard:storage_gib":                          {region: "us-central1", component: storage, sku: "pd-standard", qualifier: "storage_gib", amount: "0.000054795", attrs: with(block, "free_allowance", "0 gibibyte month to 30 gibibyte month, per 1 month / account")},
		"us-central1:pd-ssd:storage_gib":                               {region: "us-central1", component: storage, sku: "pd-ssd", qualifier: "storage_gib", amount: "0.000232877", attrs: block},
		"us-central1:regional-pd-balanced:storage_gib":                 {region: "us-central1", component: storage, sku: "regional-pd-balanced", qualifier: "storage_gib", amount: "0.000273973", attrs: block},
		"us-central1:hyperdisk-balanced-high-availability:storage_gib": {region: "us-central1", component: storage, sku: "hyperdisk-balanced-high-availability", qualifier: "storage_gib", amount: "0.000219178", attrs: block},
		// the free tier is the allowance; each paid tier is a record
		"europe-west1:internet-premium-north-america:egress_gib.from-1gib":                          {region: "europe-west1", component: egress, sku: "internet-premium-north-america", qualifier: "egress_gib.from-1gib", amount: "0.12", attrs: with(na, "tier_from_gib", "1", "tier_to_gib", "1024")},
		"europe-west1:internet-premium-north-america:egress_gib.from-10240gib":                      {region: "europe-west1", component: egress, sku: "internet-premium-north-america", qualifier: "egress_gib.from-10240gib", amount: "0.08", attrs: with(na, "tier_from_gib", "10240")},
		"europe-west1:internet-premium-china-destinations-excluding-hong-kong:egress_gib.from-0gib": {region: "europe-west1", component: egress, sku: "internet-premium-china-destinations-excluding-hong-kong", qualifier: "egress_gib.from-0gib", amount: "0.23", attrs: with(cn, "tier_from_gib", "0", "tier_to_gib", "1024")},
		// the Standard Tier's allowance is stated in its note alone
		"us-central1:internet-standard:egress_gib.from-200gib":    {region: "us-central1", component: egress, sku: "internet-standard", qualifier: "egress_gib.from-200gib", amount: "0.085", attrs: with(std, "tier_from_gib", "200", "tier_to_gib", "10240")},
		"us-central1:internet-standard:egress_gib.from-153600gib": {region: "us-central1", component: egress, sku: "internet-standard", qualifier: "egress_gib.from-153600gib", amount: "0.045", attrs: with(std, "tier_from_gib", "153600")},
		"global:external-ip:ipv4":                                 {region: collector.Global, component: model.Component_COMPONENT_IPV4, sku: "external-ip", qualifier: "ipv4", amount: "0.005", attrs: map[string]string{"free_allowance": "Free for one hour per month per account."}},
	}

	if len(got) != len(want) || len(parts) != len(want) {
		t.Errorf("got %d parts: %+v", len(parts), got)
	}

	for k, w := range want {
		g, ok := got[k]

		if !ok || g.region != w.region || g.component != w.component || g.sku != w.sku || g.qualifier != w.qualifier || g.amount != w.amount || !maps.Equal(g.attrs, w.attrs) {
			t.Errorf("%s: got %+v", k, g)
		}
	}
}

// TestParseComponentsFormatChecks changes one cell at a time so that it is no longer read as intended.
func TestParseComponentsFormatChecks(t *testing.T) {
	disk := func(cell any) any {
		return jspbNotedTable(diskTable, "", jspbPriceView("Iowa (us-central1)", 3, [2]any{"SSD provisioned space", cell}))
	}
	egress := func(cell any) any {
		return jspbNotedTable(nil, "", jspbPriceView("Iowa (us-central1)", 1, [2]any{"Standard Tier Price", cell}))
	}
	ipv4 := func(cell any) any {
		return jspbNotedTable(nil, "", jspbPriceView("global", 3, [2]any{"Static and ephemeral IP addresses in use on standard VM instances", cell}))
	}
	cases := map[string]any{
		"price not read":             disk(jspbCell("$0.17 per GiB")),
		"disk priced per month":      disk(jspbCell("$0.17 / 1 gibibyte month")),
		"disk with two paid tiers":   disk(jspbTiers([2]string{"0 gibibyte month to 30 gibibyte month", "$0.01 / 1 gibibyte hour"}, [2]string{"30 gibibyte month and above", "$0.02 / 1 gibibyte hour"})),
		"egress priced per gigabyte": egress(jspbTiers([2]string{"200 gibibyte and above", "$0.085 / 1 gigabyte"})),
		"egress priced per hour":     egress(jspbCell("$0.085 / 1 hour")),
		"tier bounds not read":       egress(jspbTiers([2]string{"200 GiB to 10 TiB", "$0.085 / 1 gibibyte"})),
		"tier without bounds":        egress(jspbTiers([2]string{"", "$0.085 / 1 gibibyte"})),
		"egress tiers per month":     egress(jspbTiers([2]string{"200 gibibyte month and above", "$0.085 / 1 gibibyte"})),
		"IPv4 per GiB":               ipv4(jspbCell("$0.005 / 1 gibibyte hour")),
		"IPv4 free":                  ipv4(jspbCell("$0.00 (Free) / 1 hour")),
		"IPv4 with two paid tiers":   ipv4(jspbTiers([2]string{"0 gibibyte to 1 gibibyte", "$0.005 / 1 hour"}, [2]string{"1 gibibyte and above", "$0.004 / 1 hour"})),
	}

	for name, table := range cases {
		if _, pErr := parseComponents(pageHTML("Iowa (us-central1)", nil, table)); pErr == nil || pErr.Error() != collector.ClassFormat {
			t.Errorf("%s: got %v", name, pErr)
		}
	}
}

func TestDiskType(t *testing.T) {
	cases := map[string]string{"Standard": "pd-standard", "SSD": "pd-ssd", "Balanced": "pd-balanced", "Extreme": "pd-extreme", "Regional standard": "regional-pd-standard", "Regional SSD": "regional-pd-ssd", "Hyperdisk Extreme": "hyperdisk-extreme", "Hyperdisk Balanced High Availability": "hyperdisk-balanced-high-availability", "Hyperdisk ML": "hyperdisk-ml"}

	for in, want := range cases {
		if got := diskType(in); got != want {
			t.Errorf("diskType(%q) = %q; want %q", in, got, want)
		}
	}
}

// TestAddComponents publishes a global price in every region with machine types and drops prices of other regions.
func TestAddComponents(t *testing.T) {
	ds := newDataset()
	ds.regions["us-central1"], ds.regions["europe-west1"] = true, true
	parts := []part{
		{region: collector.Global, component: model.Component_COMPONENT_IPV4, sku: "external-ip", qualifier: "ipv4", amount: "0.005", attrs: map[string]string{}},
		{region: "us-central1", component: model.Component_COMPONENT_EGRESS_GIB, sku: "internet-standard", qualifier: "egress_gib.from-200gib", amount: "0.085", attrs: map[string]string{}},
		{region: "asia-southeast4", component: model.Component_COMPONENT_STORAGE_GIB, sku: "pd-ssd", qualifier: "storage_gib", amount: "0.0002", attrs: map[string]string{}},
	}

	if err := ds.addComponents(parts); err != nil {
		t.Fatal(err)
	}

	ip := ds.offers["gcp:europe-west1:external-ip:on_demand:ipv4"]
	tier := ds.offers["gcp:us-central1:internet-standard:on_demand:egress_gib.from-200gib"]

	if len(ds.offers) != 3 || ds.ipv4 != 2 || ds.egress != 1 || ds.storage != 0 || ip.GetAttrs()[collector.AttrPriceScope] != collector.Global || ip.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || tier.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_GIB || tier.GetKind() != model.OfferKind_OFFER_KIND_COMPONENT {
		t.Fatalf("got %v", ds.offers)
	}

	changed := parts[1]
	changed.amount = "0.09"

	if err := ds.addComponents([]part{changed}); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("conflicting price: %v", err)
	}
}
