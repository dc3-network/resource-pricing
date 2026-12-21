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
	"bytes"
	"encoding/json"
	"regexp"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// Each page is a Next.js page whose server-side props are embedded as JSON in a script element with id __NEXT_DATA__:
// {"props": {"pageProps": {...}}}. The Cyprus VPS page's props hold the VPS plans in plans; the Cyprus dedicated servers
// page's hold the Intel plans in dedicatedPlans and the AMD plans in amdPlans (customPlans is empty). The pages render the
// plan cards and comparison table from these props: a VPS card shows cpuCount "x vCPU", ram as GB ("2 GB", or "512 MB" for
// 0.512), diskASize as GB ("1 TB" for 1000) with diskAType, and priceMonth as "€8.00 /month"; a dedicated card shows
// cpuCount "x" cpuCores-Core, ram "64 GB", its disks, hostingLocation ("LCA1") and priceMonth. Figures are JSON numbers or
// numeric strings depending on the field and the plan ("cpuCount": "1", "diskBSize": 0, "diskASize": "480"), so each is read
// as its text.
var nextData = regexp.MustCompile(`(?s)<script id="__NEXT_DATA__" type="application/json"[^>]*>(.*?)</script>`)

// nextPage is the embedded data of a page; only its plan lists are read.
type nextPage struct {
	Props struct {
		PageProps pageProps `json:"pageProps"`
	} `json:"props"`
}

type pageProps struct {
	Plans          []plan `json:"plans,omitempty"`
	DedicatedPlans []plan `json:"dedicatedPlans,omitempty"`
	AMDPlans       []plan `json:"amdPlans,omitempty"`
}

// plan is a VPS or dedicated server plan as the page data states it. A VPS plan states its vCPUs in cpuCount with cpuName
// "vCPU"; a dedicated plan states cpuCount processors (cpuName, "AMD EPYC™ 7261") of cpuCores cores each. ram and the disk
// sizes are in GB; priceMonth is the monthly price in EUR, excluding VAT.
type plan struct {
	Visible         bool   `json:"visible"`
	Soon            bool   `json:"soon"`
	OutOfStock      bool   `json:"outOfStock"`
	Name            string `json:"name"`
	Location        string `json:"location"`
	HostingLocation string `json:"hostingLocation"`
	OperatingSystem string `json:"operatingSystem"`
	CPUName         string `json:"cpuName"`
	CPUCount        number `json:"cpuCount"`
	CPUCores        number `json:"cpuCores"`
	RAM             number `json:"ram"`
	DiskACount      number `json:"diskACount"`
	DiskASize       number `json:"diskASize"`
	DiskAType       string `json:"diskAType"`
	DiskBCount      number `json:"diskBCount"`
	DiskBSize       number `json:"diskBSize"`
	PriceMonth      number `json:"priceMonth"`
}

// number is a figure the page data writes as a JSON number (8, 222.5) or a numeric string ("0.512", "" when absent), kept
// as its text.
type number string

// UnmarshalJSON keeps the text of a JSON number or the content of a JSON string, failing on any other value.
func (n *number) UnmarshalJSON(b []byte) error {
	var s string

	if err := json.Unmarshal(b, &s); err == nil {
		*n = number(s)

		return nil
	}

	var f json.Number

	if err := json.Unmarshal(b, &f); err != nil {
		return collector.Fail(collector.ClassDecode)
	}

	*n = number(f)

	return nil
}

// pagePlans returns the page props of a page, failing with format_changed when the page embeds no data or it does not decode.
func pagePlans(page []byte) (pageProps, error) {
	m := nextData.FindSubmatch(page)

	if m == nil {
		return pageProps{}, collector.Fail(collector.ClassFormat)
	}

	var p nextPage

	if err := json.Unmarshal(m[1], &p); err != nil {
		return pageProps{}, collector.Fail(collector.ClassFormat)
	}

	return p.Props.PageProps, nil
}

// trimPage keeps what the collector reads of a page: its embedded data with only the plan lists, in the shape pagePlans
// parses, and its FAQ JSON-LD, which ipv4Price reads. The rest of the page (markup, translations, blog posts) is dropped.
func trimPage(page []byte) ([]byte, error) {
	props, pErr := pagePlans(page)

	if pErr != nil {
		return nil, pErr
	}

	var data nextPage

	data.Props.PageProps = props
	b, mErr := json.Marshal(data)

	if mErr != nil {
		return nil, collector.Fail(collector.ClassInternal)
	}

	var out bytes.Buffer

	out.WriteString("<!doctype html><html><body>\n")
	out.Write(faqScript(page))
	out.WriteString(`<script id="__NEXT_DATA__" type="application/json">`)
	out.Write(b)
	out.WriteString("</script></body></html>\n")

	return out.Bytes(), nil
}
