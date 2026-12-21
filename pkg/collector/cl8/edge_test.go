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

package cl8

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// headHTML is a package's header cell as the page renders it.
func headHTML(name string, price string, unit string) string {
	return `<th><h5>` + name + `</h5><span class="price">` + price + ` <small>/ ` + unit + `</small></span><a href="https://central.cl8.com/store/micloud-vps/x" class="btn">Buy Now</a></th>`
}

// rowHTML is a spec row as the page renders it.
func rowHTML(label string, cells ...string) string {
	return `<tr><th class="sticky-col">` + label + `</th><td>` + strings.Join(cells, "</td><td>") + `</td></tr>`
}

// paneHTML is a tab pane with one pricing table.
func paneHTML(id string, heads []string, rows ...string) string {
	return `<div class="tab-pane fade" id="` + id + `" role="tabpanel"><div class="pricing-table-scroll"><table class="pricing-table"><thead><tr><th class="sticky-col"></th>` + strings.Join(heads, "") + `</tr></thead><tbody>` + strings.Join(rows, "") + `</tbody></table></div></div>`
}

func pageHTML(panes ...string) string {
	return `<!doctype html><html><body><div class="tab-content">` + strings.Join(panes, "") + `</div></body></html>`
}

var (
	heads    = []string{headHTML("VPS-1", "€9.50", "month"), headHTML("VPS-2", "€12.50", "month")}
	ramRow   = rowHTML("Ram", "1GB", "2GB")
	cpuRow   = rowHTML("CPU", "1", "1")
	diskRow  = rowHTML("Disk", "20GB", "40GB")
	yearPane = paneHTML("yearlystandard-cloud-vps", []string{headHTML("VPS-1", "€114.00", "year"), headHTML("VPS-2", "€150.00", "year")}, ramRow, cpuRow, diskRow)
)

func TestPackages(t *testing.T) {
	month := paneHTML("monthlystandard-cloud-vps", heads, ramRow, cpuRow, diskRow, rowHTML("Monthly Bandwidth", "Unlimited", "Unlimited"))
	got, pErr := packages([]byte(pageHTML(yearPane, month)))
	want := []vps{{name: "VPS-1", price: "€9.50 / month", ram: "1GB", cpu: "1", disk: "20GB"}, {name: "VPS-2", price: "€12.50 / month", ram: "2GB", cpu: "1", disk: "40GB"}}

	if pErr != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v %v", got, pErr)
	}

	// No monthly table, or a spec row without a cell per package, fails the page.
	bad := map[string]string{
		"no monthly pane":  pageHTML(yearPane),
		"no RAM row":       pageHTML(paneHTML("monthlystandard-cloud-vps", heads, cpuRow, diskRow)),
		"short CPU row":    pageHTML(paneHTML("monthlystandard-cloud-vps", heads, ramRow, rowHTML("CPU", "1"), diskRow)),
		"long disk row":    pageHTML(paneHTML("monthlystandard-cloud-vps", heads, ramRow, cpuRow, rowHTML("Disk", "20GB", "40GB", "60GB"))),
		"package no price": pageHTML(paneHTML("monthlystandard-cloud-vps", []string{heads[0], `<th><h5>VPS-2</h5></th>`}, ramRow, cpuRow, diskRow)),
		"package no name":  pageHTML(paneHTML("monthlystandard-cloud-vps", []string{heads[0], `<th><h5> </h5><span class="price">€12.50</span></th>`}, ramRow, cpuRow, diskRow)),
	}

	for name, page := range bad {
		if _, err := packages([]byte(page)); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// fakePackages returns n packages VPS-1 to VPS-n.
func fakePackages(n int) []vps {
	out := make([]vps, n)

	for i := range out {
		out[i] = vps{name: "VPS-" + strconv.Itoa(i+1), price: "€9.50 / month", ram: "1GB", cpu: "1", disk: "20GB"}
	}

	return out
}

func TestOffers(t *testing.T) {
	res, oErr := offers(fakePackages(minPlans))

	if oErr != nil || len(res.Offers) != minPlans {
		t.Fatalf("got %v %v", res, oErr)
	}

	// Fewer packages than today's floor, two packages with one name, or a package that does not resolve fails the source.
	with := func(edit func(v *vps)) []vps {
		list := fakePackages(minPlans)
		edit(&list[0])

		return list
	}

	bad := map[string][]vps{
		"too few":        fakePackages(minPlans - 1),
		"duplicate name": with(func(v *vps) { v.name = "VPS-2" }),
		"no name":        with(func(v *vps) { v.name = "" }),
		"yearly price":   with(func(v *vps) { v.price = "€114.00 / year" }),
		"not euros":      with(func(v *vps) { v.price = "$9.50 / month" }),
		"zero price":     with(func(v *vps) { v.price = "€0 / month" }),
		"no CPUs":        with(func(v *vps) { v.cpu = "-" }),
		"ram unit":       with(func(v *vps) { v.ram = "1 PB" }),
		"zero ram":       with(func(v *vps) { v.ram = "0GB" }),
		"disk":           with(func(v *vps) { v.disk = "NVMe" }),
	}

	for name, list := range bad {
		if _, err := offers(list); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}
