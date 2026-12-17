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
	"path/filepath"
	"strings"

	"github.com/magefile/mage/sh"
	"github.com/smoxy-io/goSDK/util/env"
	"github.com/smoxy-io/goSDK/util/errors"
)

// Environment variables read by the targets, with their defaults.
const (
	EnvDataDir       = "DATA_DIR"
	EnvStatusFile    = "STATUS_FILE"
	EnvSiteDir       = "SITE_DIR"
	EnvPublishDir    = "PUBLISH_DIR"
	EnvPagesURL      = "PAGES_URL"
	EnvCollectSource = "COLLECT_SOURCE"
	EnvAcceptDrop    = "ACCEPT_DROP"
	EnvBaseRef       = "GITHUB_BASE_REF"
	// Read by heartbeat:check; all optional. HEARTBEAT_STATUS_FILE is read instead of the published status.json.
	EnvHeartbeatStatusFile = "HEARTBEAT_STATUS_FILE"
	EnvRunURL              = "RUN_URL"
	EnvCollectResult       = "COLLECT_RESULT"
	EnvPublishResult       = "PUBLISH_RESULT"
	EnvDeployResult        = "DEPLOY_RESULT"

	defaultPagesURL = "https://dc3-network.github.io/resource-pricing/"
	dataBranch      = "data"
	validatorDir    = "scripts/validate-schema"
	cliPkg          = "./cmd/resource-pricing"
)

var ErrDirNotEmpty = errors.New("%s exists and is not empty; remove it first")

func dataDir() string {
	return env.Get(EnvDataDir, filepath.Join("build", "data"))
}

func statusFile() string {
	return env.Get(EnvStatusFile, filepath.Join("build", "status.json"))
}

func siteDir() string {
	return env.Get(EnvSiteDir, filepath.Join("build", "site"))
}

func publishDir() string {
	return env.Get(EnvPublishDir, filepath.Join("build", "publish"))
}

func pagesURL() string {
	u := env.Get(EnvPagesURL, defaultPagesURL)

	if !strings.HasSuffix(u, "/") {
		u += "/"
	}

	return u
}

// cli runs the resource-pricing command.
func cli(args ...string) error {
	return sh.RunV("go", append([]string{"run", cliPkg}, args...)...)
}

// emptyOrMissing fails when dir exists and has entries.
func emptyOrMissing(dir string) error {
	entries, rErr := os.ReadDir(dir)

	if rErr == nil && len(entries) > 0 {
		return ErrDirNotEmpty.WithVars(dir)
	}

	return nil
}
