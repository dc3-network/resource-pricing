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

package aws

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const perfTable = "<table>\n<thead>\n  <tr><th>Instance type</th><th>Memory (GiB)</th><th>vCPUs</th><th>Accelerators</th><th>Accelerator memory</th></tr>\n</thead>\n<tbody>\n"

func TestParseAccelerator(t *testing.T) {
	cases := []struct {
		desc, mem string
		want      accelerator
		ok        bool
	}{
		{"8 x NVIDIA H100 GPU", "640 GiB (8 x 80 GiB)", accelerator{name: "NVIDIA H100 GPU", count: 8, memoryGiB: 80}, true},
		{"0.125 x NVIDIA L4 GPU", "2.79 GiB", accelerator{name: "NVIDIA L4 GPU", count: 0.125, memoryGiB: 2.79}, true},
		{"8 x NVIDIA Rubin GPU", "2,016 GB (8 x 252 GB)", accelerator{name: "NVIDIA Rubin GPU", count: 8, memoryGiB: 252}, true},
		{"4 x NVIDIA L4 GPU", "88 GiB", accelerator{name: "NVIDIA L4 GPU", count: 4, memoryGiB: 22}, true},
		{"1 x AWS Inferentia2 inference accelerator", "", accelerator{name: "AWS Inferentia2 inference accelerator", count: 1}, true},
		{"✗ No", "✗ No", accelerator{}, false},
		{"0 x NVIDIA T4 GPU", "0 GiB", accelerator{}, false},
		{"NVIDIA T4 GPU", "16 GiB", accelerator{}, false},
	}

	for _, c := range cases {
		if got, ok := parseAccelerator(c.desc, c.mem); ok != c.ok || got != c.want {
			t.Errorf("parseAccelerator(%q, %q) = %+v, %v", c.desc, c.mem, got, ok)
		}
	}
}

func TestAcceleratorGpu(t *testing.T) {
	cases := []struct {
		a    accelerator
		want *model.Gpu
	}{
		{accelerator{name: "NVIDIA H100 GPU", count: 8, memoryGiB: 80}, &model.Gpu{Model: "H100", Count: 8, VramGib: 80}},
		{accelerator{name: "AMD Radeon Pro V520 GPU", count: 2, memoryGiB: 8}, &model.Gpu{Model: "Radeon Pro V520", Count: 2, VramGib: 8}},
		{accelerator{name: "NVIDIA RTX PRO Server 6000 GPU", count: 1, memoryGiB: 96}, &model.Gpu{Model: "RTX PRO Server 6000", Count: 1, VramGib: 96}},
		{accelerator{name: "NVIDIA L4 GPU", count: 0.5, memoryGiB: 11.18}, &model.Gpu{Model: "L4", Fraction: 0.5, VramGib: 11.18}},
		{accelerator{name: "AMD Radeon™ Pro V520 GPU", count: 1, memoryGiB: 8}, &model.Gpu{Model: "Radeon Pro V520", Count: 1, VramGib: 8}},
		{accelerator{name: "NVIDIA L4 GPU", count: 1.5}, nil},
		{accelerator{name: "GPU", count: 1}, nil},
		{accelerator{}, nil},
	}

	for _, c := range cases {
		if got := c.a.gpu(); !proto.Equal(got, c.want) {
			t.Errorf("%+v: got %v", c.a, got)
		}
	}
}

func TestParseAccelerators(t *testing.T) {
	page := "intro\n<table><tr><th>Instance type</th><th>EFA</th></tr><tr><td>p5.48xlarge</td><td>Yes</td></tr></table>\n" + perfTable +
		"  <tr><td colspan=\"5\"><b>P5</b></td></tr>\n" +
		"  <tr><td>p5.48xlarge <sup>1</sup></td><td>2048.00</td><td>192</td><td>8 x NVIDIA H100 GPU</td><td>640 GiB (8 x 80 GiB)</td></tr>\n" +
		"  <tr><td>m5.large</td><td>8.00</td><td>2</td><td>✗ No</td><td>✗ No</td></tr>\n" +
		"  <tr><td>g4ad.xlarge</td><td>16.00</td><td>4</td><td>1 x AMD Radeon&trade; Pro V520 GPU</td><td>8 GiB (1 x 8 GiB)</td></tr>\n" +
		"</tbody>\n</table>\n" + perfTable +
		"  <tr><td>p5.48xlarge</td><td>2048.00</td><td>192</td><td>4 x NVIDIA H100 GPU</td><td>320 GiB (4 x 80 GiB)</td></tr>\n</tbody>\n</table>"
	out := map[string]accelerator{}

	if !parseAccelerators(page, out) {
		t.Fatal("no accelerator table found")
	}

	want := map[string]accelerator{"p5.48xlarge": {name: "NVIDIA H100 GPU", count: 8, memoryGiB: 80}, "g4ad.xlarge": {name: "AMD Radeon™ Pro V520 GPU", count: 1, memoryGiB: 8}}

	if len(out) != len(want) || out["p5.48xlarge"] != want["p5.48xlarge"] || out["g4ad.xlarge"] != want["g4ad.xlarge"] {
		t.Fatalf("got %+v", out)
	}

	if parseAccelerators("<table><tr><th>Instance type</th><th>Accelerators</th></tr></table>", map[string]accelerator{}) {
		t.Fatal("accepted a table without accelerator memory")
	}
}

func TestFetchDocsFormatChecks(t *testing.T) {
	var many strings.Builder

	many.WriteString(perfTable)

	for i := range minDocAccelerators {
		fmt.Fprintf(&many, "  <tr><td>p9.x%d</td><td>8.00</td><td>2</td><td>1 x NVIDIA T4 GPU</td><td>16 GiB (1 x 16 GiB)</td></tr>\n", i)
	}

	many.WriteString("</tbody>\n</table>\n")

	cases := map[string]struct {
		ac, pg string
		ok     bool
	}{
		"at floor":          {many.String(), perfTable + "</tbody></table>", true},
		"below floor":       {strings.Replace(many.String(), "p9.x0<", "p9.x1<", 1), perfTable + "</tbody></table>", false},
		"page has no table": {many.String(), "# Previous generation\n", false},
	}

	for name, c := range cases {
		dir := t.TempDir()

		for page, body := range map[string]string{"ac.md": c.ac, "pg.md": c.pg} {
			req, _ := http.NewRequest(http.MethodGet, docsBase+page, nil)

			if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		accels, dErr := New(collector.NewReplayClient(dir)).(*Collector).fetchDocs(context.Background())

		if (dErr == nil) != c.ok || (dErr != nil && dErr.Error() != collector.ClassFormat) || (c.ok && len(accels) != minDocAccelerators) {
			t.Errorf("%s: %d accelerators, %v", name, len(accels), dErr)
		}
	}
}

// TestRecordedDocs checks the recorded pages: every GPU family documented, the first page winning for a type on both.
func TestRecordedDocs(t *testing.T) {
	accels, dErr := New(collector.NewReplayClient(fixtures)).(*Collector).fetchDocs(context.Background())

	if dErr != nil {
		t.Fatal(dErr)
	}

	want := map[string]*model.Gpu{
		"p6-b200.48xlarge": {Model: "B200", Count: 8, VramGib: 179},
		"g3.4xlarge":       {Model: "M60", Count: 1, VramGib: 8},
		"g6f.4xlarge":      {Model: "L4", Fraction: 0.5, VramGib: 11.18},
		"g5.12xlarge":      {Model: "A10G", Count: 4, VramGib: 22},
	}

	for instance, g := range want {
		if got := accels[instance].gpu(); !proto.Equal(got, g) {
			t.Errorf("%s: got %v", instance, got)
		}
	}

	if a := accels["trn2.48xlarge"]; a.name != "AWS Trainium2 accelerators" || a.count != 16 {
		t.Errorf("trn2.48xlarge: got %+v", a)
	}
}
