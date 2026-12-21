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
	"regexp"

	"github.com/smoxy-io/goSDK/util/errors"
)

// maxScale bounds the fractional digits of a normalized amount.
const maxScale = 18

// syntax is the accepted decimal grammar: optional minus, digits, optional fraction with digits, optional exponent of at most two
// digits. It rejects what big.Rat.SetString would also take (hex, underscores, '+', '.5', fractions, "Inf") and bounds the
// exponent, so a hostile literal such as "1e100000" never builds a huge number.
var syntax = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]{1,2})?$`)

var (
	ErrInvalid = errors.New("invalid decimal: %q")
	ErrScale   = errors.New("decimal has more than %d fractional digits: %q")
)

// Parse parses a plain decimal or a JSON number literal (exponent of at most two digits) exactly.
func Parse(s string) (*big.Rat, error) {
	if !syntax.MatchString(s) {
		return nil, ErrInvalid.WithVars(s)
	}

	r, ok := new(big.Rat).SetString(s)

	if !ok {
		return nil, ErrInvalid.WithVars(s)
	}

	return r, nil
}

// Normalize returns the shortest plain decimal form of s: no exponent, no leading zeros, no trailing fractional zeros.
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

// Round rounds r half away from zero to scale fractional digits and returns it in normalized form.
func Round(r *big.Rat, scale int) string {
	unit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt(unit))
	q, rem := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))

	if new(big.Int).Mul(new(big.Int).Abs(rem), big.NewInt(2)).Cmp(scaled.Denom()) >= 0 {
		q.Add(q, big.NewInt(int64(scaled.Sign())))
	}

	// a terminating decimal of at most scale places always formats
	s, _ := Format(new(big.Rat).SetFrac(q, unit), "")

	return s
}

// Canonical reports whether s is already in the form Normalize returns, the only form published amounts take.
func Canonical(s string) bool {
	n, nErr := Normalize(s)

	return nErr == nil && n == s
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
