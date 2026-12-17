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
	"encoding/json"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/dc3-network/resource-pricing/pkg/model"
)

func TestParseUnit(t *testing.T) {
	cases := map[string]Unit{"GB": GB, "GiB": GiB, "GIB": GiB, " TiB ": TiB, "TB": TB, "MiB": MiB, "MB": MB}

	for symbol, want := range cases {
		if got, ok := ParseUnit(symbol); !ok || got != want {
			t.Errorf("ParseUnit(%q) = %v, %v; want %v", symbol, got, ok, want)
		}
	}

	for _, symbol := range []string{"", "G", "Gb/s", "KiB", "PB"} {
		if _, ok := ParseUnit(symbol); ok {
			t.Errorf("ParseUnit(%q) is ok", symbol)
		}
	}
}

// TestUnitGB checks each conversion against its exact decimal, which also proves the float64 prints without noise.
func TestUnitGB(t *testing.T) {
	cases := []struct {
		unit     Unit
		n, parts float64
		want     string
	}{
		{GB, 80, 1, "80"},
		{GiB, 80, 1, "85.89934592"},
		{GiB, 11.18, 1, "12.00443359232"},
		{GiB, 2.79, 1, "2.99573968896"},
		{GiB, 640, 8, "85.89934592"},
		{GiB, 1128, 8, "151.397597184"},
		{TiB, 1.5, 8, "206.158430208"},
		{TiB, 1, 1, "1099.511627776"},
		{TB, 3.84, 1, "3840"},
		{MiB, 25600, 1, "26.8435456"},
		{MiB, 1, 1, "0.001048576"},
		{GB, 1535, 8, "191.875"},
		{GB, 100, 3, "33.333333333"},
		{GB, 200, 3, "66.666666667"},
		{GB, 0, 1, "0"},
		{GB, -1, 1, "0"},
		{GB, 1, 0, "0"},
	}

	for _, c := range cases {
		got := c.unit.Each(c.n, c.parts)
		b, _ := json.Marshal(got)

		if string(b) != c.want {
			t.Errorf("%d.Each(%v, %v) = %s; want %s", c.unit, c.n, c.parts, b, c.want)
		}

		if c.parts == 1 && c.unit.GB(c.n) != got {
			t.Errorf("%d.GB(%v) = %v; want %v", c.unit, c.n, c.unit.GB(c.n), got)
		}
	}

	g, _ := protojson.Marshal(&model.Gpu{Model: "H100", Count: 8, VramGb: GiB.GB(80)})

	if want := `{"model":"H100","count":8,"vramGb":85.89934592}`; string(compact(g)) != want {
		t.Errorf("protojson = %s; want %s", g, want)
	}
}

func TestUnitGiB(t *testing.T) {
	cases := []struct {
		unit Unit
		n    float64
		want string
	}{
		{GiB, 8, "8"},
		{GiB, 0.75, "0.75"},
		{MiB, 512, "0.5"},
		{MB, 4096, "3.814697265625"},
		{MB, 256, "0.2384185791015625"},
		{MB, 2048, "1.9073486328125"},
		{GB, 8, "7.450580596923828"},
		{GB, 16, "14.901161193847656"},
		{GB, 2, "1.862645149230957"},
		{TB, 1, "931.3225746154785"},
		{TiB, 1.5, "1536"},
		{GB, 0, "0"},
		{MB, -1, "0"},
	}

	for _, c := range cases {
		b, _ := json.Marshal(c.unit.GiB(c.n))

		if string(b) != c.want {
			t.Errorf("%d.GiB(%v) = %s; want %s", c.unit, c.n, b, c.want)
		}
	}

	r, _ := protojson.Marshal(&model.Resources{Vcpu: 2, MemoryGib: MB.GiB(4096)})

	if want := `{"vcpu":2,"memoryGib":3.814697265625}`; string(compact(r)) != want {
		t.Errorf("protojson = %s; want %s", r, want)
	}
}

func TestUnitIn(t *testing.T) {
	for _, n := range []float64{80, 11.18, 2.79, 141, 0.5} {
		for _, u := range []Unit{GB, GiB, TiB, MiB, TB} {
			if got := u.In(u.GB(n)); got != n {
				t.Errorf("%d.In(%d.GB(%v)) = %v", u, u, n, got)
			}
		}
	}

	if GiB.In(0) != 0 {
		t.Error("GiB.In(0) != 0")
	}
}

// compact strips the spaces protojson may add between fields.
func compact(b []byte) []byte {
	out := make([]byte, 0, len(b))

	for _, c := range b {
		if c != ' ' {
			out = append(out, c)
		}
	}

	return out
}
