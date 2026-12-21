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

package bmit

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// The dedicated servers page renders its cost calculator in the browser from a script that declares the servers on one
// line: `const servers = [{"name":"Standard Server","price12":835,"price24":650,"priceWindowsOS":60,"priceManaged":130,
// "details":{"ram":"32GB","localStorage":"2x HPE 240GB SATA Read Intensive SSD","server":"HPE DL360 Gen12 Proliant Server",
// "processor":"Intel Xeon 6515P 2.3GHz 16-core 150W Processor",...}}, ...]`. Prices are whole euros per month: price12 on
// a 12-month commitment, price24 on a 24-month one; priceWindowsOS and priceManaged are monthly add-ons (a Windows
// licence, management), left out.

// serversLine is the script line that declares the servers.
var serversLine = regexp.MustCompile(`(?m)^\s*const servers = (\[.*\])\s*;?\s*$`)

// server is one server of the calculator as the page states it.
type server struct {
	Name    string      `json:"name"`
	Price12 json.Number `json:"price12"`
	Details details     `json:"details"`
}

type details struct {
	RAM          string `json:"ram"`
	LocalStorage string `json:"localStorage"`
	Processor    string `json:"processor"`
}

// servers returns the calculator's servers, failing with format_changed when the page does not declare them and with
// decode_error when the declaration is not a JSON array of servers.
func servers(page []byte) ([]server, error) {
	m := serversLine.FindSubmatch(page)

	if m == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var out []server

	d := json.NewDecoder(bytes.NewReader(m[1]))
	d.UseNumber()

	if err := d.Decode(&out); err != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	return out, nil
}

// TrimFixture keeps only what the collector reads of the page: the line that declares the servers.
func (c *Collector) TrimFixture(_ *http.Request, body []byte) ([]byte, error) {
	m := serversLine.Find(body)

	if m == nil {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return append(append([]byte("<script>\n"), m...), "\n</script>\n"...), nil
}
