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
	"math/big"
	"strconv"
	"strings"
)

// Unit is a unit of data size as a source states it, in bytes, each symbol taken literally: MB is 10^6 bytes and MiB 2^20.
// Disk sizes and GPU memory are published in decimal gigabytes (GB, 10^9 bytes) and instance memory in gibibytes (GiB, 2^30
// bytes) at every provider, so each source figure is converted from the unit the source itself states it in.
type Unit int64

const (
	MB  Unit = 1_000_000
	GB  Unit = 1_000_000_000
	TB  Unit = 1_000_000_000_000
	MiB Unit = 1 << 20
	GiB Unit = 1 << 30
	TiB Unit = 1 << 40
)

// unitSymbols are the units by lowercase symbol.
var unitSymbols = map[string]Unit{"mb": MB, "gb": GB, "tb": TB, "mib": MiB, "gib": GiB, "tib": TiB}

// ParseUnit returns the unit of a symbol as a source writes it ("GiB", "GB", DigitalOcean's "GIB"), ignoring case.
func ParseUnit(symbol string) (Unit, bool) {
	u, ok := unitSymbols[strings.ToLower(strings.TrimSpace(symbol))]

	return u, ok
}

// GB returns n of u in GB, or 0 when n is not positive (see Each).
func (u Unit) GB(n float64) float64 {
	return u.Each(n, 1)
}

// GiB returns n of u in GiB, or 0 when n is not positive, computed exactly as Each computes GB: a stated 4096 MB is
// 3.814697265625 GiB and 8 GB is 7.450580596923828125 GiB, rounded once to the float64 7.450580596923828.
func (u Unit) GiB(n float64) float64 {
	return u.convert(n, 1, GiB)
}

// Each returns n of u shared evenly among parts (the memory of one of parts GPUs whose total is n) in GB, or 0 when n or
// parts is not positive. n and parts are taken as the decimals they print as ("11.18", not the binary float nearest to
// it), the result is computed exactly and rounded to a float64 once, so a stated 80 GiB is 85.89934592 GB without float
// noise. A share that is not a terminating decimal is rounded to the nearest byte.
func (u Unit) Each(n float64, parts float64) float64 {
	return u.convert(n, parts, GB)
}

// convert returns n of u shared evenly among parts in target units, as Each describes.
func (u Unit) convert(n float64, parts float64, target Unit) float64 {
	if n <= 0 || parts <= 0 {
		return 0
	}

	r := new(big.Rat).Mul(exact(n), big.NewRat(int64(u), int64(target)))
	r.Quo(r, exact(parts))

	if !terminates(r.Denom()) {
		r = roundToByte(r, target)
	}

	f, _ := r.Float64()

	return f
}

// In returns how many of u a size of gb GB is, exactly as Each computes: the inverse of GB. It is 0 when gb is not positive.
func (u Unit) In(gb float64) float64 {
	if gb <= 0 {
		return 0
	}

	f, _ := new(big.Rat).Mul(exact(gb), big.NewRat(int64(GB), int64(u))).Float64()

	return f
}

// exact returns f as the shortest decimal that prints as f.
func exact(f float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(f, 'f', -1, 64))

	return r
}

// terminates reports whether a fraction with denominator d is a terminating decimal: d has no prime factor but 2 and 5.
func terminates(d *big.Int) bool {
	rest := new(big.Int).Set(d)

	for _, p := range []*big.Int{big.NewInt(2), big.NewInt(5)} {
		for new(big.Int).Rem(rest, p).Sign() == 0 {
			rest.Quo(rest, p)
		}
	}

	return rest.IsInt64() && rest.Int64() == 1
}

// roundToByte rounds a positive size in target units to the nearest byte, halves up.
func roundToByte(r *big.Rat, target Unit) *big.Rat {
	bytes := new(big.Rat).Mul(r, big.NewRat(int64(target), 1))
	bytes.Add(bytes, big.NewRat(1, 2))

	return new(big.Rat).SetFrac(new(big.Int).Quo(bytes.Num(), bytes.Denom()), big.NewInt(int64(target)))
}
