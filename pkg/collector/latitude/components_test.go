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

package latitude

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// japanVolume is the recorded storage page's payload, escaped in its script, from the volume plan's type to its first
// region's USD price.
const japanVolume = `\"storagePlanStorageType\":\"volume\",\"storagePlanStorageClass\":\"high_performance\",\"regions\":[{\"name\":\"Japan\",\"locations\":[\"TYO4\"],\"pricing\":{\"USD\":{\"month\":0.08}`

// recorded returns the recorded body of url.
func recorded(t *testing.T, url string) string {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, url, nil)
	b, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

	if rErr != nil {
		t.Fatal(rErr)
	}

	return string(b)
}

func formatChanged(t *testing.T, name string, fErr error) {
	t.Helper()

	if fErr == nil || fErr.Error() != collector.ClassFormat {
		t.Errorf("%s: got %v, want %s", name, fErr, collector.ClassFormat)
	}
}

// TestVolumes prices each volume plan in the locations it lists and skips filesystem and object plans.
func TestVolumes(t *testing.T) {
	out, vErr := volumes([]byte(recorded(t, storageURL)))

	if vErr != nil {
		t.Fatal(vErr)
	}

	var sites []string

	for _, o := range out {
		sites = append(sites, o.GetRegion())

		if o.GetSku() != "volume-high-performance" || o.GetPrice().GetAmount() != "0.000117993607" {
			t.Errorf("got %v", o)
		}
	}

	slices.Sort(sites)

	if !slices.Equal(sites, []string{"chi", "lon2", "nyc", "syd", "tyo4"}) {
		t.Fatalf("sites %v", sites)
	}

	// A region without a USD price is skipped.
	unpriced := strings.Replace(recorded(t, storageURL), japanVolume, strings.Replace(japanVolume, `{\"month\":0.08}`, `{\"month\":null}`, 1), 1)
	rest, rErr := volumes([]byte(unpriced))

	if rErr != nil || len(rest) != 4 || slices.ContainsFunc(rest, func(o *model.CloudOffer) bool { return o.GetRegion() == "tyo4" }) {
		t.Fatalf("unpriced: %v %v", rest, rErr)
	}
}

// TestVolumeFormatChecks fails with format_changed when block storage is no longer priced per GB per month, a volume plan's
// price differs from the table's, a location is malformed or listed twice, or too few locations sell block storage.
func TestVolumeFormatChecks(t *testing.T) {
	page := recorded(t, storageURL)
	twice := strings.Replace(page, `[\"TYO4\"],\"pricing\":{\"USD\":{\"month\":0.08},\"BRL\":{\"month\":4}`, `[\"TYO4\",\"TYO4\"],\"pricing\":{\"USD\":{\"month\":0.08},\"BRL\":{\"month\":4}`, 1)

	for name, broken := range map[string]string{
		"no block row":    strings.Replace(page, ">Block Storage<", ">Disk Storage<", 1),
		"unit":            strings.Replace(page, "/ GB per month", "/ TB per month", 1),
		"price disagrees": strings.Replace(page, japanVolume, strings.Replace(japanVolume, "0.08", "0.09", 1), 1),
		"no plan name":    strings.Replace(page, `\"volume-high-performance\"`, `\"\"`, 1),
		"malformed site":  strings.Replace(page, japanVolume, strings.Replace(japanVolume, "TYO4", "tyo-4", 1), 1),
		"site twice":      twice,
		"no volume plans": strings.Replace(page, `\"storagePlanStorageType\":\"volume\"`, `\"storagePlanStorageType\":\"block\"`, 1),
		"no plans prop":   strings.Replace(page, `\"plansData\":`, `\"plans\":`, 1),
	} {
		if broken == page {
			t.Fatalf("%s: page unchanged", name)
		}

		_, vErr := volumes([]byte(broken))
		formatChanged(t, name, vErr)
	}
}

// TestEgressFormatChecks fails with format_changed when the networking page no longer states the overage or the allowance.
func TestEgressFormatChecks(t *testing.T) {
	page := recorded(t, networkURL)

	if o, eErr := egressOffer([]byte(page)); eErr != nil || o.GetPrice().GetAmount() != "0.01073741824" || o.GetAttrs()["free_allowance"] != "20TB per server per month" {
		t.Fatalf("got %v %v", o, eErr)
	}

	for name, broken := range map[string]string{
		"no overage":   strings.Replace(page, "Outbound overage $0.01/GB", "Outbound overage billed", 1),
		"zero overage": strings.Replace(page, "Outbound overage $0.01/GB", "Outbound overage $0/GB", 1),
		"no allowance": strings.Replace(page, "all servers include 20TB free every month", "all servers include bandwidth", 1),
	} {
		_, eErr := egressOffer([]byte(broken))
		formatChanged(t, name, eErr)
	}
}

// TestIPOffers prices each IP type with a monthly cost per address and leaves out the free ones.
func TestIPOffers(t *testing.T) {
	out, iErr := ipOffers([]byte(recorded(t, networkURL)))

	if iErr != nil {
		t.Fatal(iErr)
	}

	var skus []string

	for _, o := range out {
		skus = append(skus, o.GetSku())

		if o.GetPrice().GetAmount() != "0.005494505495" || o.GetAttrs()["stated_price"] != "4" {
			t.Errorf("got %v", o)
		}
	}

	if !slices.Equal(skus, []string{"additional-ip", "elastic-ip"}) {
		t.Fatalf("skus %v", skus)
	}
}

// TestIPFormatChecks fails with format_changed when the IP table is missing, a priced type is not sold per address, its cost
// does not read, a type is listed twice or too few types are priced.
func TestIPFormatChecks(t *testing.T) {
	page := recorded(t, networkURL)

	for name, broken := range map[string]string{
		"no cost column":    strings.ReplaceAll(page, ">Monthly IP Cost<", ">IP Cost<"),
		"not per address":   strings.ReplaceAll(page, ">1 IP<", ">/29<"),
		"cost unreadable":   strings.ReplaceAll(page, ">$4<", ">$4 per IP<"),
		"too few priced":    strings.ReplaceAll(page, ">$4 (v4) / Free (v6)<", ">Free<"),
		"type listed twice": strings.ReplaceAll(page, ">Elastic IP<", ">Additional IP<"),
	} {
		if broken == page {
			t.Fatalf("%s: page unchanged", name)
		}

		_, iErr := ipOffers([]byte(broken))
		formatChanged(t, name, iErr)
	}
}

func TestElasticSites(t *testing.T) {
	cases := map[string][]string{
		recorded(t, elasticURL): {"sao"},
		"> Elastic IPs are not available in the **São Paulo (SAO)** and **Mexico City (MEX2)**\n> locations.": {"sao", "mex2"},
		"Elastic IPs are available in every location.":                                                        nil,
	}

	for docs, want := range cases {
		if got := elasticSites(docs); !slices.Equal(got, want) {
			t.Errorf("%.60q: got %v", docs, got)
		}
	}
}

// TestTables drops the label each cell repeats for narrow screens and keeps cells without one.
func TestTables(t *testing.T) {
	page := `<table><thead><tr><th>Service</th><th>Storage</th></tr></thead><tbody><tr><td><div><div>Service</div><div>Block Storage</div></div></td><td><span>$0.08<!-- --> <!-- -->/ GB per month</span></td></tr></tbody></table>`
	ts, tErr := tables([]byte(page))

	if tErr != nil || len(ts) != 1 || !slices.Equal(ts[0].header, []string{"service", "storage"}) || len(ts[0].rows) != 1 || !slices.Equal(ts[0].rows[0], []string{"Block Storage", "$0.08 / GB per month"}) {
		t.Fatalf("got %v %v", ts, tErr)
	}
}
