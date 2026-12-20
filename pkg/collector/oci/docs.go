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

package oci

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// Columns of the compute shapes documentation's tables, lowercase. Memory is stated in GB ("Memory (GB)", "CPU Memory (GB)",
// "GPU Memory (GB)"), and is taken in GB; a table whose memory column states no unit is not read.
const (
	colShape     = "shape"
	colOCPU      = "ocpu"
	colMemory    = "memory (gb)"
	colCPUMemory = "cpu memory (gb)"
	colGPUMemory = "gpu memory (gb)"
	colDisk      = "local disk"
	colDiskTB    = "local disk (tb)"
	// colRegion is the region code column of the regions page.
	colRegion = "region identifier"
	// The price list's GPU shape table: a shape, its GPUs ("8x NVIDIA H100 80GB Tensor Core") and the price of one GPU per
	// hour, a part number the page fills in from the products API.
	colGPUs     = "gpus"
	colGPUPrice = "gpu price per hour"
	// flexSize ends the name of a flexible shape (VM.Standard.E4.Flex), whose OCPUs and memory are chosen at launch.
	flexSize = "flex"
	// blockStorage is the local disk of a shape without local storage.
	blockStorage = "block storage only"
)

var (
	shapeName  = regexp.MustCompile(`^(VM|BM)\.[A-Za-z0-9][A-Za-z0-9.-]*$`)
	integer    = regexp.MustCompile(`^[0-9]+$`)
	regionCode = regexp.MustCompile(`^[a-z]+-[a-z]+-[0-9]+$`)
	// localDisk is a local disk cell: a size with its unit, optionally a drive count first ("2 x 960 GB NVMe Block storage",
	// "27.2 TB NVMe SSD (4 drives)", "81.6 TB NVMe SSD Storage (12 x 6.8 TB drives)").
	localDisk = regexp.MustCompile(`(?i)^(?:([0-9]+)\s*x\s*)?([0-9]+(?:\.[0-9]+)?)\s*(TB|GB)\b`)
)

// shape is a shape the compute shapes documentation lists. A fixed shape states its OCPUs, memory and local disk; a flexible
// one (VM.Standard.E4.Flex) only its name here.
type shape struct {
	name  string
	fixed bool
	ocpus float64
	// memoryGB is the CPU memory and gpuMemoryGB the total GPU memory, in GB as the docs state them; gpuMemoryGB is 0 when
	// the docs do not state it as a number ("8 x 96 GB").
	memoryGB    float64
	gpuMemoryGB float64
	// storageGB is the local disk in GB; storageKnown is false when the disk cell does not parse.
	storageGB    float64
	storageKnown bool
}

// gpuRow is a row of the price list's GPU shape table: the shape as the page spells it, its GPUs cell and the part number of
// its price per GPU.
type gpuRow struct {
	shape string
	gpus  string
	part  string
}

// parseShapes reads every shape of the compute shapes documentation, keyed by its lowercase name, failing with
// format_changed when fewer than minShapes fixed shapes are found. A shape listed twice keeps its first row.
func parseShapes(page []byte) (map[string]shape, error) {
	all, tErr := tables(page)

	if tErr != nil {
		return nil, tErr
	}

	out := map[string]shape{}
	fixed := 0

	for _, t := range all {
		name, ocpu, memory := t.column(colShape), t.column(colOCPU), t.column(colMemory, colCPUMemory)
		disk, gpuMemory := t.column(colDisk, colDiskTB), t.column(colGPUMemory)

		if name < 0 || ocpu < 0 || memory < 0 {
			continue
		}

		for _, r := range t.rows {
			s := readShape(r.cells, name, ocpu, memory, disk, gpuMemory)
			key := strings.ToLower(s.name)

			if _, seen := out[key]; seen || s.name == "" {
				continue
			}

			out[key] = s

			if s.fixed {
				fixed++
			}
		}
	}

	if fixed < minShapes {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// readShape reads a row of a shape table. A row that does not start with a shape name (a further configuration of the
// shape above it) has no name. A shape is fixed when it is not flexible and states a whole number of OCPUs and its memory.
func readShape(cells []string, name, ocpu, memory, disk, gpuMemory int) shape {
	s := shape{name: firstWord(collector.Cell(cells, name))}

	if !shapeName.MatchString(s.name) {
		return shape{}
	}

	ocpus, memoryGB := collector.Cell(cells, ocpu), collector.Number(collector.Cell(cells, memory))

	if strings.HasSuffix(strings.ToLower(s.name), "."+flexSize) || !integer.MatchString(ocpus) || memoryGB <= 0 {
		return s
	}

	s.fixed, s.ocpus, s.memoryGB = true, collector.Number(ocpus), memoryGB
	s.gpuMemoryGB = collector.Number(collector.Cell(cells, gpuMemory))
	s.storageGB, s.storageKnown = storage(collector.Cell(cells, disk))

	return s
}

// storage parses a local disk cell into GB, in the unit the cell states (TB is 1,000 GB): "Block storage only" is 0, "2 x 960
// GB NVMe" 1,920 and "27.2 TB NVMe SSD (4 drives)" 27,200. It reports false for a cell it cannot read.
func storage(cell string) (float64, bool) {
	if strings.HasPrefix(strings.ToLower(cell), blockStorage) {
		return 0, true
	}

	m := localDisk.FindStringSubmatch(cell)

	if m == nil {
		return 0, false
	}

	unit, _ := collector.ParseUnit(m[3])
	size, count := unit.GB(collector.Number(m[2])), 1.0

	if m[1] != "" {
		count = collector.Number(m[1])
	}

	if size <= 0 || count <= 0 {
		return 0, false
	}

	return size * count, true
}

// parseRegions returns the region codes of the regions page's region table, in page order, failing with parse_error on a
// code that is not one and with format_changed when fewer than minRegions are listed.
func parseRegions(page []byte) ([]string, error) {
	all, tErr := tables(page)

	if tErr != nil {
		return nil, tErr
	}

	var out []string
	seen := map[string]bool{}

	for _, t := range all {
		id := t.column(colRegion)

		if id < 0 {
			continue
		}

		for _, r := range t.rows {
			region := strings.ToLower(collector.Cell(r.cells, id))

			if !regionCode.MatchString(region) {
				return nil, collector.Fail(collector.ClassParse)
			}

			if !seen[region] {
				seen[region] = true
				out = append(out, region)
			}
		}
	}

	if len(out) < minRegions {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// parseGPURows returns the rows of the price list's GPU shape tables that name one part number, failing with
// format_changed when fewer than minGPURows are found. Rows without a part number (section headings, the legacy table's
// repeats) are skipped.
func parseGPURows(page []byte) ([]gpuRow, error) {
	all, tErr := tables(page)

	if tErr != nil {
		return nil, tErr
	}

	var out []gpuRow

	for _, t := range all {
		name, gpus, price := t.column(colShape), t.column(colGPUs), t.column(colGPUPrice)

		if name < 0 || gpus < 0 || price < 0 {
			continue
		}

		for _, r := range t.rows {
			if part := single(r.parts); part != "" {
				out = append(out, gpuRow{shape: firstWord(collector.Cell(r.cells, name)), gpus: collector.Cell(r.cells, gpus), part: part})
			}
		}
	}

	if len(out) < minGPURows {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// single returns the part number every element of a row names, or "" when the row names none or several.
func single(parts []string) string {
	if len(parts) == 0 {
		return ""
	}

	for _, p := range parts {
		if p != parts[0] {
			return ""
		}
	}

	return parts[0]
}

// shapeCount is the number a shape name ends with, the GPU count of a GPU shape (BM.GPU.H100.8), or 0.
func shapeCount(name string) int64 {
	i := strings.LastIndex(name, ".")
	n, pErr := strconv.ParseInt(name[i+1:], 10, 32)

	if pErr != nil {
		return 0
	}

	return n
}
