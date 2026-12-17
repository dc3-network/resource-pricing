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
	"strconv"
	"strings"
)

// Number parses a quantity as pages write it, such as "1,900", " 8 " or "2.79"; anything else, or a negative value, is 0.
func Number(s string) float64 {
	f, pErr := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 64)

	if pErr != nil || f < 0 {
		return 0
	}

	return f
}

// Quantity parses a count, "2", "0.25" or a partition such as "1/8"; anything else is 0.
func Quantity(s string) float64 {
	if num, den, ok := strings.Cut(s, "/"); ok {
		n, d := Number(num), Number(den)

		if n <= 0 || d <= 0 {
			return 0
		}

		return n / d
	}

	return Number(s)
}

// FirstSubmatch returns the first group of re's first match in s, or "".
func FirstSubmatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}

	return ""
}

// Cell returns the cell of a table row at index i, or "" when the row has none there (or i is -1, a missing column).
func Cell(row []string, i int) string {
	if i < 0 || i >= len(row) {
		return ""
	}

	return row[i]
}
