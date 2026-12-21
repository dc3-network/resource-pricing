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

package aws

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// ladder is a location's four egress tiers as the transfer map states them, us-east-1's prices.
func ladder() map[string]rate {
	return map[string]rate{
		egressKey + "Next 10 TB":          {Price: "0.0900000000", StartingRange: "0", EndingRange: "10240"},
		egressKey + "Next 40 TB":          {Price: "0.0850000000", StartingRange: "10240", EndingRange: "51200"},
		egressKey + "Next 100 TB":         {Price: "0.0700000000", StartingRange: "51200", EndingRange: "153600"},
		egressKey + "Greater than 150 TB": {Price: "0.0500000000", StartingRange: "153600", EndingRange: lastTier},
	}
}

func TestEgressTiers(t *testing.T) {
	tiers, eErr := egress(paris, ladder())

	if eErr != nil || len(tiers) != 4 {
		t.Fatalf("got %v, %v", tiers, eErr)
	}

	first := tiers[0]

	if first.GetId() != "aws:eu-west-3:internet:on_demand:egress_gib.from-0gb" || first.GetPrice().GetAmount() != "0.09663676416" || first.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_GIB || first.GetAttrs()["tier_from_gib"] != "0" || first.GetAttrs()["tier_to_gib"] != "9536.7431640625" || first.GetAttrs()["free_allowance"] != freeAllowance {
		t.Fatalf("first tier: %v", first)
	}

	if _, set := tiers[3].GetAttrs()["tier_to_gib"]; set {
		t.Fatalf("last tier has an end: %v", tiers[3])
	}

	// GovCloud is outside the free allowance
	gov, _ := egress(location{Name: "AWS GovCloud (US)", Code: "us-gov-west-1", Type: "AWS Region"}, ladder())

	if _, set := gov[0].GetAttrs()["free_allowance"]; set {
		t.Fatalf("govcloud: %v", gov[0])
	}

	// a location without egress rows has none; the repeated "New" and "No Wavelength" keys are not read
	if none, nErr := egress(paris, map[string]rate{egressKey + "Next 10 TB New": {Price: "0.09", StartingRange: "0", EndingRange: "10240"}}); none != nil || nErr != nil {
		t.Fatalf("got %v, %v", none, nErr)
	}

	// a free tier is not published
	free := ladder()
	free[egressKey+"Next 10 TB"] = rate{Price: "0.0000000000", StartingRange: "0", EndingRange: "10240"}

	if got, _ := egress(paris, free); len(got) != 3 {
		t.Fatalf("free tier: %v", got)
	}
}

func TestEgressFormatChecks(t *testing.T) {
	edits := map[string]func(m map[string]rate){
		"missing tier": func(m map[string]rate) { delete(m, egressKey+"Next 40 TB") },
		"renamed tier": func(m map[string]rate) {
			m[egressKey+"Next 50 TB"] = m[egressKey+"Next 40 TB"]
			delete(m, egressKey+"Next 40 TB")
		},
		"nonzero start": func(m map[string]rate) {
			r := m[egressKey+"Next 10 TB"]
			r.StartingRange = "1"
			m[egressKey+"Next 10 TB"] = r
		},
		"closed end": func(m map[string]rate) {
			r := m[egressKey+"Greater than 150 TB"]
			r.EndingRange = "512000"
			m[egressKey+"Greater than 150 TB"] = r
		},
		"gap": func(m map[string]rate) {
			r := m[egressKey+"Next 100 TB"]
			r.StartingRange = "51201"
			m[egressKey+"Next 100 TB"] = r
		},
		"no bounds": func(m map[string]rate) {
			r := m[egressKey+"Next 40 TB"]
			r.StartingRange = ""
			m[egressKey+"Next 40 TB"] = r
		},
		"unordered keys": func(m map[string]rate) {
			m[egressKey+"Next 40 TB"], m[egressKey+"Next 100 TB"] = m[egressKey+"Next 100 TB"], m[egressKey+"Next 40 TB"]
		},
	}

	for name, edit := range edits {
		m := ladder()
		edit(m)

		if _, eErr := egress(paris, m); eErr == nil || eErr.Error() != collector.ClassFormat {
			t.Errorf("%s: got %v", name, eErr)
		}
	}

	parse := map[string]func(m map[string]rate){
		"price": func(m map[string]rate) {
			r := m[egressKey+"Next 40 TB"]
			r.Price = "n/a"
			m[egressKey+"Next 40 TB"] = r
		},
		"chained end": func(m map[string]rate) {
			r := m[egressKey+"Next 40 TB"]
			r.EndingRange = "TB"
			m[egressKey+"Next 40 TB"] = r
			r = m[egressKey+"Next 100 TB"]
			r.StartingRange = "TB"
			m[egressKey+"Next 100 TB"] = r
		},
	}

	for name, edit := range parse {
		m := ladder()
		edit(m)

		if _, eErr := egress(paris, m); eErr == nil || eErr.Error() != collector.ClassParse {
			t.Errorf("%s: got %v", name, eErr)
		}
	}
}

func TestVolumeAndIPv4(t *testing.T) {
	o, oErr := volume(paris, "gp3", rate{Price: "0.0928000000"})

	// 0.0928 × 1.073741824 / 728 = 0.00013687258415824...
	if oErr != nil || o.GetId() != "aws:eu-west-3:gp3:on_demand:storage_gib" || o.GetComponent() != model.Component_COMPONENT_STORAGE_GIB || o.GetPrice().GetAmount() != "0.000136872584" || o.GetPrice().GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR || o.GetAttrs()["stated_price"] != "0.0928" {
		t.Fatalf("got %v, %v", o, oErr)
	}

	ip, iErr := ipv4(paris, rate{Price: "0.0050000000"})

	if iErr != nil || ip.GetId() != "aws:eu-west-3:public-ipv4:on_demand:ipv4" || ip.GetPrice().GetAmount() != "0.005" || len(ip.GetAttrs()) != 0 {
		t.Fatalf("got %v, %v", ip, iErr)
	}

	// a free item is not published
	if o, oErr = volume(paris, "gp2", rate{Price: "0"}); o != nil || oErr != nil {
		t.Fatalf("free volume: %v, %v", o, oErr)
	}

	if ip, iErr = ipv4(paris, rate{Price: "0.0000000000"}); ip != nil || iErr != nil {
		t.Fatalf("free address: %v, %v", ip, iErr)
	}

	if _, oErr = volume(paris, "gp2", rate{Price: "$0.10"}); oErr == nil || oErr.Error() != collector.ClassParse {
		t.Fatalf("bad volume price: %v", oErr)
	}

	if _, iErr = ipv4(paris, rate{Price: ""}); iErr == nil || iErr.Error() != collector.ClassParse {
		t.Fatalf("bad address price: %v", iErr)
	}
}

func TestLocationComponents(t *testing.T) {
	cm := componentMaps{
		ebs:      priceMap{Regions: map[string]map[string]rate{paris.Name: {"Storage General Purpose gp3 GB Mo": {Price: "0.0928"}, "Storage General Purpose GB Mo": {Price: "0.116"}, "Storage Snapshot Amazon S3 GB Mo": {Price: "0.05"}}}},
		transfer: priceMap{Regions: map[string]map[string]rate{paris.Name: ladder()}},
		vpc:      priceMap{Regions: map[string]map[string]rate{paris.Name: {ipv4Key: {Price: "0.005"}, "Hourly charge for Idle Public IPv4 Addresses per Hrs": {Price: "0.005"}}}},
	}
	got, n, cErr := cm.components(paris)

	// only the volume keyed by its API name, the four tiers and the in-use address
	if cErr != nil || len(got) != 6 || n != (componentCounts{volumes: 1, egress: 4, ipv4: 1}) {
		t.Fatalf("got %d records, %+v, %v", len(got), n, cErr)
	}

	if none, zero, _ := cm.components(location{Name: "Other", Code: "xx-test-0", Type: "AWS Local Zone"}); none != nil || zero != (componentCounts{}) {
		t.Fatalf("unpriced location: %v", none)
	}

	cm.ebs.Regions[paris.Name]["Storage General Purpose gp3 GB Mo"] = rate{Price: "x"}

	if _, _, cErr = cm.components(paris); cErr == nil || cErr.Error() != collector.ClassParse {
		t.Fatalf("bad price: %v", cErr)
	}
}

func TestCheckComponents(t *testing.T) {
	at := componentCounts{volumes: minVolumes, egress: minEgress, ipv4: minIPv4}

	if err := checkComponents(at, false); err != nil {
		t.Fatalf("at floors: %v", err)
	}

	for name, n := range map[string]componentCounts{"volumes": {minVolumes - 1, minEgress, minIPv4}, "egress": {minVolumes, minEgress - 1, minIPv4}, "ipv4": {minVolumes, minEgress, minIPv4 - 1}} {
		if err := checkComponents(n, false); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s below floor: %v", name, err)
		}

		// a capped replay reads a few locations
		if err := checkComponents(n, true); err != nil {
			t.Errorf("%s capped: %v", name, err)
		}
	}
}

// TestCollectComponentFloors runs a full (uncapped) collection whose instances pass every floor but whose locations the
// price maps do not price.
func TestCollectComponentFloors(t *testing.T) {
	rows := minOffers/minLocations + 1
	s := newSite(minLocations, "AWS Local Zone", rows)

	for i := range minLocations {
		name := fmt.Sprintf("Test (%03d)", i)

		// distinct instance types across locations, so the run has enough of them
		for j := range rows {
			k := fmt.Sprintf("key %d", j)
			r := s.files[name].Regions[name][k]
			r.InstanceType = fmt.Sprintf("m5.x%d", i*rows+j)
			s.files[name].Regions[name][k] = r
		}
	}

	if err := collect(t, s, false); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("got %v", err)
	}
}

func TestFetchComponentsManifest(t *testing.T) {
	valid := func() map[string]priceMap {
		return map[string]priceMap{ebsURL: {Manifest: manifest{CurrencyCode: currency, Source: "ebs"}}, transferURL: {Manifest: manifest{CurrencyCode: currency, Source: "datatransfer"}}, vpcURL: {Manifest: manifest{CurrencyCode: currency, Source: "vpc"}}}
	}
	fetch := func(m map[string]priceMap) error {
		dir := t.TempDir()

		for u, pm := range m {
			write(t, dir, u, pm)
		}

		_, fErr := New(collector.NewReplayClient(dir)).(*Collector).fetchComponents(context.Background())

		return fErr
	}

	if err := fetch(valid()); err != nil {
		t.Fatalf("valid maps: %v", err)
	}

	for _, u := range []string{ebsURL, transferURL, vpcURL} {
		m := valid()
		m[u] = priceMap{Manifest: manifest{CurrencyCode: "EUR", Source: m[u].Manifest.Source}}

		if err := fetch(m); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s currency: %v", u, err)
		}

		m = valid()
		m[u] = priceMap{Manifest: manifest{CurrencyCode: currency, Source: "other"}}

		if err := fetch(m); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s source: %v", u, err)
		}
	}
}

func TestTrimFixtureKeepsReadRows(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"manifest": manifest{CurrencyCode: currency, Source: "datatransfer"}, "regions": map[string]map[string]rate{paris.Name: ladder(), "Other": {egressKey + "Next 10 TB New": {Price: "0.09"}}}})
	req, _ := http.NewRequest(http.MethodGet, transferURL, nil)
	trimmed, tErr := New(nil).(*Collector).TrimFixture(req, raw)

	if tErr != nil {
		t.Fatal(tErr)
	}

	var back priceMap

	if err := json.Unmarshal(trimmed, &back); err != nil || len(back.Regions) != 1 || len(back.Regions[paris.Name]) != 4 || back.Regions[paris.Name][egressKey+"Next 40 TB"].EndingRange != "51200" || back.Manifest.Source != "datatransfer" {
		t.Fatalf("got %s (%v)", trimmed, err)
	}

	if _, dErr := New(nil).(*Collector).TrimFixture(req, []byte("{")); dErr == nil || dErr.Error() != collector.ClassDecode {
		t.Fatalf("bad body: %v", dErr)
	}
}
