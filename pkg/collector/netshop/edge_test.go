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

package netshop

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// override writes fixtures for the given URLs into a directory that replay reads before the recorded ones.
func override(t *testing.T, bodies map[string]string) *collector.HTTPClient {
	t.Helper()

	dir := t.TempDir()

	for u, body := range bodies {
		req, _ := http.NewRequest(http.MethodGet, u, nil)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return collector.NewReplayClient(dir, fixtures)
}

// vps is a VPS plan as the page data states it.
func vps(name string) plan {
	return plan{Visible: true, Name: name, Location: country, OperatingSystem: "Windows, Linux", CPUName: "vCPU", CPUCount: "2", RAM: "4", DiskASize: "80", DiskAType: "SSD", PriceMonth: "33"}
}

// epycPlan is an AMD EPYC dedicated plan as the page data states it.
func epycPlan(name string) plan {
	return plan{Visible: true, Name: name, Location: country, HostingLocation: "LCA1", CPUName: "AMD EPYC™ 7551", CPUCount: "1", CPUCores: "32", RAM: "64", DiskAType: "Hybrid", PriceMonth: "433.58"}
}

// fakePlans returns n VPS plans and m EPYC dedicated plans with distinct names.
func fakePlans(n int, m int) ([]plan, []plan) {
	var v, d []plan

	for i := range n {
		v = append(v, vps("V "+strconv.Itoa(i)))
	}

	for i := range m {
		d = append(d, epycPlan("D-"+strconv.Itoa(i)))
	}

	return v, d
}

// TestOffers publishes VPS plans in every data centre and dedicated plans where they state, and leaves out plans not sold
// or with an Intel processor.
func TestOffers(t *testing.T) {
	v, d := fakePlans(10, 20)
	hidden, soon, abroad, windows := vps("Hidden"), vps("Soon"), vps("NL VPS"), vps("Win")
	hidden.Visible, soon.Soon, abroad.Location, windows.OperatingSystem = false, true, "Netherlands", "Windows"
	intel := epycPlan("SX-2637v4-S1")
	intel.CPUName = "Intel® Xeon® E5-2637v4"
	unstated := epycPlan("SA-X")
	unstated.HostingLocation, unstated.OutOfStock, unstated.DiskACount, unstated.DiskASize, unstated.DiskBCount, unstated.DiskBSize = "", true, "2", "480", "1", "2000"
	res, oErr := offers(append(v, hidden, soon, abroad, windows), append(d, intel, unstated))

	if oErr != nil {
		t.Fatal(oErr)
	}

	byID := map[string]*model.CloudOffer{}

	for _, o := range res.Offers {
		byID[o.GetId()] = o
	}

	// 10 VPS plans and SA-X in 5 data centres, 20 dedicated plans in LCA1.
	if len(res.Offers) != 75 {
		t.Fatalf("%d offers", len(res.Offers))
	}

	if o := byID["netshop:cy-nicosia-nic1:V-0:on_demand"]; o == nil || o.GetAttrs()[collector.AttrPriceScope] != collector.Global || o.GetResources().GetMemoryGib() != 3.725290298461914 || o.GetResources().GetStorageGb() != 80 {
		t.Errorf("vps: %v", o)
	}

	if o := byID["netshop:cy-larnaca-lca1-netshop:D-0:on_demand"]; o == nil || o.GetAttrs()[collector.AttrPriceScope] != "" || o.GetResources().GetVcpu() != 64 || o.GetAttrs()["cpu_model"] != "AMD EPYC 7551" || o.GetAttrs()["cpu_cores"] != "32" || o.GetAttrs()["cpu_count"] != "1" {
		t.Errorf("dedicated: %v", o)
	}

	// A plan stating no data centre is sold in each; its disks add up, 2 x 480 GB and 1 x 2000 GB.
	if o := byID["netshop:cy-paphos-paf1:SA-X:on_demand"]; o == nil || o.GetAttrs()["available"] != "false" || o.GetResources().GetStorageGb() != 2960 {
		t.Errorf("unstated: %v", o)
	}

	for _, id := range []string{"netshop:cy-nicosia-nic1:Hidden:on_demand", "netshop:cy-nicosia-nic1:Soon:on_demand", "netshop:cy-nicosia-nic1:NL-VPS:on_demand", "netshop:cy-nicosia-nic1:Win:on_demand", "netshop:cy-larnaca-lca1-netshop:SX-2637v4-S1:on_demand"} {
		if byID[id] != nil {
			t.Errorf("unexpected %s", id)
		}
	}
}

// TestOffersFormatChecks fails with format_changed when too few plans are listed or records result, or a listed plan does
// not parse.
func TestOffersFormatChecks(t *testing.T) {
	edits := map[string]func(v []plan, d []plan) ([]plan, []plan){
		"too few VPS plans":       func(v []plan, d []plan) ([]plan, []plan) { return v[:minVPS-1], d },
		"too few dedicated plans": func(v []plan, d []plan) ([]plan, []plan) { return v, d[:minDedicated-1] },
		"too few records": func(v []plan, d []plan) ([]plan, []plan) {
			for i := range d {
				d[i].CPUName = "Intel® Xeon® E5-2650 v4"
			}

			return v[:minVPS], d
		},
		"unknown data centre": func(v []plan, d []plan) ([]plan, []plan) { d[0].HostingLocation = "CY01"; return v, d },
		"no name":             func(v []plan, d []plan) ([]plan, []plan) { v[0].Name = " "; return v, d },
		"two plans one name":  func(v []plan, d []plan) ([]plan, []plan) { v[1].Name = v[0].Name; return v, d },
		"VPS CPU not vCPUs":   func(v []plan, d []plan) ([]plan, []plan) { v[0].CPUName = "Core"; return v, d },
		"VPS RAM missing":     func(v []plan, d []plan) ([]plan, []plan) { v[0].RAM = ""; return v, d },
		"VPS disk missing":    func(v []plan, d []plan) ([]plan, []plan) { v[0].DiskASize = "0"; return v, d },
		"EPYC cores missing":  func(v []plan, d []plan) ([]plan, []plan) { d[0].CPUCores = ""; return v, d },
		"EPYC RAM missing":    func(v []plan, d []plan) ([]plan, []plan) { d[0].RAM = "x"; return v, d },
		"price not decimal":   func(v []plan, d []plan) ([]plan, []plan) { v[0].PriceMonth = "8,00"; return v, d },
		"price zero":          func(v []plan, d []plan) ([]plan, []plan) { d[0].PriceMonth = "0"; return v, d },
	}

	for name, edit := range edits {
		v, d := edit(fakePlans(10, 20))

		if _, err := offers(v, d); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, err := offers(fakePlans(minVPS, minDedicated)); err != nil {
		t.Errorf("at the floors: %v", err)
	}
}

func TestSite(t *testing.T) {
	cases := map[string]string{"": collector.Global, "LCA1": "cy-larnaca-lca1-netshop", "NIC1": "cy-nicosia-nic1", "NIC2": "cy-strovolos-nic2", "NIC3": "cy-strovolos-nic3", "PAF1": "cy-paphos-paf1"}

	for in, want := range cases {
		if got, ok := site(in); !ok || got != want {
			t.Errorf("%q: got %q %v", in, got, ok)
		}
	}

	for _, in := range []string{"CY01", "lca1", "LCA1,NIC1"} {
		if _, ok := site(in); ok {
			t.Errorf("%q resolved", in)
		}
	}
}

// TestPagePlans reads the embedded data whatever the figures' JSON types, and fails with format_changed when a page embeds
// none or it does not decode.
func TestPagePlans(t *testing.T) {
	page := `<html><head><script id="__NEXT_DATA__" type="application/json" nonce="x">{"props":{"pageProps":{"plans":[{"name":"CY SPLASH VPS","cpuCount":"1","ram":0.512,"diskBSize":0,"diskASize":null,"priceMonth":222.50}],"amdPlans":[]}},"page":"/x"}</script></head></html>`
	p, pErr := pagePlans([]byte(page))

	if pErr != nil || len(p.Plans) != 1 || p.Plans[0].CPUCount != "1" || p.Plans[0].RAM != "0.512" || p.Plans[0].DiskBSize != "0" || p.Plans[0].DiskASize != "" || p.Plans[0].PriceMonth != "222.50" {
		t.Fatalf("got %+v %v", p, pErr)
	}

	bad := map[string]string{
		"no data":          `<html><body><div>CY SPLASH VPS</div></body></html>`,
		"not JSON":         `<script id="__NEXT_DATA__" type="application/json">{"props":</script>`,
		"figure an object": `<script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"plans":[{"ram":{"gb":1}}]}}}</script>`,
	}

	for name, b := range bad {
		if _, err := pagePlans([]byte(b)); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// faqHTML is a FAQPage JSON-LD script answering question with answer, after the Product script the page also has.
func faqHTML(question string, answer string) string {
	return `<script type="application/ld+json" data-next-head="">[{"@type":"Product","name":"Cyprus VPS Hosting"}]</script><script type="application/ld+json" data-next-head="">{"@context":"https://schema.org","@type":"FAQPage","mainEntity":[{"@type":"Question","name":"Do you offer Free Trial?","acceptedAnswer":{"@type":"Answer","text":"Yes."}},{"@type":"Question","name":"` + question + `","acceptedAnswer":{"@type":"Answer","text":"` + answer + `"}}]}</script>`
}

const ipv4Answer = "Every NetShop ISP VPS includes one dedicated public IPv4 address. Additional IPv4 addresses cost €5 per IP per month and are assigned on request with justification, in line with RIPE NCC policy."

// TestIPv4Price reads the FAQ's price of an additional IPv4 address, and fails with format_changed when no answer states it
// per IP per month in EUR.
func TestIPv4Price(t *testing.T) {
	if got, err := ipv4Price([]byte(faqHTML("How many dedicated IP addresses come with a VPS?", ipv4Answer))); err != nil || got != "5" {
		t.Fatalf("got %q %v", got, err)
	}

	if got, err := ipv4Price([]byte(faqHTML("IPs?", strings.Replace(ipv4Answer, "€5", "€ 4.50", 1)))); err != nil || got != "4.50" {
		t.Fatalf("decimal: %q %v", got, err)
	}

	bad := map[string]string{
		"no FAQ":           `<script type="application/ld+json">[{"@type":"Product"}]</script>`,
		"FAQ not decoding": `<script type="application/ld+json">{"@type":"FAQPage","mainEntity":{}}</script>`,
		"no answer":        faqHTML("IPs?", "Every VPS includes one IPv4 address."),
		"another currency": faqHTML("IPs?", strings.Replace(ipv4Answer, "€5", "$5", 1)),
		"another unit":     faqHTML("IPs?", strings.Replace(ipv4Answer, "per IP per month", "per IP per year", 1)),
	}

	for name, page := range bad {
		if _, err := ipv4Price([]byte(page)); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestComponents(t *testing.T) {
	got, cErr := components("5")

	if cErr != nil || len(got) != len(sites) || got[0].GetId() != "netshop:cy-larnaca-lca1-netshop:additional-ipv4:on_demand:ipv4" || got[0].GetPrice().GetAmount() != "0.006868131868" {
		t.Fatalf("got %v %v", got, cErr)
	}

	if _, err := components("0"); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("zero: %v", err)
	}
}

// TestCollectFormatChecks fails the source with format_changed when a page no longer embeds its plans or the VPS page no
// longer prices an additional IPv4 address.
func TestCollectFormatChecks(t *testing.T) {
	cases := map[string]map[string]string{
		"VPS page without data":       {vpsURL: "<html><body>Cyprus</body></html>"},
		"dedicated page without data": {dedicatedURL: "<html><body>Cyprus</body></html>"},
	}

	trimmed, rErr := os.ReadFile(filepath.Join(fixtures, "netshop-isp.com.cy_virtual-servers_cyprus.json"))

	if rErr != nil {
		t.Fatal(rErr)
	}

	cases["IPv4 price unstated"] = map[string]string{vpsURL: strings.Replace(string(trimmed), "Additional IPv4 addresses cost", "Additional IPv4 addresses are", 1)}

	for name, bodies := range cases {
		_, cErr := New(override(t, bodies)).Collect(context.Background())

		if cErr == nil || cErr.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, cErr)
		}
	}
}

// TestTrimFixture keeps the plan lists of the embedded data and drops the rest of the page.
func TestTrimFixture(t *testing.T) {
	page := `<html><head><title>VPS</title>` + faqHTML("IPs?", ipv4Answer) + `<script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"_nextI18Next":{"x":"y"},"posts":[{"t":"p"}],"plans":[{"visible":true,"name":"CY LITE VPS","ram":"1","priceMonth":12}]}},"buildId":"b"}</script></head><body><h1>Cyprus</h1></body></html>`
	req, _ := http.NewRequest(http.MethodGet, vpsURL, nil)
	trimmed, tErr := New(nil).(*Collector).TrimFixture(req, []byte(page))

	if tErr != nil || strings.Contains(string(trimmed), "_nextI18Next") || strings.Contains(string(trimmed), "posts") || strings.Contains(string(trimmed), "<h1>") {
		t.Fatalf("got %s %v", trimmed, tErr)
	}

	p, pErr := pagePlans(trimmed)

	ipv4, iErr := ipv4Price(trimmed)

	if pErr != nil || len(p.Plans) != 1 || p.Plans[0].Name != "CY LITE VPS" || p.Plans[0].PriceMonth != "12" || !p.Plans[0].Visible || iErr != nil || ipv4 != "5" || strings.Contains(string(trimmed), "Product") {
		t.Fatalf("trimmed page parses to %+v %v, ipv4 %q %v", p, pErr, ipv4, iErr)
	}
}
