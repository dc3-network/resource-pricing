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
	"regexp"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Accelerators come from the EC2 instance type documentation, which serves each page as Markdown too: the "Performance
// specifications" table of the accelerated computing and previous generation pages gives each type's accelerators
// ("8 x NVIDIA H100 GPU", "0.125 x NVIDIA L4 GPU") and accelerator memory ("640 GiB (8 x 80 GiB)", "2.79 GiB").
const (
	docsBase    = "https://docs.aws.amazon.com/ec2/latest/instancetypes/"
	maxDocBytes = 1 << 20
	// Sanity floor: today the two pages document accelerators for 99 instance types.
	minDocAccelerators = 60
)

// docPages are the accelerated computing and previous generation pages; a type documented by both keeps the first.
var docPages = []string{"ac.md", "pg.md"}

var (
	tableRe   = regexp.MustCompile(`(?s)<table>(.*?)</table>`)
	rowRe     = regexp.MustCompile(`(?s)<tr>(.*?)</tr>`)
	cellRe    = regexp.MustCompile(`(?s)<t[hd][^>]*>(.*?)</t[hd]>`)
	supRe     = regexp.MustCompile(`(?s)<sup>.*?</sup>`)
	tagRe     = regexp.MustCompile(`<[^>]*>`)
	accelRe   = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*x\s+(\S.*)$`)
	perUnitRe = regexp.MustCompile(`(?i)\(\s*[0-9]+\s*x\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*GI?B\s*\)`)
	totalRe   = regexp.MustCompile(`(?i)^([0-9][0-9,]*(?:\.[0-9]+)?)\s*GI?B\b`)
	gpuNoise  = regexp.MustCompile(`(?i)\b(nvidia|amd|gpus?)\b|™`)
)

// accelerator is what the documentation says about an instance type's accelerators. memoryGiB is per accelerator, or of
// the partition when count is below 1. The documentation spells some sizes in GB and others in GiB for the same quantity
// (the H200's 141 GB is "141 GiB"), so both are read as given.
type accelerator struct {
	name      string
	count     float64
	memoryGiB float64
}

// fetchDocs returns the accelerators of every documented instance type, and fails with format_changed when a page has no
// accelerator table or the pages document implausibly few types.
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
		a.memoryGiB = number(pm[1])
	} else if tm := totalRe.FindStringSubmatch(strings.TrimSpace(mem)); tm != nil {
		a.memoryGiB = number(tm[1])

		if count > 1 {
			a.memoryGiB /= count
		}
	}

	return a, true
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
