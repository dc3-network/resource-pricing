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

package gcp

import (
	"regexp"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// GPU memory comes from Google's GPU machine types documentation, which docs.cloud.google.com serves as Markdown. Each GPU
// machine series has a table of its machine types with their GPU count and the GPU memory of the whole machine type, in GB
// as Google states it ("GPU memory (GB HBM3)"); the memory of one GPU, the total over the count, is recorded as given:
//
//	| Machine type | vCPU count | ... | NVIDIA H100 GPU count | GPU memory (GB HBM3) |
//	| `a3-highgpu-1g` | 26 | ... | 1 | 80 |
//	|---|---|---|---|---|
//
// The GPU price tables of the pricing pages name the model alone ("Nvidia A100" for both the 40 GB and the 80 GB part), and
// give no memory for the models of the accelerator-optimized A series, so the documentation is read by machine type.
const (
	docsHost   = "docs.cloud.google.com"
	gpuDocsURL = "https://" + docsHost + "/compute/docs/gpus.md.txt"
	// maxDocBytes bounds the documentation page with headroom; it is about 50 KB.
	maxDocBytes = 1 << 20
	// minDocTypes catches a change of format: today the tables document 35 GPU machine types.
	minDocTypes = 25
)

var (
	docHeaderNoise = regexp.MustCompile(`[^a-z0-9 ]+`)
	docSeparator   = regexp.MustCompile(`^[|:\- ]+$`)
)

// gpuDoc is what the documentation says about one machine type's GPUs.
type gpuDoc struct {
	// count is the GPU count, or the share of one GPU for a partition such as "1/8".
	count float64
	// vram is the memory of one GPU, in GB as Google states it.
	vram float64
}

// parseGPUDocs returns the documented GPUs of each machine type, by machine type. A machine type keeps the values of its
// first row. Too few machine types fail with format_changed.
func parseGPUDocs(md []byte) (map[string]gpuDoc, error) {
	docs := map[string]gpuDoc{}
	inTable, count, memory := false, -1, -1

	for _, line := range strings.Split(string(md), "\n") {
		line = strings.TrimSpace(line)

		if !strings.HasPrefix(line, "|") {
			inTable = false

			continue
		}

		if docSeparator.MatchString(line) {
			continue
		}

		cells := docCells(line)

		if !inTable {
			inTable = true
			count, memory = docColumns(cells)

			continue
		}

		if count < 0 || memory < 0 {
			continue
		}

		sku := strings.Trim(docCell(cells, 0), "`")
		n := quantity(docCell(cells, count))
		total := number(docCell(cells, memory))

		if _, seen := docs[sku]; seen || !machineType.MatchString(sku) || n <= 0 || total <= 0 {
			continue
		}

		docs[sku] = gpuDoc{count: n, vram: total / n}
	}

	if len(docs) < minDocTypes {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return docs, nil
}

// docColumns returns the indexes of the GPU count and GPU memory columns of a table header whose first column is the machine
// type, or -1 for a column it lacks.
func docColumns(header []string) (int, int) {
	count, memory := -1, -1

	if !strings.EqualFold(docCell(header, 0), "machine type") {
		return count, memory
	}

	for i, h := range header {
		name := strings.Join(strings.Fields(docHeaderNoise.ReplaceAllString(strings.ToLower(h), " ")), " ")

		switch {
		case count < 0 && strings.HasSuffix(name, "gpu count"):
			count = i
		case memory < 0 && strings.HasPrefix(name, "gpu memory gb"):
			memory = i
		}
	}

	return count, memory
}

// docCells splits a table row into its cells, trimmed; a cell's Markdown is kept.
func docCells(line string) []string {
	cells := strings.Split(strings.Trim(line, "|"), "|")

	for i, c := range cells {
		cells[i] = strings.TrimSpace(c)
	}

	return cells
}

func docCell(cells []string, i int) string {
	if i < 0 || i >= len(cells) {
		return ""
	}

	return cells[i]
}
