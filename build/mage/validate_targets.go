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
	"fmt"
	"os"
	"path/filepath"

	"github.com/magefile/mage/mg"
	"github.com/magefile/mage/sh"
	"github.com/smoxy-io/goSDK/util/errors"
)

type Validate mg.Namespace

var ErrGeneratedDrift = errors.New("generated code or schema differs from proto/; run `mage proto:generate` and commit:\n%s")

// Data validates every file in DATA_DIR against the JSON Schema and the guards.
func (Validate) Data() error {
	return cli("validate-data", "--data", dataDir())
}

// Generated regenerates pkg/model and schema/ and fails if the tree changed.
func (Validate) Generated() error {
	if err := (Proto{}).Generate(); err != nil {
		return err
	}

	out, sErr := sh.Output("git", "status", "--porcelain", "--", "pkg/model", "schema")

	if sErr != nil {
		return sErr
	}

	if out != "" {
		return ErrGeneratedDrift.WithVars(out)
	}

	fmt.Println("generated code and schema are up to date")

	return nil
}

// Fixtures runs every collector against testdata/, builds the site from the result and validates it with the
// independent (non-Go) JSON Schema validator. It never touches the network.
func (Validate) Fixtures() error {
	root := filepath.Join("build", "fixtures")

	if err := os.RemoveAll(root); err != nil {
		return err
	}

	data, status, site := filepath.Join(root, "data"), filepath.Join(root, "status.json"), filepath.Join(root, "site")

	if err := cli("collect", "--replay", "testdata", "--data", data, "--status-out", status); err != nil {
		return err
	}

	if err := cli("site", "--data", data, "--status", status, "--out", site); err != nil {
		return err
	}

	return externalValidator("--dir", site)
}

// Published validates the live site at PAGES_URL with the independent JSON Schema validator and reports its CORS header.
func (Validate) Published() error {
	return externalValidator("--url", pagesURL())
}

func externalValidator(args ...string) error {
	if err := sh.RunV("npm", "ci", "--prefix", validatorDir, "--no-audit", "--no-fund"); err != nil {
		return err
	}

	return sh.RunV("node", append([]string{filepath.Join(validatorDir, "validate.mjs")}, args...)...)
}
