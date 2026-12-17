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
	"html"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Accelerators come from the EC2 instance type documentation, which serves each page as Markdown too: the "Performance
// specifications" table of the accelerated computing and previous generation pages gives each type's accelerators
// ("8 x NVIDIA H100 GPU", "0.125 x NVIDIA L4 GPU") and accelerator memory ("640 GiB (8 x 80 GiB)", "2.79 GiB").
//
// GPU instance types those pages leave out (p3, still sold) fall back to two other AWS guides that serve Markdown: the AWS
// Batch "Run GPU jobs" table gives each type's GPU count and total GPU memory ("| p3.8xlarge | 4 | 64 GiB |"), and the Deep
// Learning AMI "Recommended GPU Instances" list names each family's GPU ("Amazon EC2 P3 Instances have up to 8 NVIDIA Tesla
// V100 GPUs"). A type is filled from them only when the list names its exact family (p3, not p3dn or g3s).
const (
	docsBase      = "https://docs.aws.amazon.com/ec2/latest/instancetypes/"
	batchGPUsURL  = "https://docs.aws.amazon.com/batch/latest/userguide/gpu-jobs.md"
	familyGPUsURL = "https://docs.aws.amazon.com/dlami/latest/devguide/gpu.md"
	maxDocBytes   = 1 << 20
	// Sanity floors: today the two instance type pages document accelerators for 99 instance types, the Batch table lists
	// 85 types and the Deep Learning AMI list names the GPUs of 13 families.
	minDocAccelerators = 60
	minBatchGPUs       = 40
	minFamilyGPUs      = 8
)

// docPages are the accelerated computing and previous generation pages; a type documented by both keeps the first.
var docPages = []string{"ac.md", "pg.md"}

// productGPUs are GPU instance types that none of the guides above describe, as AWS's own instance type pages state them. P2
// and G3 are retired pages (they now redirect), read from the Internet Archive; G7 states g7.metal only on its product page.
// An entry applies only while the type's vCPU count still matches it, so a changed type is dropped rather than mislabelled.
//   - P2, https://web.archive.org/web/20221206121306/https://aws.amazon.com/ec2/instance-types/p2/: "up to 16 NVIDIA K80
//     GPUs … with a combined 192 GB of GPU memory"; p2.xlarge 1 GPU and 4 vCPUs, p2.8xlarge 8 and 32, p2.16xlarge 16 and 64.
//   - G3, https://web.archive.org/web/20230204190756/https://aws.amazon.com/ec2/instance-types/g3/: "NVIDIA Tesla M60 GPUs,
//     each with … 8 GiB of GPU memory"; g3s.xlarge 1 GPU and 4 vCPUs.
//   - G7, https://aws.amazon.com/ec2/instance-types/g7/ (read 2026-12-17): "NVIDIA RTX PRO 4500 Blackwell Server Edition
//     GPUs … with 32 GB memory per GPU"; g7.metal 8 GPUs and 192 vCPUs.
var productGPUs = map[string]productGPU{
	"p2.xlarge":   {accelerator{name: "K80", count: 1, memoryGiB: 12}, 4},
	"p2.8xlarge":  {accelerator{name: "K80", count: 8, memoryGiB: 12}, 32},
	"p2.16xlarge": {accelerator{name: "K80", count: 16, memoryGiB: 12}, 64},
	"g3s.xlarge":  {accelerator{name: "M60", count: 1, memoryGiB: 8}, 4},
	"g7.metal":    {accelerator{name: "RTX PRO 4500", count: 8, memoryGiB: 32}, 192},
}

// size matches a size and its unit as the guides label GPU memory: "80 GiB", "2,016 GB", "1.5 TiB".
const size = `([0-9][0-9,]*(?:\.[0-9]+)?)\s*(GiB|GB|TiB)`

var (
	tableRe   = regexp.MustCompile(`(?s)<table>(.*?)</table>`)
	rowRe     = regexp.MustCompile(`(?s)<tr>(.*?)</tr>`)
	cellRe    = regexp.MustCompile(`(?s)<t[hd][^>]*>(.*?)</t[hd]>`)
	supRe     = regexp.MustCompile(`(?s)<sup>.*?</sup>`)
	tagRe     = regexp.MustCompile(`<[^>]*>`)
	accelRe   = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*x\s+(\S.*)$`)
	perUnitRe = regexp.MustCompile(`\(\s*[0-9]+\s*x\s*` + size + `\s*\)`)
	totalRe   = regexp.MustCompile(`^` + size + `\b`)
	sizeRe    = regexp.MustCompile(`^` + size + `$`)
	countRe   = regexp.MustCompile(`^[1-9][0-9]*$`)
	familyRe  = regexp.MustCompile(`(?m)^\+ \[Amazon EC2 ([A-Za-z0-9-]+) Instances\]\([^)]*\) have up to ([1-9][0-9]*) (\S.*?) GPUs\.[ \t]*$`)
	gpuNoise  = regexp.MustCompile(`(?i)\b(nvidia|amd|tesla|gpus?)\b|™`)
)

// accelerator is what the documentation says about an instance type's accelerators. memoryGiB is per accelerator, or of
// the partition when count is below 1, in GiB (see toGiB).
type accelerator struct {
	name      string
	count     float64
	memoryGiB float64
}

// productGPU is a productGPUs entry: the accelerators of an instance type and the vCPU count they were stated for.
type productGPU struct {
	accelerator
	vcpu float64
}

// productAccelerator returns the productGPUs entry of an instance type the guides do not document, when its vCPU count matches.
func productAccelerator(instance string, vcpu float64) (accelerator, bool) {
	if p, ok := productGPUs[instance]; ok && p.vcpu == vcpu {
		return p.accelerator, true
	}

	return accelerator{}, false
}

// familyGPU is the GPU of an instance family and the largest GPU count of its types, as the Deep Learning AMI list says.
type familyGPU struct {
	name     string
	maxCount float64
}

// fetchDocs returns the accelerators of every documented instance type, then of the GPU instance types the Batch and Deep
// Learning AMI guides describe and the instance type pages do not. It fails with format_changed when a page has no
// accelerator table, or a page documents implausibly few types or families.
func (c *Collector) fetchDocs(ctx context.Context) (map[string]accelerator, error) {
	out := map[string]accelerator{}

	for _, page := range docPages {
		b, gErr := c.client.GetBytes(ctx, docsBase+page, nil, maxDocBytes)

		if gErr != nil {
			return nil, gErr
		}

		if !parseAccelerators(string(b), out) {
			return nil, collector.Fail(collector.ClassFormat)
		}
	}

	if len(out) < minDocAccelerators {
		return nil, collector.Fail(collector.ClassFormat)
	}

	batch, bErr := c.client.GetBytes(ctx, batchGPUsURL, nil, maxDocBytes)

	if bErr != nil {
		return nil, bErr
	}

	sizes := parseBatchGPUs(string(batch))

	if len(sizes) < minBatchGPUs {
		return nil, collector.Fail(collector.ClassFormat)
	}

	list, fErr := c.client.GetBytes(ctx, familyGPUsURL, nil, maxDocBytes)

	if fErr != nil {
		return nil, fErr
	}

	families := parseFamilyGPUs(string(list))

	if len(families) < minFamilyGPUs {
		return nil, collector.Fail(collector.ClassFormat)
	}

	for instance, a := range sizes {
		family, _, _ := strings.Cut(instance, ".")
		f, named := families[family]

		if _, documented := out[instance]; documented || !named || a.count > f.maxCount {
			continue
		}

		a.name = f.name
		out[instance] = a
	}

	return out, nil
}

// parseAccelerators adds the accelerators of each table with an instance type, accelerators and accelerator memory column to
// out, keeping a type's first entry, and reports whether the page has such a table.
func parseAccelerators(page string, out map[string]accelerator) bool {
	found := false

	for _, t := range tableRe.FindAllStringSubmatch(page, -1) {
		rows := rowRe.FindAllStringSubmatch(t[1], -1)

		if len(rows) == 0 {
			continue
		}

		header := cells(rows[0][1])
		typeCol, countCol, memCol := column(header, "instance type"), column(header, "accelerators"), column(header, "accelerator memory")

		if typeCol != 0 || countCol < 0 || memCol < 0 {
			continue
		}

		found = true

		// Family rows ("DL1") span the table in one cell and are skipped by the cell count.
		for _, r := range rows[1:] {
			cs := cells(r[1])

			if len(cs) != len(header) {
				continue
			}

			if _, seen := out[cs[typeCol]]; seen {
				continue
			}

			if a, ok := parseAccelerator(cs[countCol], cs[memCol]); ok {
				out[cs[typeCol]] = a
			}
		}
	}

	return found
}

// parseAccelerator parses "8 x NVIDIA H100 GPU" and "640 GiB (8 x 80 GiB)", or "0.125 x NVIDIA L4 GPU" and "2.79 GiB".
// A type without accelerators ("✗ No") is not ok.
func parseAccelerator(desc string, mem string) (accelerator, bool) {
	m := accelRe.FindStringSubmatch(desc)

	if m == nil {
		return accelerator{}, false
	}

	count := number(m[1])

	if count <= 0 {
		return accelerator{}, false
	}

	a := accelerator{name: strings.TrimSpace(m[2]), count: count}

	if pm := perUnitRe.FindStringSubmatch(mem); pm != nil {
		a.memoryGiB = toGiB(pm)
	} else if tm := totalRe.FindStringSubmatch(strings.TrimSpace(mem)); tm != nil {
		a.memoryGiB = toGiB(tm)

		if count > 1 {
			a.memoryGiB = round(a.memoryGiB / count)
		}
	}

	return a, true
}

// parseBatchGPUs returns the GPU count and per-GPU memory of each row of the Batch guide's Markdown table headed
// "Instance type | GPUs | GPU memory", whose memory is the instance's total. A row whose count or memory does not parse is
// left out; a type listed twice keeps its first row.
func parseBatchGPUs(page string) map[string]accelerator {
	out := map[string]accelerator{}
	inTable := false

	for _, line := range strings.Split(page, "\n") {
		cs := markdownCells(line)

		switch {
		case len(cs) < 3:
			inTable = false
		case column(cs, "instance type") == 0 && column(cs, "gpus") == 1 && column(cs, "gpu memory") == 2:
			inTable = true
		case inTable && instanceType.MatchString(cs[0]) && countRe.MatchString(cs[1]):
			count, total := number(cs[1]), toGiB(sizeRe.FindStringSubmatch(cs[2]))

			if _, seen := out[cs[0]]; !seen && total > 0 {
				out[cs[0]] = accelerator{count: count, memoryGiB: round(total / count)}
			}
		}
	}

	return out
}

// parseFamilyGPUs returns the GPU each line of the Deep Learning AMI list names, by lowercase family ("p3"); a family
// listed twice keeps its first line.
func parseFamilyGPUs(page string) map[string]familyGPU {
	out := map[string]familyGPU{}

	for _, m := range familyRe.FindAllStringSubmatch(page, -1) {
		family := strings.ToLower(m[1])

		if _, seen := out[family]; !seen {
			out[family] = familyGPU{name: m[3], maxCount: number(m[2])}
		}
	}

	return out
}

// toGiB returns a size match (number, unit) in GiB, or 0 for no match. GPU memory is recorded as the vendor states it, as
// every collector records it: capacities are marketed in binary units (an "80 GB" H100 has 80 GiB), and the guides label
// one quantity either way (the H200's "141 GiB", the Rubin's "288 GB"), so GB and GiB are both read as GiB, with no decimal
// GB-to-GiB conversion. Only a binary unit of another scale is normalized: TiB times 1,024.
func toGiB(m []string) float64 {
	if m == nil {
		return 0
	}

	n := number(m[1])

	if m[2] == "TiB" {
		return n * 1024
	}

	return n
}

// round rounds to hundredths.
func round(f float64) float64 {
	return math.Round(f*100) / 100
}

// gpu returns the GPU of an instance type, or nil when the type has no documented accelerator or a count that is neither a
// whole number nor a partition of one GPU.
func (a accelerator) gpu() *model.Gpu {
	gpuModel := strings.Join(strings.Fields(gpuNoise.ReplaceAllString(a.name, " ")), " ")

	switch {
	case a.count <= 0 || gpuModel == "":
		return nil
	case a.count < 1:
		return &model.Gpu{Model: gpuModel, Fraction: a.count, VramGib: a.memoryGiB}
	case a.count != float64(int32(a.count)):
		return nil
	}

	return &model.Gpu{Model: gpuModel, Count: int32(a.count), VramGib: a.memoryGiB}
}

// cells returns the cells of a table row as text, without footnote markers.
func cells(rowHTML string) []string {
	var out []string

	for _, m := range cellRe.FindAllStringSubmatch(rowHTML, -1) {
		text := tagRe.ReplaceAllString(supRe.ReplaceAllString(m[1], ""), " ")
		out = append(out, strings.Join(strings.Fields(html.UnescapeString(text)), " "))
	}

	return out
}

// markdownCells returns the trimmed cells of a Markdown table line ("| a | b |"), or nil for any other line.
func markdownCells(line string) []string {
	s := strings.TrimSpace(line)

	if len(s) < 2 || s[0] != '|' || s[len(s)-1] != '|' {
		return nil
	}

	out := strings.Split(s[1:len(s)-1], "|")

	for i, c := range out {
		out[i] = strings.TrimSpace(c)
	}

	return out
}

// column returns the index of the header equal to name, ignoring case, or -1.
func column(header []string, name string) int {
	for i, h := range header {
		if strings.EqualFold(h, name) {
			return i
		}
	}

	return -1
}

// number parses "1,152" or "2.79"; anything else is 0.
func number(s string) float64 {
	f, pErr := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 64)

	if pErr != nil || f < 0 {
		return 0
	}

	return f
}
