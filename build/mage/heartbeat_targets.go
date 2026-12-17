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
	"os"
	"strings"

	"github.com/magefile/mage/mg"
)

type Heartbeat mg.Namespace

// Check keeps the heartbeat issue in step with collector health: STALE or FAILED sources, collect workflows disabled for
// inactivity and, after a collect run, its failed jobs. Needs GITHUB_TOKEN; reads HEARTBEAT_STATUS_FILE, RUN_URL and
// COLLECT_RESULT, PUBLISH_RESULT and DEPLOY_RESULT when set.
func (Heartbeat) Check() error {
	args := []string{"heartbeat", "--status-url", pagesURL() + "v1/status.json", "--run-url", os.Getenv(EnvRunURL)}

	if f := os.Getenv(EnvHeartbeatStatusFile); f != "" {
		args = append(args, "--status-file", f)
	}

	var jobs []string

	for _, j := range [][2]string{{"collect", EnvCollectResult}, {"publish", EnvPublishResult}, {"deploy", EnvDeployResult}} {
		if r := os.Getenv(j[1]); r != "" {
			jobs = append(jobs, j[0]+"="+r)
		}
	}

	return cli(append(args, "--jobs", strings.Join(jobs, ","))...)
}
