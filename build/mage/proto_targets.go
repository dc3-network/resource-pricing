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

	"github.com/magefile/mage/mg"
	"github.com/magefile/mage/sh"
	"github.com/smoxy-io/goSDK/util/env"
)

type Proto mg.Namespace

// buf runs the buf CLI pinned in tools/go.mod.
func buf(args ...string) error {
	return sh.RunV("go", append([]string{"tool", "-modfile=tools/go.mod", "buf"}, args...)...)
}

// Generate regenerates the Go types (pkg/model) and the JSON Schema (schema/) from proto/.
func (Proto) Generate() error {
	return buf("generate")
}

// Lint runs buf lint.
func (Proto) Lint() error {
	return buf("lint")
}

// Breaking runs buf breaking against the base branch (main by default). It is skipped while the base has no proto files.
func (Proto) Breaking() error {
	ref := "origin/" + env.Get(EnvBaseRef, "main")

	if err := sh.Run("git", "rev-parse", "--verify", "--quiet", ref); err != nil {
		ref = env.Get(EnvBaseRef, "main")
	}

	if _, err := sh.Exec(nil, nil, nil, "git", "cat-file", "-e", ref+":proto"); err != nil {
		fmt.Println("skipping buf breaking: " + ref + " has no proto/ directory yet")

		return nil
	}

	return buf("breaking", "--against", ".git#ref="+ref)
}
