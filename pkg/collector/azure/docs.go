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

package azure

import (
	"context"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Instance specs come from Microsoft's VM size documentation, whose source is the public repository
// MicrosoftDocs/azure-compute-docs (CC BY 4.0): each series page has a per-size table of vCPUs and memory, and GPU series
// pages a per-size accelerator table plus a specs include naming the GPU.
const (
	docsRepo    = "MicrosoftDocs/azure-compute-docs"
	docsRoot    = "articles/virtual-machines/sizes"
	contentsAPI = "https://api.github.com/repos/" + docsRepo + "/contents/"
	rawBase     = "https://raw.githubusercontent.com/" + docsRepo + "/main/"
	maxDocBytes = 1 << 20
)

// skippedDirs under docsRoot hold includes, images, or tables of something other than sizes (retirement and migration targets).
var skippedDirs = []string{"includes", "lifecycle", "media", "retirement"}

var (
	sup         = regexp.MustCompile(`(?s)<sup>.*?</sup>`)
	tag         = regexp.MustCompile(`<[^>]*>`)
	link        = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	sizeName    = regexp.MustCompile(`^(Standard|Basic)_[A-Za-z0-9_-]+$`)
	bareSize    = regexp.MustCompile(`^[A-Z][A-Za-z0-9_-]*[0-9][A-Za-z0-9_-]*$`)
	specInclude = regexp.MustCompile(`\[!INCLUDE \[[^\]]*\]\((\./includes/[A-Za-z0-9._-]+-specs\.md)\)\]`)
	gpuMemory   = regexp.MustCompile(`(?i)\(\s*([0-9]+(?:\.[0-9]+)?)\s*GI?B\s*\)`)
	gpuNoise    = regexp.MustCompile(`(?i)\([^)]*\)|\b(nvidia|amd|tesla|pcie|gpus?)\b|™`)
)

// entry is one item of a GitHub contents listing.
type entry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"`
}

// docSizes holds what the documentation says about each size, keyed by lowercase size name.
type docSizes struct {
	base map[string]spec
	gpus map[string]*model.Gpu
}

// githubHeader authenticates GitHub API requests with GITHUB_TOKEN when it is set (the workflow token); the listing is
// public, but unauthenticated requests share a small per-IP rate limit.
func githubHeader() http.Header {
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		return http.Header{"Authorization": {"Bearer " + token}}
	}

	return nil
}

// fetchDocs reads every size page under docsRoot, in path order, and the specs include of every page with an accelerator table.
func (c *Collector) fetchDocs(ctx context.Context) (*docSizes, error) {
	dirs, lErr := c.list(ctx, docsRoot)

	if lErr != nil {
		return nil, lErr
	}

	docs := &docSizes{base: map[string]spec{}, gpus: map[string]*model.Gpu{}}

	for _, d := range dirs {
		if d.Type != "dir" || slices.Contains(skippedDirs, d.Name) {
			continue
		}

		files, fErr := c.list(ctx, d.Path)

		if fErr != nil {
			return nil, fErr
		}

		for _, f := range files {
			if f.Type != "file" || !strings.HasSuffix(f.Name, ".md") {
				continue
			}

			if err := c.readPage(ctx, f.Path, docs); err != nil {
				return nil, err
			}
		}
	}

	return docs, nil
}

// list returns the entries of a docs directory sorted by path, refusing any outside docsRoot.
func (c *Collector) list(ctx context.Context, dir string) ([]entry, error) {
	var entries []entry

	if err := c.client.GetJSON(ctx, contentsAPI+dir, githubHeader(), &entries); err != nil {
		return nil, err
	}

	for _, e := range entries {
		if !inDocs(e.Path) {
			return nil, collector.Fail(collector.ClassParse)
		}
	}

	slices.SortFunc(entries, func(a entry, b entry) int {
		return strings.Compare(a.Path, b.Path)
	})

	return entries, nil
}

func inDocs(p string) bool {
	return strings.HasPrefix(p, docsRoot+"/") && path.Clean(p) == p
}

// readPage adds the sizes of one page to docs. A size already documented by an earlier page keeps its first values.
func (c *Collector) readPage(ctx context.Context, page string, docs *docSizes) error {
	b, gErr := c.client.GetBytes(ctx, rawBase+page, nil, maxDocBytes)

	if gErr != nil {
		return gErr
	}

	text := string(b)
	accel := map[string][2]string{}

	for _, t := range tables(text) {
		if t.header[0] != "size name" && t.header[0] != "size" {
			continue
		}

		vcpu, memory := t.column("vcpu", "cores"), t.column("memory")
		count, accelMemory := t.column("accelerators"), t.column("accelerator-memory", "accelerator memory")

		for _, row := range t.rows {
			size, ok := normalizeSize(cell(row, 0))

			if !ok {
				continue
			}

			v, m := number(cell(row, vcpu)), number(cell(row, memory))

			if _, seen := docs.base[size]; !seen && v > 0 && m > 0 {
				docs.base[size] = spec{vcpu: v, memoryGiB: m}
			}

			if q := cell(row, count); q != "" {
				accel[size] = [2]string{q, cell(row, accelMemory)}
			}
		}
	}

	if len(accel) == 0 {
		return nil
	}

	gpuModel, perGPU, iErr := c.readInclude(ctx, page, text)

	if iErr != nil {
		return iErr
	}

	for size, a := range accel {
		if g := gpu(a[0], number(a[1]), gpuModel, perGPU); g != nil && docs.gpus[size] == nil {
			docs.gpus[size] = g
		}
	}

	return nil
}

// readInclude returns the GPU model and per-GPU memory from the Accelerators row of a page's specs include, if it has one.
func (c *Collector) readInclude(ctx context.Context, page string, text string) (string, float64, error) {
	m := specInclude.FindStringSubmatch(text)

	if m == nil {
		return "", 0, nil
	}

	include := path.Join(path.Dir(page), m[1])

	if !inDocs(include) {
		return "", 0, collector.Fail(collector.ClassParse)
	}

	b, gErr := c.client.GetBytes(ctx, rawBase+include, nil, maxDocBytes)

	if gErr != nil {
		return "", 0, gErr
	}

	for _, t := range tables(string(b)) {
		for _, row := range t.rows {
			if strings.EqualFold(cell(row, 0), "accelerators") {
				specs := cell(row, 2)

				return gpuModelName(specs), number(firstSubmatch(gpuMemory, specs)), nil
			}
		}
	}

	return "", 0, nil
}

// gpu builds the GPU of a size from its accelerator quantity ("2" or a partition such as "1/6") and accelerator memory.
// Whole GPUs take the per-GPU memory of the specs include when it gives one, since the per-size column is not consistently
// a total; a partition takes the per-size memory.
func gpu(qty string, sizeMemory float64, name string, perGPU float64) *model.Gpu {
	q := quantity(qty)

	switch {
	case q <= 0:
		return nil
	case q < 1:
		return &model.Gpu{Model: name, Fraction: q, VramGib: sizeMemory}
	case q != float64(int32(q)):
		return nil
	}

	vram := perGPU

	if vram == 0 && sizeMemory > 0 {
		vram = sizeMemory / q
	}

	return &model.Gpu{Model: name, Count: int32(q), VramGib: vram}
}

// gpuModelName reduces an accelerator description such as "Nvidia PCIe A100 GPU (80GB)" to the model, "A100".
func gpuModelName(s string) string {
	return strings.Join(strings.Fields(gpuNoise.ReplaceAllString(s, " ")), " ")
}

// quantity parses "2", "0.25" or "1/6"; anything else is 0.
func quantity(s string) float64 {
	if num, den, ok := strings.Cut(s, "/"); ok {
		n, d := number(num), number(den)

		if n <= 0 || d <= 0 {
			return 0
		}

		return n / d
	}

	return number(s)
}

// normalizeSize returns the lowercase size name of a table cell; older tables omit the "Standard_" prefix.
func normalizeSize(s string) (string, bool) {
	s = strings.ReplaceAll(s, " ", "_")

	if bareSize.MatchString(s) && !sizeName.MatchString(s) {
		s = "Standard_" + s
	}

	return strings.ToLower(s), sizeName.MatchString(s)
}

// number parses a table value such as "1,900" or "8"; anything else is 0.
func number(s string) float64 {
	f, pErr := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 64)

	if pErr != nil || f < 0 {
		return 0
	}

	return f
}

func firstSubmatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}

	return ""
}

// table is one Markdown table: a lowercase header and its body rows, with cells stripped of markup.
type table struct {
	header []string
	rows   [][]string
}

// column returns the index of the first header that starts with one of prefixes, or -1.
func (t table) column(prefixes ...string) int {
	for i, h := range t.header {
		for _, p := range prefixes {
			if strings.HasPrefix(h, p) {
				return i
			}
		}
	}

	return -1
}

func cell(row []string, i int) string {
	if i < 0 || i >= len(row) {
		return ""
	}

	return row[i]
}

// tables splits Markdown into its tables. A table is a run of lines starting with '|': a header, a separator, then rows.
func tables(md string) []table {
	var out []table
	var cur *table

	for _, line := range strings.Split(md, "\n") {
		line = strings.TrimSpace(line)

		if !strings.HasPrefix(line, "|") {
			cur = nil

			continue
		}

		cells := splitRow(line)

		switch {
		case cur == nil:
			out = append(out, table{header: lower(cells)})
			cur = &out[len(out)-1]
		case strings.Trim(strings.Join(cells, ""), "-: ") == "":
		default:
			cur.rows = append(cur.rows, cells)
		}
	}

	return out
}

func splitRow(line string) []string {
	parts := strings.Split(strings.Trim(line, "|"), "|")

	for i, p := range parts {
		p = sup.ReplaceAllString(p, "")
		p = link.ReplaceAllString(p, "$1")
		p = tag.ReplaceAllString(p, " ")
		parts[i] = strings.TrimSpace(strings.NewReplacer("*", "", "`", "", `\`, "").Replace(p))
	}

	return parts
}

func lower(cells []string) []string {
	out := make([]string, len(cells))

	for i, c := range cells {
		out[i] = strings.ToLower(c)
	}

	return out
}
