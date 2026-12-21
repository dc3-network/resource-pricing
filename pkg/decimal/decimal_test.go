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

package decimal

import (
	"math/big"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{"5.0": "5", "0.0075": "0.0075", "1e-3": "0.001", "12460.00": "12460", "1.5E2": "150", "-0.10": "-0.1", "0": "0"}

	for in, want := range cases {
		got, nErr := Normalize(in)

		if nErr != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, nErr, want)
		}
	}

	for _, bad := range []string{"", "abc", "1/3", "1 ", "NaN", "1e-30", "0x10", "0b1", "1_000", "+5", ".5", "5.", "1e100000", "1e", "Inf", "--1", "1.2.3"} {
		if _, err := Normalize(bad); err == nil {
			t.Errorf("Normalize(%q) succeeded; want error", bad)
		}
	}
}

func TestCanonical(t *testing.T) {
	for _, s := range []string{"0", "5", "0.0075", "12460", "-0.1", "1.25"} {
		if !Canonical(s) {
			t.Errorf("Canonical(%q) = false", s)
		}
	}

	for _, s := range []string{"5.0", "05", "1e-3", "0.10", "", "x", "-0", "+1"} {
		if Canonical(s) {
			t.Errorf("Canonical(%q) = true", s)
		}
	}
}

func TestRound(t *testing.T) {
	cases := []struct {
		r     *big.Rat
		scale int
		want  string
	}{
		{big.NewRat(1, 3), 4, "0.3333"},
		{big.NewRat(2, 3), 4, "0.6667"},
		// half rounds away from zero
		{big.NewRat(5, 1000), 2, "0.01"},
		{big.NewRat(-5, 1000), 2, "-0.01"},
		{big.NewRat(-1, 3), 2, "-0.33"},
		{big.NewRat(1, 2), 0, "1"},
		// trailing zeros are dropped
		{big.NewRat(11, 10), 4, "1.1"},
		{big.NewRat(1, 1000), 2, "0"},
	}

	for _, c := range cases {
		if got := Round(c.r, c.scale); got != c.want {
			t.Errorf("Round(%s, %d) = %q, want %q", c.r.RatString(), c.scale, got, c.want)
		}
	}
}

func TestPositive(t *testing.T) {
	if !Positive("0.0001") || Positive("0") || Positive("-1") || Positive("x") {
		t.Fatal("Positive misclassified a value")
	}
}

func TestMovedMoreThan(t *testing.T) {
	half := big.NewRat(1, 2)

	cases := []struct {
		o, n string
		want bool
	}{{"1", "1.5", false}, {"1", "1.51", true}, {"1", "0.49", true}, {"1", "0.5", false}, {"0", "5", false}, {"x", "5", false}}

	for _, c := range cases {
		if got := MovedMoreThan(c.o, c.n, half); got != c.want {
			t.Errorf("MovedMoreThan(%s, %s) = %v; want %v", c.o, c.n, got, c.want)
		}
	}
}
