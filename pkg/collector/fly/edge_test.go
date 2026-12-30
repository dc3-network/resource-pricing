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

package fly

import (
	"context"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const fixtures = "../../../testdata/fly"

// fixture returns the recorded body of url.
func fixture(t *testing.T, url string) string {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, url, nil)
	b, rErr := os.ReadFile(filepath.Join(fixtures, collector.FixtureName(req)))

	if rErr != nil {
		t.Fatal(rErr)
	}

	return string(b)
}

// without removes every line of md that matches re.
func without(md string, re string) string {
	return regexp.MustCompile(`(?m)^`+re+`.*\n`).ReplaceAllString(md, "")
}

// duplicated repeats the line of md that starts with prefix.
func duplicated(md string, prefix string) string {
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(prefix) + `.*\n`)

	return re.ReplaceAllStringFunc(md, func(line string) string { return line + line })
}

func failsWith(t *testing.T, name string, class string, fErr error) {
	t.Helper()

	if fErr == nil || fErr.Error() != class {
		t.Errorf("%s: got %v, want %s", name, fErr, class)
	}
}

func TestParsePresetLabels(t *testing.T) {
	md := fixture(t, pricingURL)
	p, pErr := parsePricing(md)

	if pErr != nil {
		t.Fatal(pErr)
	}

	got := map[string]preset{}

	for _, pr := range p.presets {
		got[pr.sku] = pr
	}

	// "Stopped Machine, per GB rootfs" is not a preset.
	if len(got) != 14 || got["shared-cpu-6x-1536mb"].memoryGiB != 1.3969838619232178 || got["shared-cpu-1x-256mb"].memoryGiB != 0.2384185791015625 || got["performance-16x-32768mb"].vcpu != 16 || got["performance-16x-32768mb"].cpuKind != "performance" || got["shared-cpu-8x-2048mb"].cpuKind != "shared" {
		t.Fatalf("got %v", got)
	}

	if p.ram.FloatString(2) != "6.00" || p.multipliers["nrt"] != "1.308" || p.multipliers["iad"] != "1" {
		t.Fatalf("ram %v, multipliers %v", p.ram, p.multipliers)
	}
}

func TestMoney(t *testing.T) {
	for s, want := range map[string]string{"$0.0030": "0.0030", "$1,922": "1922.0000", " $2.19 ": "2.1900"} {
		if r, mErr := money(s); mErr != nil || r.FloatString(4) != want {
			t.Errorf("%q: %v %v", s, r, mErr)
		}
	}

	for _, s := range []string{"—", "", "$0", "$-1", "free"} {
		failsWith(t, s, collector.ClassParse, func() error { _, mErr := money(s); return mErr }())
	}
}

// TestParseErrors fails a malformed value with parse_error.
func TestParseErrors(t *testing.T) {
	md := fixture(t, pricingURL)

	for name, broken := range map[string]string{
		"preset price":     strings.Replace(md, "| shared-cpu-1x · 256MB | $0.0030 |", "| shared-cpu-1x · 256MB | n/a |", 1),
		"region code":      strings.Replace(md, "| lhr | 1.135 |", "| LHR 1 | 1.135 |", 1),
		"multiplier":       strings.Replace(md, "| lhr | 1.135 |", "| lhr | x |", 1),
		"zero multiplier":  strings.Replace(md, "| lhr | 1.135 |", "| lhr | 0 |", 1),
		"sample price":     strings.Replace(md, "| lhr | 1.135 | $2.49 |", "| lhr | 1.135 | — |", 1),
		"ram price format": strings.Replace(md, "more RAM at $6.00 per GB", "more RAM at $0 per GB", 1),
	} {
		_, pErr := parsePricing(broken)
		failsWith(t, name, collector.ClassParse, pErr)
	}

	_, _, rErr := parseRegions(strings.Replace(fixture(t, regionsURL), "| fra | Frankfurt", "| f r a | Frankfurt", 1))
	failsWith(t, "listed region code", collector.ClassParse, rErr)
}

// TestFormatChecks fails a page that no longer reads as expected with format_changed. Each case breaks one check only.
func TestFormatChecks(t *testing.T) {
	md := fixture(t, pricingURL)

	for name, broken := range map[string]string{
		"currency":         strings.Replace(md, "Prices in USD", "Prices in EUR", 1),
		"ram sentence":     strings.Replace(md, "more RAM at", "extra memory at", 1),
		"preset floor":     without(md, `\| performance-`),
		"preset columns":   strings.Replace(md, "| Preset | Per hour | Per month |", "| Preset | Hourly | Monthly |", 1),
		"region table":     strings.Replace(md, "| Region | Code | Multiplier |", "| Region | Id | Factor |", 1),
		"region floor":     without(md, `\| [A-Z][^|]*\| (lhr|fra) \|`),
		"base multiplier":  strings.Replace(md, "| iad | 1.000 |", "| iad | 1.005 |", 1),
		"no base region":   strings.Replace(md, "Compute prices are for Ashburn (iad)", "Compute prices are for Ashburn", 1),
		"sample disagrees": strings.Replace(md, "| nrt | 1.308 |", "| nrt | 1.208 |", 1),
		"duplicate preset": duplicated(md, "| shared-cpu-1x · 256MB |"),
		"duplicate region": duplicated(md, "| London, United Kingdom |"),
		"volume markup":    strings.Replace(md, "Volumes and snapshots do not take this markup", "Volumes and snapshots take this markup", 1),
		"egress by region": strings.Replace(md, "priced by destination", "priced by region", 1),
		"no volume":        without(md, `\| Volumes, per GB`),
		"no ipv4":          without(md, `\| Dedicated IPv4`),
		"egress floor":     without(md, `\| Egress, Africa`),
		"volume unit":      strings.Replace(md, "| Volumes, per GB / month | $0.15 |", "| Volumes, per GB / month | $0.15 / hr |", 1),
		"volume zero":      strings.Replace(md, "| Volumes, per GB / month | $0.15 |", "| Volumes, per GB / month | $0 |", 1),
		"egress unit":      strings.Replace(md, "| $0.02 / GB |", "| $0.02 / TB |", 1),
		"ipv4 unit":        strings.Replace(md, "| $2.00 / mo |", "| $2.00 / hr |", 1),
		"duplicate volume": duplicated(md, "| Volumes, per GB"),
		"duplicate egress": duplicated(md, "| Egress, Africa"),
		"duplicate ipv4":   duplicated(md, "| Dedicated IPv4"),
	} {
		_, pErr := parsePricing(broken)
		failsWith(t, name, collector.ClassFormat, pErr)
	}

	_, _, rErr := parseRegions(without(fixture(t, regionsURL), `\| (fra|lhr) \|`))
	failsWith(t, "listed region floor", collector.ClassFormat, rErr)

	_, _, cErr := parseRegions(strings.Replace(fixture(t, regionsURL), "| Region ID | Region Location | Gateway", "| Code | Region Location | Gateway", 1))
	failsWith(t, "region list column", collector.ClassFormat, cErr)
}

// collectWith runs the collector against the recorded pricing page and pricing docs and the given region list.
func collectWith(t *testing.T, regions string) (*collector.Result, error) {
	t.Helper()

	dir := t.TempDir()

	for url, body := range map[string]string{pricingURL: fixture(t, pricingURL), docsPricingURL: fixture(t, docsPricingURL), regionsURL: regions} {
		req, _ := http.NewRequest(http.MethodGet, url, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return New(collector.NewReplayClient(dir)).Collect(context.Background())
}

// TestRegionWithoutMultiplier fails the run when the region list names a region the pricing page does not price.
func TestRegionWithoutMultiplier(t *testing.T) {
	_, cErr := collectWith(t, strings.Replace(fixture(t, regionsURL), "| fra | Frankfurt", "| bom | Mumbai, India | | |\n| fra | Frankfurt", 1))
	failsWith(t, "bom", collector.ClassFormat, cErr)
}

// TestDuplicateListedRegion prices a region the region list repeats once.
func TestDuplicateListedRegion(t *testing.T) {
	res, cErr := collectWith(t, duplicated(fixture(t, regionsURL), "| fra | Frankfurt"))

	if cErr != nil {
		t.Fatal(cErr)
	}

	ids, fra := map[string]bool{}, 0

	for _, o := range res.Offers {
		if ids[o.GetId()] {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		ids[o.GetId()] = true

		if o.GetRegion() == "fra" {
			fra++
		}
	}

	// 14 presets, additional RAM, a Volume, three egress destination groups and a dedicated IPv4 address.
	if fra != 20 {
		t.Fatalf("%d fra records", fra)
	}
}

// TestClosingRegions retains the regions the region list schedules to close, except one it also offers new apps, which is
// priced.
func TestClosingRegions(t *testing.T) {
	regions := strings.Replace(fixture(t, regionsURL), "| ams | Amsterdam, Netherlands | Frankfurt (fra) |", "| fra | Frankfurt, Germany | Frankfurt (fra) |", 1)
	res, cErr := collectWith(t, regions)

	if cErr != nil {
		t.Fatal(cErr)
	}

	if want := []string{"arn", "cdg", "dfw", "ewr", "gru", "jnb", "lax", "ord", "syd", "yyz"}; !slices.Equal(res.Retain, want) {
		t.Fatalf("retain %v", res.Retain)
	}

	if !slices.ContainsFunc(res.Offers, func(o *model.CloudOffer) bool { return o.GetRegion() == "fra" }) {
		t.Fatal("fra not priced")
	}
}

// TestReflowedProse reads the additional-RAM price and the base region from sentences the Markdown wraps differently.
func TestReflowedProse(t *testing.T) {
	md := strings.Replace(fixture(t, pricingURL), "more RAM at $6.00 per GB per month", "more\nRAM at $6.00  per GB per\nmonth", 1)
	md = strings.Replace(md, "Prices in USD, excluding tax. Compute prices are for Ashburn (iad)", "Prices in\nUSD, excluding tax. Compute prices are\nfor Ashburn\n(iad)", 1)
	p, pErr := parsePricing(md)

	if pErr != nil || p.ram.FloatString(2) != "6.00" {
		t.Fatalf("got %v %v", p, pErr)
	}
}

// TestPresetMemorySizes keeps a preset listed with several RAM sizes, in one compute table or across tables, and fails a
// preset and size listed twice even in separate tables.
func TestPresetMemorySizes(t *testing.T) {
	md := fixture(t, pricingURL)
	sizes := strings.Replace(md, "| shared-cpu-1x · 256MB | $0.0030 | $2.19 |\n", "| shared-cpu-1x · 256MB | $0.0030 | $2.19 |\n| shared-cpu-1x · 512MB | $0.0050 | $3.65 |\n", 1)
	extra := md + "\n| Preset | Per hour | Per month |\n| --- | --- | --- |\n| shared-cpu-1x · 1GB | $0.0090 | $6.57 |\n"

	for name, page := range map[string]string{"one table": sizes, "two tables": extra} {
		p, pErr := parsePricing(page)

		if pErr != nil || len(p.presets) != 15 {
			t.Errorf("%s: %v", name, pErr)
		}
	}

	_, dErr := parsePricing(md + "\n| Preset | Per hour | Per month |\n| --- | --- | --- |\n| shared-cpu-1x · 256MB | $0.0030 | $2.19 |\n")
	failsWith(t, "preset in two tables", collector.ClassFormat, dErr)
}

func TestParseLabel(t *testing.T) {
	cases := map[string]preset{
		"shared-cpu-1x · 256MB":  {sku: "shared-cpu-1x-256mb", cpuKind: "shared", vcpu: 1, memoryGiB: 0.2384185791015625},
		"shared-cpu-6x · 1.5GB":  {sku: "shared-cpu-6x-1536mb", cpuKind: "shared", vcpu: 6, memoryGiB: 1.3969838619232178},
		"performance-16x · 32gb": {sku: "performance-16x-32768mb", cpuKind: "performance", vcpu: 16, memoryGiB: 29.802322387695312},
	}

	for label, want := range cases {
		if got, ok, lErr := parseLabel(label); !ok || lErr != nil || got.sku != want.sku || got.cpuKind != want.cpuKind || got.vcpu != want.vcpu || got.memoryGiB != want.memoryGiB {
			t.Errorf("%q: got %v %v %v", label, got, ok, lErr)
		}
	}

	if _, ok, lErr := parseLabel("Stopped Machine, per GB rootfs"); ok || lErr != nil {
		t.Errorf("not a preset: %v %v", ok, lErr)
	}

	_, _, fErr := parseLabel("shared-cpu-1x · 0.5MB")
	failsWith(t, "fractional MB", collector.ClassParse, fErr)
}

// TestParseRAMRate prices a GB of additional RAM per hour at the docs' rate per second, only while that rate over 30 days
// rounds to the pricing page's monthly price.
func TestParseRAMRate(t *testing.T) {
	six := big.NewRat(6, 1)
	cases := map[string]string{
		"recorded":           fixture(t, docsPricingURL),
		"minified":           "const RAM_PRICE_PER_GB_SECOND=2316e-9;",
		"decimal":            "const RAM_PRICE_PER_GB_SECOND = 0.000002316;",
		"stated twice alike": "RAM_PRICE_PER_GB_SECOND=2316e-9; RAM_PRICE_PER_GB_SECOND=0.000002316;",
	}

	for name, page := range cases {
		if r, pErr := parseRAMRate(page, six); pErr != nil || r.FloatString(7) != "0.0083376" {
			t.Errorf("%s: got %v %v", name, r, pErr)
		}
	}

	// 0.000002316 * 2592000 = 6.003072, within half a cent of 6.00 but not of 6.01 or 5.99
	for _, monthly := range []*big.Rat{big.NewRat(601, 100), big.NewRat(599, 100)} {
		_, mErr := parseRAMRate(cases["minified"], monthly)
		failsWith(t, "monthly "+monthly.FloatString(2), collector.ClassFormat, mErr)
	}

	for name, page := range map[string]string{
		"no rate":       "const PRICE_PER_VCPU_SECOND={shared:8.465e-7};",
		"zero rate":     "const RAM_PRICE_PER_GB_SECOND=0;",
		"two rates":     "RAM_PRICE_PER_GB_SECOND=2316e-9; RAM_PRICE_PER_GB_SECOND=2317e-9;",
		"computed rate": "const RAM_PRICE_PER_GB_SECOND=x*2;",
	} {
		_, pErr := parseRAMRate(page, six)
		failsWith(t, name, collector.ClassFormat, pErr)
	}
}

// TestTrimFixture keeps only the RAM rate of the pricing docs and leaves other pages whole.
func TestTrimFixture(t *testing.T) {
	c := &Collector{}
	docs, _ := http.NewRequest(http.MethodGet, docsPricingURL, nil)
	trimmed, tErr := c.TrimFixture(docs, []byte(`<p>x</p><script>const SECONDS_PER_HOUR=3600;const RAM_PRICE_PER_GB_SECOND=2316e-9;const presets=[]</script>`))

	if tErr != nil || string(trimmed) != "<html><body><script>\nconst RAM_PRICE_PER_GB_SECOND=2316e-9;\n</script></body></html>\n" {
		t.Errorf("docs: %q %v", trimmed, tErr)
	}

	regions, _ := http.NewRequest(http.MethodGet, regionsURL, nil)

	if kept, kErr := c.TrimFixture(regions, []byte("| ams |")); kErr != nil || string(kept) != "| ams |" {
		t.Errorf("regions: %q %v", kept, kErr)
	}
}

func TestAreaSlug(t *testing.T) {
	for destination, want := range map[string]string{
		"North America and Europe":                 "north-america-europe",
		"Asia Pacific, Oceania and South America":  "asia-pacific-oceania-south-america",
		" Africa  and India ":                      "africa-india",
		"Asia Pacific, Oceania, and South America": "asia-pacific-oceania-south-america",
	} {
		if got := areaSlug(destination); got != want {
			t.Errorf("%q: got %q", destination, got)
		}
	}
}

// TestNetworkItems reads the storage and network items in any order and skips the items of other item tables.
func TestNetworkItems(t *testing.T) {
	md := fixture(t, pricingURL)
	reordered := strings.Replace(md, "| Egress, Africa and India | $0.12 / GB |\n", "", 1)
	reordered = strings.Replace(reordered, "| Volumes, per GB / month | $0.15 |\n", "| Egress, Africa and India | $0.12 / GB |\n| Volumes, per GB / month | $0.15 |\n", 1)
	p, pErr := parsePricing(reordered)

	if pErr != nil || p.volume.text != "0.15" || p.ipv4.text != "2.00" || len(p.egress) != 3 || p.egress[0].destination != "Africa and India" {
		t.Fatalf("got %v %v", p, pErr)
	}
}
