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

package collector

import (
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

// Global is the region of an offer the provider prices once for every region. Published records never carry it.
const Global = "global"

// AttrPriceScope marks a record expanded from a global price.
const AttrPriceScope = "price_scope"

// ExpandGlobal replaces every offer in region Global with one copy per region in regions. A global offer whose sku and
// pricing (its id without the region) also has a regional offer is dropped instead: the regional prices show where the
// provider sells it, so the global price is not copied into regions it is not sold in.
func ExpandGlobal(offers []*model.CloudOffer, regions []string) []*model.CloudOffer {
	regional := map[string]bool{}

	for _, o := range offers {
		if o.GetRegion() != Global {
			regional[withoutRegion(o)] = true
		}
	}

	out := make([]*model.CloudOffer, 0, len(offers))

	for _, o := range offers {
		if o.GetRegion() != Global {
			out = append(out, o)

			continue
		}

		if regional[withoutRegion(o)] {
			continue
		}

		for _, region := range regions {
			c := proto.CloneOf(o)
			c.Region = region
			c.Id = strings.Replace(o.GetId(), ":"+Global+":", ":"+region+":", 1)

			if c.Attrs == nil {
				c.Attrs = map[string]string{}
			}

			c.Attrs[AttrPriceScope] = Global
			out = append(out, c)
		}
	}

	return out
}

// withoutRegion is the id of o with its region segment removed.
func withoutRegion(o *model.CloudOffer) string {
	return strings.Replace(o.GetId(), ":"+o.GetRegion()+":", "::", 1)
}
