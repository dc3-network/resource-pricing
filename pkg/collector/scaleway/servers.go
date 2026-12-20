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

package scaleway

import (
	"context"
	"net/url"
	"strconv"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// The catalog names a GPU Instance type's GPU model and count but not its memory. The Instance API's server types, GET
// /instance/v1/zones/{zone}/products/servers (answered without authentication), state it per type as gpu_info.gpu_memory,
// "RAM of a single GPU, in bytes" (https://www.scaleway.com/en/developers/api/instance/), keyed by the offer id the catalog
// uses: {"servers":{"L4-1-24G":{"gpu":1,"gpu_info":{"gpu_memory":25769803776}}, ...}}. Pages hold per_page types, at most
// 100 as the reference states; a shorter page is the last.
const (
	serversURL     = "https://api.scaleway.com/instance/v1/zones/"
	serversPerPage = 100
	// maxServerPages is a safety limit far above today's 2 pages.
	maxServerPages = 20
)

type serversPage struct {
	Servers map[string]serverType `json:"servers"`
}

type serverType struct {
	GPU     int64 `json:"gpu"`
	GPUInfo *struct {
		GPUMemory float64 `json:"gpu_memory"`
	} `json:"gpu_info"`
}

// fetchVRAM returns the memory per GPU, in bytes, of every GPU Instance type the server types of zones list, failing with
// format_changed when a zone lists implausibly few types or two zones state different memory for one type.
func fetchVRAM(ctx context.Context, client *collector.HTTPClient, zones []string) (map[string]float64, error) {
	out := map[string]float64{}

	for _, zone := range zones {
		types, tErr := fetchServerTypes(ctx, client, zone)

		if tErr != nil {
			return nil, tErr
		}

		if len(types) < minServerTypes {
			return nil, collector.Fail(collector.ClassFormat)
		}

		for name, st := range types {
			if st.GPU <= 0 || st.GPUInfo == nil || st.GPUInfo.GPUMemory <= 0 {
				continue
			}

			if prev, ok := out[name]; ok && prev != st.GPUInfo.GPUMemory {
				return nil, collector.Fail(collector.ClassFormat)
			}

			out[name] = st.GPUInfo.GPUMemory
		}
	}

	return out, nil
}

// fetchServerTypes returns the server types of a zone, failing with parse_error when the listing does not end within
// maxServerPages.
func fetchServerTypes(ctx context.Context, client *collector.HTTPClient, zone string) (map[string]serverType, error) {
	out := map[string]serverType{}

	for n := 1; n <= maxServerPages; n++ {
		var p serversPage

		q := url.Values{"page": {strconv.Itoa(n)}, "per_page": {strconv.Itoa(serversPerPage)}}

		if err := client.GetJSON(ctx, serversURL+url.PathEscape(zone)+"/products/servers?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}

		for name, st := range p.Servers {
			out[name] = st
		}

		if len(p.Servers) < serversPerPage || client.PageCapReached(n) {
			return out, nil
		}
	}

	return nil, collector.Fail(collector.ClassParse)
}
