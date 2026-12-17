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

package markdown

import (
	"reflect"
	"testing"
)

func TestTables(t *testing.T) {
	md := "# Sizes\n\n| Size Name | vCPUs (Qty.) | `Memory` |\n| :--- | ---: | :-: |\n|  [Standard_D2s_v5](d.md) | 2<sup>1</sup> | **1,900** \\* |\n" +
		"| <br>Standard_D4s_v5 | 4 |\nprose ends the table\n  | Part | Qty |\n  |---|---|\n  | Accelerators | 8 |\n\n| lone header |"
	cases := map[string]struct {
		opts []Option
		want []Table
	}{
		"trimmed only": {nil, []Table{
			{Header: []string{"size name", "vcpus (qty.)", "`memory`"}, Rows: [][]string{{"[Standard_D2s_v5](d.md)", "2<sup>1</sup>", "**1,900** \\*"}, {"<br>Standard_D4s_v5", "4"}}},
			{Header: []string{"part", "qty"}, Rows: [][]string{{"Accelerators", "8"}}},
			{Header: []string{"lone header"}},
		}},
		"markup": {[]Option{StripMarkup()}, []Table{
			{Header: []string{"size name", "vcpus (qty.)", "memory"}, Rows: [][]string{{"[Standard_D2s_v5](d.md)", "2<sup>1</sup>", "1,900"}, {"<br>Standard_D4s_v5", "4"}}},
			{Header: []string{"part", "qty"}, Rows: [][]string{{"Accelerators", "8"}}},
			{Header: []string{"lone header"}},
		}},
		"html and markup": {[]Option{StripHTML(), StripMarkup()}, []Table{
			{Header: []string{"size name", "vcpus (qty.)", "memory"}, Rows: [][]string{{"Standard_D2s_v5", "2", "1,900"}, {"Standard_D4s_v5", "4"}}},
			{Header: []string{"part", "qty"}, Rows: [][]string{{"Accelerators", "8"}}},
			{Header: []string{"lone header"}},
		}},
	}

	for name, c := range cases {
		if got := Tables(md, c.opts...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v", name, got)
		}
	}

	learn := "| Part | Quantity^Count Units^ |\n| --- | --- |\n| Standard\\_D15\\_v2 ^1^ | 25000 ^2^ |\n| 2^10 | x |"
	want := []Table{{Header: []string{"part", "quantity"}, Rows: [][]string{{"Standard_D15_v2", "25000"}, {"2^10", "x"}}}}

	if got := Tables(learn, StripSuperscript(), StripMarkup()); !reflect.DeepEqual(got, want) {
		t.Errorf("superscript: got %#v", got)
	}

	if got := Tables("no tables\n\nhere"); got != nil {
		t.Errorf("no tables: got %#v", got)
	}
}

func TestColumn(t *testing.T) {
	md := "| Size | vCPU | Memory: GiB | Accelerator memory (GiB) | Accelerators |\n|---|---|---|---|---|"
	exact, prefix := Tables(md)[0], Tables(md, MatchPrefix())[0]
	cases := []struct {
		names         []string
		exact, prefix int
	}{
		{[]string{"vcpu"}, 1, 1},
		{[]string{"VCPU"}, 1, 1},
		{[]string{"memory"}, -1, 2},
		{[]string{"cores", "vcpu"}, 1, 1},
		{[]string{"accelerator"}, -1, 3},
		{[]string{"accelerators"}, 4, 4},
		{[]string{"gpu"}, -1, -1},
		{nil, -1, -1},
	}

	for _, c := range cases {
		if got := exact.Column(c.names...); got != c.exact {
			t.Errorf("Column(%q) = %d; want %d", c.names, got, c.exact)
		}

		if got := prefix.Column(c.names...); got != c.prefix {
			t.Errorf("prefix Column(%q) = %d; want %d", c.names, got, c.prefix)
		}
	}
}
