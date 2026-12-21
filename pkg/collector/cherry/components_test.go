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

package cherry

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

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

// recordedText returns the text pageText reads from the recorded body of url, with before replaced by after first.
func recordedText(t *testing.T, url string, before string, after string) string {
	t.Helper()

	body := recorded(t, url)
	changed := strings.ReplaceAll(body, before, after)

	if before != "" && changed == body {
		t.Fatalf("%s: %q not found", url, before)
	}

	text, tErr := pageText([]byte(changed), strings.HasSuffix(url, ".md"))

	if tErr != nil {
		t.Fatal(tErr)
	}

	return text
}

// recordedRegions returns the regions of the recorded plans.
func recordedRegions(t *testing.T) []location {
	t.Helper()

	var plans []plan

	if err := json.Unmarshal([]byte(recorded(t, plansURL)), &plans); err != nil {
		t.Fatal(err)
	}

	return regionsOf(plans)
}

func formatChanged(t *testing.T, name string, fErr error) {
	t.Helper()

	if fErr == nil || fErr.Error() != collector.ClassFormat {
		t.Errorf("%s: got %v, want %s", name, fErr, collector.ClassFormat)
	}
}

func TestRegionsOf(t *testing.T) {
	var codes, locations []string

	for _, r := range recordedRegions(t) {
		codes = append(codes, r.code)
		locations = append(locations, r.location)
	}

	if !slices.Equal(codes, []string{"de-frankfurt", "jp-tokyo", "lt-siauliai", "nl-amsterdam", "se-stockholm", "sg-singapore", "us-chicago"}) || locations[1] != "Japan, Tokyo" || locations[5] != "Singapore" {
		t.Fatalf("got %v %v", codes, locations)
	}
}

// TestPageText reads each rendered amount in EUR, whichever currency the page renders.
func TestPageText(t *testing.T) {
	page := `<p>Price <span data-currency-EUR="€" data-currency-USD="$">$</span><span data-currency-EUR="0.003" data-currency-USD="0.004">0.004</span> / hr</p><script>var x = "€9 / hr"</script>`
	text, tErr := pageText([]byte(page), false)

	if tErr != nil || text != "Price € 0.003 / hr" {
		t.Fatalf("got %q %v", text, tErr)
	}

	if md, _ := pageText([]byte("a\n  b"), true); md != "a b" {
		t.Fatalf("markdown: %q", md)
	}
}

// TestEBSFormatChecks fails with format_changed when the pricing page no longer prices Elastic Block Storage per GB-month or
// the docs no longer name a region the plans list.
func TestEBSFormatChecks(t *testing.T) {
	regions := recordedRegions(t)
	page, docs := recordedText(t, pricingPageURL, "", ""), recordedText(t, ebsDocsURL, "", "")

	for name, c := range map[string][2]string{
		"no price":         {recordedText(t, pricingPageURL, `data-currency-EUR="0.066"`, `data-currency-EUR="n/a"`), docs},
		"unit":             {recordedText(t, pricingPageURL, "/ GB / mo", "/ GB / hr"), docs},
		"no region":        {page, recordedText(t, ebsDocsURL, "data center region", "data centers")},
		"region not known": {page, recordedText(t, ebsDocsURL, "Lithuania - Siauliai", "Latvia - Riga")},
	} {
		_, eErr := ebsOffers(c[0], c[1], regions)
		formatChanged(t, name, eErr)
	}
}

// TestEgressFormatChecks fails with format_changed when a price of additional traffic or the Asia-Pacific cities are missing,
// or a city matches no region.
func TestEgressFormatChecks(t *testing.T) {
	regions := recordedRegions(t)
	page, docs := recordedText(t, bandwidthURL, "", ""), recordedText(t, trafficDocsURL, "", "")

	for name, c := range map[string][2]string{
		"no price":       {recordedText(t, bandwidthURL, "add extra traffic for only", "add extra traffic"), docs},
		"no apac price":  {page, recordedText(t, trafficDocsURL, "ordered for €1.69/TB", "ordered at a fee")},
		"no apac cities": {page, recordedText(t, trafficDocsURL, "servers located in Singapore and Tokyo have", "servers there have")},
		"unknown city":   {page, recordedText(t, trafficDocsURL, "located in Singapore and Tokyo", "located in Singapore and Seoul")},
	} {
		_, eErr := egressOffers(c[0], c[1], regions)
		formatChanged(t, name, eErr)
	}
}

// TestFloatingFormatChecks fails with format_changed when the floating IP price is missing or the docs no longer say every
// region sells floating IPs.
func TestFloatingFormatChecks(t *testing.T) {
	regions := recordedRegions(t)
	page, docs := recordedText(t, floatingURL, "", ""), recordedText(t, floatingDocURL, "", "")

	if out, fErr := floatingOffers(page, docs, regions); fErr != nil || len(out) != 7 || out[0].GetPrice().GetAmount() != "0.003" {
		t.Fatalf("got %v %v", out, fErr)
	}

	for name, c := range map[string][2]string{
		"no price":         {recordedText(t, floatingURL, `data-currency-EUR="0.003"`, `data-currency-EUR="free"`), docs},
		"not every region": {page, recordedText(t, floatingDocURL, "in every region", "in some regions")},
	} {
		_, fErr := floatingOffers(c[0], c[1], regions)
		formatChanged(t, name, fErr)
	}
}
