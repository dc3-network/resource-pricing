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

package mage

import (
	"github.com/magefile/mage/mg"
	"github.com/smoxy-io/goSDK/util/env"
	"github.com/smoxy-io/goSDK/util/errors"
)

type Collect mg.Namespace

var ErrNoSource = errors.New("set " + EnvCollectSource + " to a source id from sources/sources.yaml")

// All collects every daily source into DATA_DIR and writes STATUS_FILE. ACCEPT_DROP (comma-separated source ids) skips those
// sources' record-count drop guards on this run.
func (Collect) All() error {
	return collect("")
}

// Source collects only the source named by COLLECT_SOURCE; other sources keep their previous status. ACCEPT_DROP applies as for All.
func (Collect) Source() error {
	source := env.Get(EnvCollectSource)

	if source == "" {
		return ErrNoSource
	}

	return collect(source)
}

func collect(source string) error {
	args := []string{"collect", "--data", dataDir(), "--status-out", statusFile(), "--previous-status", pagesURL() + "v1/status.json"}

	if source != "" {
		args = append(args, "--source", source)
	}

	if accept := env.Get(EnvAcceptDrop); accept != "" {
		args = append(args, "--accept-drop", accept)
	}

	return cli(args...)
}
