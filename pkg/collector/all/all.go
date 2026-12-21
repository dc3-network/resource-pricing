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

// Package all registers every collector. Import it for its side effects.
package all

import (
	_ "github.com/dc3-network/resource-pricing/pkg/collector/amd"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/aws"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/azure"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/bmit"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/cherry"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/cl8"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/cyta"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/digitalocean"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/ecb"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/fly"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/gcp"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/hetzner"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/hqserv"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/intel"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/latitude"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/linode"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/melita"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/netshop"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/oci"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/ovh"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/samsung"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/sandisk"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/scaleway"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/upcloud"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/vultr"
)
