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
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/magefile/mage/mg"
	"github.com/magefile/mage/sh"
	"github.com/smoxy-io/goSDK/util/env"
	"github.com/smoxy-io/goSDK/util/errors"
)

type Proto mg.Namespace

// breakingViolations is buf breaking's exit status when it finds breaking changes; any other failure has another status.
const breakingViolations = 100

// breakingChange is one finding of buf breaking --error-format=json.
type breakingChange struct {
	Path    string `json:"path"`
	Line    int    `json:"start_line"`
	Column  int    `json:"start_column"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

// acceptedBreaks are breaking changes the project accepted, each matched by its exact rule and message, so nothing else
// (another field, or another rename of the same field) passes. Each is a one-time exception: once the change is on the base
// branch, buf no longer reports it and the entry matches nothing, so it should then be removed.
//   - storage_gib and vram_gib became storage_gb and vram_gb, keeping their field numbers, when disk sizes and GPU memory
//     moved to decimal GB at every provider; the dataset had no known consumers yet.
var acceptedBreaks = []breakingChange{
	{Type: "FIELD_SAME_NAME", Message: `Field "3" on message "Resources" changed name from "storage_gib" to "storage_gb".`},
	{Type: "FIELD_SAME_JSON_NAME", Message: `Field "3" with name "storage_gb" on message "Resources" changed option "json_name" from "storageGib" to "storageGb".`},
	{Type: "FIELD_SAME_NAME", Message: `Field "3" on message "Gpu" changed name from "vram_gib" to "vram_gb".`},
	{Type: "FIELD_SAME_JSON_NAME", Message: `Field "3" with name "vram_gb" on message "Gpu" changed option "json_name" from "vramGib" to "vramGb".`},
}

var (
	ErrBreaking       = errors.New("breaking changes against %s:\n%s")
	ErrBreakingOutput = errors.New("unreadable buf breaking output: %s")
)

// buf runs the buf CLI pinned in tools/go.mod.
func buf(args ...string) error {
	return sh.RunV("go", bufArgs(args...)...)
}

func bufArgs(args ...string) []string {
	return append([]string{"tool", "-modfile=tools/go.mod", "buf"}, args...)
}

// Generate regenerates the Go types (pkg/model) and the JSON Schema (schema/) from proto/.
func (Proto) Generate() error {
	return buf("generate")
}

// Lint runs buf lint.
func (Proto) Lint() error {
	return buf("lint")
}

// Breaking runs buf breaking against the base branch (main by default) and fails on any breaking change but the
// acceptedBreaks. It is skipped while the base has no proto files.
func (Proto) Breaking() error {
	ref := "origin/" + env.Get(EnvBaseRef, "main")

	if err := sh.Run("git", "rev-parse", "--verify", "--quiet", ref); err != nil {
		ref = env.Get(EnvBaseRef, "main")
	}

	if _, err := sh.Exec(nil, nil, nil, "git", "cat-file", "-e", ref+":proto"); err != nil {
		fmt.Println("skipping buf breaking: " + ref + " has no proto/ directory yet")

		return nil
	}

	var out bytes.Buffer

	_, bErr := sh.Exec(nil, &out, os.Stderr, "go", bufArgs("breaking", "--against", ".git#ref="+ref, "--error-format=json")...)

	if bErr != nil && sh.ExitStatus(bErr) != breakingViolations {
		return bErr
	}

	rejected, rErr := unacceptedBreaks(out.Bytes())

	if rErr != nil {
		return rErr
	}

	if len(rejected) > 0 {
		return ErrBreaking.WithVars(ref, strings.Join(rejected, "\n"))
	}

	return nil
}

// unacceptedBreaks returns the findings of buf breaking's JSON output that are not acceptedBreaks, as buf prints them.
func unacceptedBreaks(out []byte) ([]string, error) {
	var rejected []string

	lines := bufio.NewScanner(bytes.NewReader(out))

	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}

		var c breakingChange

		if err := json.Unmarshal(lines.Bytes(), &c); err != nil {
			return nil, ErrBreakingOutput.WithVars(lines.Text())
		}

		if isAccepted(c) {
			fmt.Println("accepted breaking change: " + c.Message)

			continue
		}

		rejected = append(rejected, fmt.Sprintf("%s:%d:%d:%s", c.Path, c.Line, c.Column, c.Message))
	}

	return rejected, lines.Err()
}

// isAccepted reports whether a finding is one of the acceptedBreaks.
func isAccepted(c breakingChange) bool {
	for _, a := range acceptedBreaks {
		if a.Type == c.Type && a.Message == c.Message {
			return true
		}
	}

	return false
}
