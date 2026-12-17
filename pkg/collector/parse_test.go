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
	"regexp"
	"testing"
)

func TestNumberAndQuantity(t *testing.T) {
	cases := []struct {
		in               string
		number, quantity float64
	}{
		{"8", 8, 8},
		{" 1,900 ", 1900, 1900},
		{"2.79", 2.79, 2.79},
		{"1/8", 0, 0.125},
		{"1 / 6", 0, 1.0 / 6},
		{"0/4", 0, 0},
		{"1/0", 0, 0},
		{"-1", 0, 0},
		{"n/a", 0, 0},
		{"", 0, 0},
	}

	for _, c := range cases {
		if got := Number(c.in); got != c.number {
			t.Errorf("Number(%q) = %v; want %v", c.in, got, c.number)
		}

		if got := Quantity(c.in); got != c.quantity {
			t.Errorf("Quantity(%q) = %v; want %v", c.in, got, c.quantity)
		}
	}
}

func TestFirstSubmatchAndCell(t *testing.T) {
	re := regexp.MustCompile(`\(([a-z0-9-]+)\)`)

	if got := FirstSubmatch(re, "Iowa (us-central1)"); got != "us-central1" {
		t.Errorf("FirstSubmatch = %q", got)
	}

	if got := FirstSubmatch(re, "Iowa"); got != "" {
		t.Errorf("FirstSubmatch without a match = %q", got)
	}

	row := []string{"a", "b"}

	for i, want := range map[int]string{-1: "", 0: "a", 1: "b", 2: ""} {
		if got := Cell(row, i); got != want {
			t.Errorf("Cell(%d) = %q; want %q", i, got, want)
		}
	}
}
