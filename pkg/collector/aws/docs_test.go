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
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

const batchTable = "|  Instance type  |  GPUs  |  GPU memory  |  vCPUs  |  Memory  |  Network bandwidth  | \n| --- | --- | --- | --- | --- | --- | \n"

const familyLine = "+ [Amazon EC2 %s Instances](https://aws.amazon.com/ec2/instance-types/%s/) have up to 8 NVIDIA Tesla V100 GPUs.\n"

const perfTable = "<table>\n<thead>\n  <tr><th>Instance type</th><th>Memory (GiB)</th><th>vCPUs</th><th>Accelerators</th><th>Accelerator memory</th></tr>\n</thead>\n<tbody>\n"

func TestParseAccelerator(t *testing.T) {
	cases := []struct {
		desc, mem string
		want      accelerator
		ok        bool
	}{
		{"8 x NVIDIA H100 GPU", "640 GiB (8 x 80 GiB)", accelerator{name: "NVIDIA H100 GPU", count: 8, memoryGB: gib(80)}, true},
		{"0.125 x NVIDIA L4 GPU", "2.79 GiB", accelerator{name: "NVIDIA L4 GPU", count: 0.125, memoryGB: gib(2.79)}, true},
		// each size is converted from its stated unit: GiB to GB, GB as is
		{"8 x NVIDIA Rubin GPU", "2,016 GB (8 x 252 GB)", accelerator{name: "NVIDIA Rubin GPU", count: 8, memoryGB: 252}, true},
		{"4 x NVIDIA Rubin GPU", "1,152 GB", accelerator{name: "NVIDIA Rubin GPU", count: 4, memoryGB: 288}, true},
		{"8 x NVIDIA H200 GPU", "1128 GiB (8 x 141 GiB)", accelerator{name: "NVIDIA H200 GPU", count: 8, memoryGB: gib(141)}, true},
		{"1 x NVIDIA T4 GPU", "16 Gb", accelerator{name: "NVIDIA T4 GPU", count: 1}, true},
		{"4 x NVIDIA L4 GPU", "88 GiB", accelerator{name: "NVIDIA L4 GPU", count: 4, memoryGB: gib(22)}, true},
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
		{accelerator{name: "NVIDIA H100 GPU", count: 8, memoryGB: gib(80)}, &model.Gpu{Model: "H100", Count: 8, VramGb: gib(80)}},
		{accelerator{name: "AMD Radeon Pro V520 GPU", count: 2, memoryGB: gib(8)}, &model.Gpu{Model: "V520", Count: 2, VramGb: gib(8)}},
		// form factor, architecture and product line are not part of the model, as the other collectors publish it
		{accelerator{name: "NVIDIA RTX PRO Server 6000 GPU", count: 1, memoryGB: gib(96)}, &model.Gpu{Model: "RTX PRO 6000", Count: 1, VramGb: gib(96)}},
		{accelerator{name: "NVIDIA RTX PRO 6000 Blackwell Server Edition", count: 1, memoryGB: gib(96)}, &model.Gpu{Model: "RTX PRO 6000", Count: 1, VramGb: gib(96)}},
		{accelerator{name: "NVIDIA L40S Tensor Core", count: 1, memoryGB: gib(48)}, &model.Gpu{Model: "L40S", Count: 1, VramGb: gib(48)}},
		{accelerator{name: "NVIDIA Blackwell GB200", count: 4, memoryGB: gib(185)}, &model.Gpu{Model: "GB200", Count: 4, VramGb: gib(185)}},
		{accelerator{name: "NVIDIA L4 GPU", count: 0.5, memoryGB: gib(11.18)}, &model.Gpu{Model: "L4", Fraction: 0.5, VramGb: gib(11.18)}},
		{accelerator{name: "AMD Radeon™ Pro V520 GPU", count: 1, memoryGB: gib(8)}, &model.Gpu{Model: "V520", Count: 1, VramGb: gib(8)}},
		{accelerator{name: "NVIDIA Tesla V100", count: 1, memoryGB: gib(16)}, &model.Gpu{Model: "V100", Count: 1, VramGb: gib(16)}},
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

// gib is n GiB in GB, as sizeGB converts the guides' GiB.
var gib = collector.GiB.GB

func TestSizeGB(t *testing.T) {
	cases := map[string]float64{"80 GiB": 85.89934592, "2.79 GiB": 2.99573968896, "1,128 GiB": 1211.180777472, "141 GiB": 151.397597184, "252 GB": 252, "288 GB": 288, "1 GB": 1, "1.5 TiB": 1649.267441664, "16 Gb": 0, "16 gib": 0, "16": 0, "": 0}

	for in, want := range cases {
		if got := sizeGB(sizeRe.FindStringSubmatch(in), 1); got != want {
			t.Errorf("sizeGB(%q) = %v", in, got)
		}
	}

	if got := sizeGB(sizeRe.FindStringSubmatch("1.5 TiB"), 16); got != 103.079215104 {
		t.Errorf("sizeGB(1.5 TiB, 16) = %v", got)
	}
}

func TestParseBatchGPUs(t *testing.T) {
	page := "intro\n| Instance type | vCPUs |\n| --- | --- |\n| m5.large | 2 |\n\n" + batchTable +
		"| p3.8xlarge | 4 | 64 GiB | 32 | 244 GiB | 10 Gbps |\n" +
		"| p2.16xlarge | 16 | 192 GiB | 64 | 732 GiB | 20 Gbps |\n" +
		"| trn2.48xlarge | 16 | 1.5 TiB | 192 | 2 TiB | 3.2 Tbps |\n" +
		"| x9.large | 2 | 48 GB | 8 | 32 GiB | 10 Gbps |\n" +
		"| p3.8xlarge | 2 | 32 GiB | 32 | 244 GiB | 10 Gbps |\n" +
		"| g9.xlarge | 0 | 16 GiB | 4 | 16 GiB | 10 Gbps |\n" +
		"| g9.2xlarge | 1 | 16 Gbps | 4 | 16 GiB | 10 Gbps |\n" +
		"| g6.16.xlarge | 1 | 24 GiB | 64 | 256 GiB | 25 Gbps |\n" +
		"\n**Note**\n| g9.4xlarge | 1 | 16 GiB | 4 | 16 GiB | 10 Gbps |\n"
	want := map[string]accelerator{"p3.8xlarge": {count: 4, memoryGB: gib(16)}, "p2.16xlarge": {count: 16, memoryGB: gib(12)}, "trn2.48xlarge": {count: 16, memoryGB: gib(96)}, "x9.large": {count: 2, memoryGB: 24}}

	if got := parseBatchGPUs(page); !maps.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestParseFamilyGPUs(t *testing.T) {
	page := "# Recommended GPU Instances\n\n" +
		"+ [Amazon EC2 P3 Instances](https://aws.amazon.com/ec2/instance-types/p3/) have up to 8 NVIDIA Tesla V100 GPUs.\n" +
		"+ [Amazon EC2 P6e-GB200 Instances](https://aws.amazon.com/ec2/instance-types/p6/) have up to 4 NVIDIA Blackwell GB200 GPUs. \n" +
		"+ [Amazon EC2 P3 Instances](https://aws.amazon.com/ec2/instance-types/p3/) have up to 4 NVIDIA Tesla K80 GPUs.\n" +
		"+ [Amazon EC2 G5g Instances](https://aws.amazon.com/ec2/instance-types/g5g/) have Arm64-based [AWS Graviton2 processors](https://aws.amazon.com/ec2/graviton/).\n" +
		"See [Amazon EC2 G4 Instances](https://aws.amazon.com/ec2/instance-types/g4/) have up to 4 NVIDIA T4 GPUs.\n"
	want := map[string]familyGPU{"p3": {name: "NVIDIA Tesla V100", maxCount: 8}, "p6e-gb200": {name: "NVIDIA Blackwell GB200", maxCount: 4}}

	if got := parseFamilyGPUs(page); !maps.Equal(got, want) {
		t.Fatalf("got %+v", got)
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

	want := map[string]accelerator{"p5.48xlarge": {name: "NVIDIA H100 GPU", count: 8, memoryGB: gib(80)}, "g4ad.xlarge": {name: "AMD Radeon™ Pro V520 GPU", count: 1, memoryGB: gib(8)}}

	if len(out) != len(want) || out["p5.48xlarge"] != want["p5.48xlarge"] || out["g4ad.xlarge"] != want["g4ad.xlarge"] {
		t.Fatalf("got %+v", out)
	}

	if parseAccelerators("<table><tr><th>Instance type</th><th>Accelerators</th></tr></table>", map[string]accelerator{}) {
		t.Fatal("accepted a table without accelerator memory")
	}
}

// docsSite is the four documentation pages fetchDocs reads, served from a temporary directory; an empty page is missing.
type docsSite struct {
	ac, pg, batch, families string
}

func (d docsSite) fetch(t *testing.T) (map[string]accelerator, error) {
	t.Helper()

	dir := t.TempDir()

	for rawURL, body := range map[string]string{docsBase + acceleratedPage: d.ac, docsBase + previousPage: d.pg, batchGPUsURL: d.batch, familyGPUsURL: d.families} {
		req, _ := http.NewRequest(http.MethodGet, rawURL, nil)

		if body == "" {
			continue
		}

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return New(collector.NewReplayClient(dir)).(*Collector).fetchDocs(context.Background())
}

// fallbackSite is a site at every floor: the accelerated computing page documents minDocAccelerators p9 types, the previous
// generation page p8.xlarge, the Batch table p9 types (already documented), p3.8xlarge and p2.xlarge, and the family list
// names P3 (p2 is named by productFamilies).
func fallbackSite() docsSite {
	var ac, batch, families strings.Builder

	ac.WriteString(perfTable)
	batch.WriteString(batchTable)

	for i := range minDocAccelerators {
		fmt.Fprintf(&ac, "  <tr><td>p9.x%d</td><td>8.00</td><td>2</td><td>1 x NVIDIA T4 GPU</td><td>16 GiB (1 x 16 GiB)</td></tr>\n", i)
	}

	for i := range minBatchGPUs - 2 {
		fmt.Fprintf(&batch, "| p9.x%d | 2 | 32 GiB | 8 | 61 GiB | 10 Gbps |\n", i)
	}

	for i := range minFamilyGPUs - 1 {
		fmt.Fprintf(&families, familyLine, fmt.Sprintf("Q%d", i), fmt.Sprintf("q%d", i))
	}

	ac.WriteString("</tbody>\n</table>\n")
	batch.WriteString("| p3.8xlarge | 4 | 64 GiB | 32 | 244 GiB | 10 Gbps |\n| p2.xlarge | 1 | 12 GiB | 4 | 61 GiB | High |\n")
	fmt.Fprintf(&families, familyLine, "P3", "p3")
	pg := perfTable + "  <tr><td>p8.xlarge</td><td>8.00</td><td>2</td><td>1 x NVIDIA T4 GPU</td><td>16 GiB (1 x 16 GiB)</td></tr>\n</tbody></table>"

	return docsSite{ac.String(), pg, batch.String(), families.String()}
}

// TestFetchDocsFormatChecks fails the source on any problem with the accelerated computing page, and skips the previous
// generation page and the fallback guides when they cannot be read or parsed.
func TestFetchDocsFormatChecks(t *testing.T) {
	failures := map[string]struct {
		edit func(d *docsSite)
		want string
	}{
		"ac has no table": {func(d *docsSite) { d.ac = "# Accelerated computing\n" }, collector.ClassFormat},
		"ac below floor":  {func(d *docsSite) { d.ac = strings.Replace(d.ac, "p9.x0<", "p9.x1<", 1) }, collector.ClassFormat},
		"ac missing":      {func(d *docsSite) { d.ac = "" }, "http_status 404"},
	}
	all := []string{"p9.x0", "p8.xlarge", "p3.8xlarge", "p2.xlarge"}
	optional := map[string]struct {
		edit    func(d *docsSite)
		without []string
	}{
		"pg has no table":      {func(d *docsSite) { d.pg = "# Previous generation\n" }, []string{"p8.xlarge"}},
		"pg missing":           {func(d *docsSite) { d.pg = "" }, []string{"p8.xlarge"}},
		"batch below floor":    {func(d *docsSite) { d.batch = strings.Replace(d.batch, "| p9.x0 |", "| p9.x1 |", 1) }, []string{"p3.8xlarge", "p2.xlarge"}},
		"batch header changed": {func(d *docsSite) { d.batch = strings.Replace(d.batch, "GPU memory", "GPU memory (GB)", 1) }, []string{"p3.8xlarge", "p2.xlarge"}},
		"batch missing":        {func(d *docsSite) { d.batch = "" }, []string{"p3.8xlarge", "p2.xlarge"}},
		// productFamilies still name p2 without the family list
		"families below floor": {func(d *docsSite) { d.families = strings.Replace(d.families, "EC2 Q0 ", "EC2 Q1 ", 1) }, []string{"p3.8xlarge"}},
		"family list reworded": {func(d *docsSite) { d.families = strings.ReplaceAll(d.families, "have up to", "feature up to") }, []string{"p3.8xlarge"}},
		"families missing":     {func(d *docsSite) { d.families = "" }, []string{"p3.8xlarge"}},
	}

	if accels, dErr := fallbackSite().fetch(t); dErr != nil || len(accels) != minDocAccelerators+3 {
		t.Fatalf("at floors: %d accelerators, %v", len(accels), dErr)
	}

	for name, c := range failures {
		d := fallbackSite()
		c.edit(&d)

		if accels, dErr := d.fetch(t); dErr == nil || dErr.Error() != c.want {
			t.Errorf("%s: %d accelerators, %v", name, len(accels), dErr)
		}
	}

	for name, c := range optional {
		d := fallbackSite()
		c.edit(&d)
		accels, dErr := d.fetch(t)

		if dErr != nil || len(accels) != minDocAccelerators+3-len(c.without) {
			t.Errorf("%s: %d accelerators, %v", name, len(accels), dErr)

			continue
		}

		for _, instance := range all {
			if _, got := accels[instance]; got == slices.Contains(c.without, instance) {
				t.Errorf("%s: %s documented %v", name, instance, got)
			}
		}
	}
}

// TestFetchDocsFallback fills a GPU instance type the instance type pages lack from the Batch table and the family list or
// productFamilies, only for a family named exactly and a count within its maximum, and never overrides the instance type
// pages.
func TestFetchDocsFallback(t *testing.T) {
	d := fallbackSite()
	d.batch += "| p3.32xlarge | 16 | 256 GiB | 128 | 976 GiB | 50 Gbps |\n| p3dn.24xlarge | 8 | 256 GiB | 96 | 768 GiB | 100 Gbps |\n| p9.x0 | 2 | 32 GiB | 8 | 61 GiB | 10 Gbps |\n| g3s.xlarge | 2 | 16 GiB | 8 | 61 GiB | 10 Gbps |\n| p2.16xlarge | 16 | 192 GiB | 64 | 732 GiB | 20 Gbps |\n"
	accels, dErr := d.fetch(t)

	if dErr != nil {
		t.Fatal(dErr)
	}

	want := map[string]*model.Gpu{"p3.8xlarge": {Model: "V100", Count: 4, VramGb: gib(16)}, "p9.x0": {Model: "T4", Count: 1, VramGb: gib(16)}, "p2.xlarge": {Model: "K80", Count: 1, VramGb: gib(12)}, "p2.16xlarge": {Model: "K80", Count: 16, VramGb: gib(12)}, "p3.32xlarge": nil, "p3dn.24xlarge": nil, "g3s.xlarge": nil}

	for instance, g := range want {
		if got := accels[instance].gpu(); !proto.Equal(got, g) {
			t.Errorf("%s: got %v", instance, got)
		}
	}
}

// TestRecordedDocs checks the recorded pages: every GPU family documented, the first page winning for a type on both, GiB
// converted to GB and GB kept as stated, and the GPU instance types only the Batch and Deep Learning AMI guides describe.
func TestRecordedDocs(t *testing.T) {
	accels, dErr := New(collector.NewReplayClient(fixtures)).(*Collector).fetchDocs(context.Background())

	if dErr != nil {
		t.Fatal(dErr)
	}

	want := map[string]*model.Gpu{
		"p6-b200.48xlarge":  {Model: "B200", Count: 8, VramGb: gib(179)},
		"p5e.48xlarge":      {Model: "H200", Count: 8, VramGb: gib(141)},
		"p7-rubin.48xlarge": {Model: "Rubin", Count: 8, VramGb: 252},
		"g3.4xlarge":        {Model: "M60", Count: 1, VramGb: gib(8)},
		"g6f.4xlarge":       {Model: "L4", Fraction: 0.5, VramGb: gib(11.18)},
		"g5.12xlarge":       {Model: "A10G", Count: 4, VramGb: gib(22)},
		"p3dn.24xlarge":     {Model: "V100", Count: 8, VramGb: gib(32)},
		"p3.2xlarge":        {Model: "V100", Count: 1, VramGb: gib(16)},
		"p3.8xlarge":        {Model: "V100", Count: 4, VramGb: gib(16)},
		"p3.16xlarge":       {Model: "V100", Count: 8, VramGb: gib(16)},
		"g7e.2xlarge":       {Model: "RTX PRO 6000", Count: 1, VramGb: gib(96)},
		// the Batch table and productFamilies
		"p2.xlarge":   {Model: "K80", Count: 1, VramGb: gib(12)},
		"p2.16xlarge": {Model: "K80", Count: 16, VramGb: gib(12)},
		"g3s.xlarge":  {Model: "M60", Count: 1, VramGb: gib(8)},
		// no guide describes g7.metal; productGPUs covers it
		"g7.metal": nil,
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
