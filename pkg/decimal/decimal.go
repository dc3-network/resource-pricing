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

// Package decimal handles price amounts, which are published as decimal strings and never as floats.
package decimal

import (
	"math/big"
	"strings"

	"github.com/smoxy-io/goSDK/util/errors"
)

// maxScale bounds the fractional digits of a normalized amount.
const maxScale = 18

var (
	ErrInvalid = errors.New("invalid decimal: %q")
	ErrScale   = errors.New("decimal has more than %d fractional digits: %q")
)

// Parse parses a JSON number literal or plain decimal string exactly.
func Parse(s string) (*big.Rat, error) {
	if s == "" || strings.ContainsAny(s, "/ \t\n") {
		return nil, ErrInvalid.WithVars(s)
	}

	r, ok := new(big.Rat).SetString(s)

	if !ok {
		return nil, ErrInvalid.WithVars(s)
	}

	return r, nil
}

// Normalize returns the shortest plain decimal form of s: no exponent, no trailing fractional zeros, no leading '+'.
func Normalize(s string) (string, error) {
	r, pErr := Parse(s)

	if pErr != nil {
		return "", pErr
	}

	return Format(r, s)
}

// Format renders r with the fewest fractional digits that represent it exactly. src is used in error messages only.
func Format(r *big.Rat, src string) (string, error) {
	scaled := new(big.Rat).Set(r)
	ten := big.NewRat(10, 1)

	for scale := 0; scale <= maxScale; scale++ {
		if scaled.IsInt() {
			return r.FloatString(scale), nil
		}

		scaled.Mul(scaled, ten)
	}

	return "", ErrScale.WithVars(maxScale, src)
}

// Positive reports whether s is a valid decimal greater than zero.
func Positive(s string) bool {
	r, pErr := Parse(s)

	return pErr == nil && r.Sign() > 0
}

// MovedMoreThan reports whether new differs from old by more than ratio of old. Invalid or non-positive old values report false.
func MovedMoreThan(oldAmount string, newAmount string, ratio *big.Rat) bool {
	o, oErr := Parse(oldAmount)
	n, nErr := Parse(newAmount)

	if oErr != nil || nErr != nil || o.Sign() <= 0 {
		return false
	}

	delta := new(big.Rat).Sub(n, o)
	delta.Abs(delta)

	return delta.Quo(delta, o).Cmp(ratio) > 0
}
