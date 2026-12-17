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
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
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
	if len(got) != 14 || got["shared-cpu-6x-1536mb"].memoryGiB != 1.5 || got["shared-cpu-1x-256mb"].memoryGiB != 0.25 || got["performance-16x-32768mb"].vcpu != 16 || got["performance-16x-32768mb"].cpuKind != "performance" || got["shared-cpu-8x-2048mb"].cpuKind != "shared" {
		t.Fatalf("got %v", got)
	}

	if p.ram.FloatString(2) != "6.00" || p.multipliers["gru"] != "1.615" || p.multipliers["iad"] != "1" {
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
		"region code":      strings.Replace(md, "| ams | 1.038 |", "| AMS 1 | 1.038 |", 1),
		"multiplier":       strings.Replace(md, "| ams | 1.038 |", "| ams | x |", 1),
		"zero multiplier":  strings.Replace(md, "| ams | 1.038 |", "| ams | 0 |", 1),
		"sample price":     strings.Replace(md, "| ams | 1.038 | $2.28 |", "| ams | 1.038 | — |", 1),
		"ram price format": strings.Replace(md, "more RAM at $6.00 per GB", "more RAM at $0 per GB", 1),
	} {
		_, pErr := parsePricing(broken)
		failsWith(t, name, collector.ClassParse, pErr)
	}

	_, rErr := parseRegions(strings.Replace(fixture(t, regionsURL), "| ams | Amsterdam", "| a m s | Amsterdam", 1))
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
		"region floor":     without(md, `\| [A-Z][^|]*\| (ams|arn|yyz|cdg|lhr|fra) \|`),
		"base multiplier":  strings.Replace(md, "| iad | 1.000 |", "| iad | 1.005 |", 1),
		"no base region":   strings.Replace(md, "Compute prices are for Ashburn (iad)", "Compute prices are for Ashburn", 1),
		"sample disagrees": strings.Replace(md, "| gru | 1.615 |", "| gru | 1.515 |", 1),
		"duplicate preset": duplicated(md, "| shared-cpu-1x · 256MB |"),
		"duplicate region": duplicated(md, "| Amsterdam, Netherlands |"),
	} {
		_, pErr := parsePricing(broken)
		failsWith(t, name, collector.ClassFormat, pErr)
	}

	_, rErr := parseRegions(without(fixture(t, regionsURL), `\| (ams|arn|cdg|dfw|ewr|fra) \|`))
	failsWith(t, "listed region floor", collector.ClassFormat, rErr)

	_, cErr := parseRegions(strings.Replace(fixture(t, regionsURL), "| Region ID |", "| Code |", 1))
	failsWith(t, "region list column", collector.ClassFormat, cErr)
}

// collectWith runs the collector against the recorded pricing page and the given region list.
func collectWith(t *testing.T, regions string) (*collector.Result, error) {
	t.Helper()

	dir := t.TempDir()

	for url, body := range map[string]string{pricingURL: fixture(t, pricingURL), regionsURL: regions} {
		req, _ := http.NewRequest(http.MethodGet, url, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return New(collector.NewReplayClient(dir)).Collect(context.Background())
}

// TestRegionWithoutMultiplier fails the run when the region list names a region the pricing page does not price.
func TestRegionWithoutMultiplier(t *testing.T) {
	_, cErr := collectWith(t, strings.Replace(fixture(t, regionsURL), "| ams | Amsterdam", "| bom | Mumbai, India | | |\n| ams | Amsterdam", 1))
	failsWith(t, "bom", collector.ClassFormat, cErr)
}

// TestDuplicateListedRegion prices a region the region list repeats once.
func TestDuplicateListedRegion(t *testing.T) {
	res, cErr := collectWith(t, duplicated(fixture(t, regionsURL), "| ams | Amsterdam"))

	if cErr != nil {
		t.Fatal(cErr)
	}

	ids, ams := map[string]bool{}, 0

	for _, o := range res.Offers {
		if ids[o.GetId()] {
			t.Fatalf("duplicate id %s", o.GetId())
		}

		ids[o.GetId()] = true

		if o.GetRegion() == "ams" {
			ams++
		}
	}

	// 14 presets and additional RAM.
	if ams != 15 {
		t.Fatalf("%d ams records", ams)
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
		"shared-cpu-1x · 256MB":  {sku: "shared-cpu-1x-256mb", cpuKind: "shared", vcpu: 1, memoryGiB: 0.25},
		"shared-cpu-6x · 1.5GB":  {sku: "shared-cpu-6x-1536mb", cpuKind: "shared", vcpu: 6, memoryGiB: 1.5},
		"performance-16x · 32gb": {sku: "performance-16x-32768mb", cpuKind: "performance", vcpu: 16, memoryGiB: 32},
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
