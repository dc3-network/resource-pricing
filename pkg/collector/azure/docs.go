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
	"math"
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
// pages a per-size accelerator table plus a specs include naming the GPU. A run reads every page at one commit, the head
// of main when it starts, so a docs change mid-run cannot mix two versions.
const (
	docsRepo    = "MicrosoftDocs/azure-compute-docs"
	docsRoot    = "articles/virtual-machines/sizes"
	repoAPI     = "https://api.github.com/repos/" + docsRepo
	headRef     = repoAPI + "/git/ref/heads/main"
	rawRepo     = "https://raw.githubusercontent.com/" + docsRepo + "/"
	maxDocBytes = 1 << 20
	// memoryTolerance is the relative difference under which two GPU memory figures agree: an MI300X size lists 1,535 GB
	// for 8 GPUs of 192 GB.
	memoryTolerance = 0.01
)

// skippedDirs under docsRoot hold includes, images, or tables of something other than sizes (retirement and migration targets).
var skippedDirs = []string{"includes", "lifecycle", "media", "retirement"}

var (
	sup            = regexp.MustCompile(`(?s)<sup>.*?</sup>`)
	tag            = regexp.MustCompile(`<[^>]*>`)
	link           = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	sizeName       = regexp.MustCompile(`^(Standard|Basic)_[A-Za-z0-9_-]+$`)
	bareSize       = regexp.MustCompile(`^[A-Z][A-Za-z0-9_-]*[0-9][A-Za-z0-9_-]*$`)
	specInclude    = regexp.MustCompile(`\[!INCLUDE \[[^\]]*\]\((\./includes/[A-Za-z0-9._-]+-specs\.md)\)\]`)
	summaryInclude = regexp.MustCompile(`\[!INCLUDE \[[^\]]*\]\((\./includes/[A-Za-z0-9._-]+-summary\.md)\)\]`)
	gpuMemory      = regexp.MustCompile(`(?i)\(\s*([0-9]+(?:\.[0-9]+)?)\s*GI?B\s*\)`)
	gpuNoise       = regexp.MustCompile(`(?i)\([^)]*\)|\b(nvidia|amd|tesla|pcie|gpus?)\b|™`)
	// statedGpu finds a GPU named in prose, such as "NVIDIA GB200 Tensor Core GPUs" or "NVIDIA Blackwell B300 GPUs".
	statedGpu  = regexp.MustCompile(`(?i)\bNVIDIA\s+(?:Blackwell\s+)?([A-Z]+[0-9]+[A-Z0-9]*)(?:\s+Tensor\s+Core)?\s+GPUs?\b`)
	commitSha  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	cellMarkup = strings.NewReplacer("*", "", "`", "", `\`, "")
)

// refObject is the object a GitHub git reference points at.
type refObject struct {
	SHA  string `json:"sha"`
	Type string `json:"type"`
}

// ref is the part of a GitHub git reference the collector reads.
type ref struct {
	Object refObject `json:"object"`
}

// entry is one item of a GitHub git tree; its path is relative to the tree.
type entry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
}

// tree is a recursive GitHub git tree listing.
type tree struct {
	Truncated bool    `json:"truncated"`
	Tree      []entry `json:"tree"`
}

// accelerator is a size's row of an accelerator table: the quantity as written and the accelerator memory.
type accelerator struct {
	qty    string
	memory float64
}

// docSizes holds what the documentation says about each size, keyed by lowercase size name: its specs, its GPU, and the
// accelerator memory of a size whose accelerator row gives no count.
type docSizes struct {
	base        map[string]spec
	gpus        map[string]*model.Gpu
	accelMemory map[string]float64
}

// githubHeader authenticates GitHub API requests with GITHUB_TOKEN when it is set (the workflow token); the API is
// public, but unauthenticated requests share a small per-IP rate limit.
func githubHeader() http.Header {
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		return http.Header{"Authorization": {"Bearer " + token}}
	}

	return nil
}

// fetchDocs reads every size page under docsRoot at the head commit of main, in path order, and the specs include of
// every page with an accelerator table. It makes two GitHub API requests; pages come from raw.githubusercontent.com.
func (c *Collector) fetchDocs(ctx context.Context) (*docSizes, error) {
	sha, hErr := c.headCommit(ctx)

	if hErr != nil {
		return nil, hErr
	}

	pages, lErr := c.listPages(ctx, sha)

	if lErr != nil {
		return nil, lErr
	}

	base := rawRepo + sha + "/"
	docs := &docSizes{base: map[string]spec{}, gpus: map[string]*model.Gpu{}, accelMemory: map[string]float64{}}

	for _, p := range pages {
		if err := c.readPage(ctx, base, p, docs); err != nil {
			return nil, err
		}
	}

	return docs, nil
}

// headCommit returns the commit at the head of main. The SHA goes into URLs, so anything but a commit SHA is refused.
func (c *Collector) headCommit(ctx context.Context) (string, error) {
	var r ref

	if err := c.client.GetJSON(ctx, headRef, githubHeader(), &r); err != nil {
		return "", err
	}

	if r.Object.Type != "commit" || !commitSha.MatchString(r.Object.SHA) {
		return "", collector.Fail(collector.ClassParse)
	}

	return r.Object.SHA, nil
}

// treeURL lists docsRoot at commit sha, recursively, in one request.
func treeURL(sha string) string {
	return repoAPI + "/git/trees/" + sha + ":" + docsRoot + "?recursive=1"
}

// listPages returns the sorted paths of the size pages under docsRoot at commit sha: the Markdown files directly inside
// each directory not in skippedDirs. It refuses a truncated listing and any path outside docsRoot.
func (c *Collector) listPages(ctx context.Context, sha string) ([]string, error) {
	var t tree

	if err := c.client.GetJSON(ctx, treeURL(sha), githubHeader(), &t); err != nil {
		return nil, err
	}

	if t.Truncated {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var pages []string

	for _, e := range t.Tree {
		full := docsRoot + "/" + e.Path

		if !inDocs(full) {
			return nil, collector.Fail(collector.ClassParse)
		}

		dir, name, nested := strings.Cut(e.Path, "/")

		// A file is a blob of mode 100644 or 100755; mode 120000 is a symbolic link.
		if e.Type != "blob" || !strings.HasPrefix(e.Mode, "100") || !nested || strings.Contains(name, "/") || !strings.HasSuffix(name, ".md") || slices.Contains(skippedDirs, dir) {
			continue
		}

		pages = append(pages, full)
	}

	slices.Sort(pages)

	return pages, nil
}

func inDocs(p string) bool {
	return strings.HasPrefix(p, docsRoot+"/") && path.Clean(p) == p
}

// readPage adds the sizes of the page at pagePath, read from base, to docs. A size already documented by an earlier page
// keeps its first values.
func (c *Collector) readPage(ctx context.Context, base string, pagePath string, docs *docSizes) error {
	b, gErr := c.client.GetBytes(ctx, base+pagePath, nil, maxDocBytes)

	if gErr != nil {
		return gErr
	}

	text := string(b)
	accel := map[string]accelerator{}

	for _, t := range tables(text) {
		if t.header[0] != "size name" && t.header[0] != "size" {
			continue
		}

		vcpu, memory := t.column("vcpu", "cores"), t.column("memory")
		count, accelMemory := t.column("accelerators"), t.column("accelerator-memory", "accelerator memory")

		for _, cells := range t.rows {
			size, ok := normalizeSize(cell(cells, 0))

			if !ok {
				continue
			}

			v, m := number(cell(cells, vcpu)), number(cell(cells, memory))

			if _, seen := docs.base[size]; !seen && v > 0 && m > 0 {
				docs.base[size] = spec{vcpu: v, memoryGiB: m}
			}

			q, am := cell(cells, count), number(cell(cells, accelMemory))

			if _, seen := docs.accelMemory[size]; q == "" && am > 0 && !seen {
				docs.accelMemory[size] = am
			}

			if q != "" {
				accel[size] = accelerator{qty: q, memory: am}
			}
		}
	}

	if len(accel) == 0 {
		return nil
	}

	gpuModel, perGPU, iErr := c.readInclude(ctx, base, pagePath, text)

	if iErr != nil {
		return iErr
	}

	if !perGPUFits(accel, perGPU) {
		perGPU = 0
	}

	for size, a := range accel {
		if g := gpu(a.qty, a.memory, gpuModel, perGPU); g != nil && docs.gpus[size] == nil {
			docs.gpus[size] = g
		}
	}

	return nil
}

// perGPUFits reports whether the per-GPU memory of a page's specs include agrees with every whole-GPU row of its
// accelerator table, which gives either that memory or that memory times the count. A row that agrees with neither shows
// the include describes another unit than the sizes' GPU: NVv3 counts each GPU of a two-GPU M60 board, whose include
// gives the board's 16 GB.
func perGPUFits(accel map[string]accelerator, perGPU float64) bool {
	for _, a := range accel {
		q := quantity(a.qty)

		if q < 1 || a.memory <= 0 || near(a.memory, perGPU) || near(a.memory, perGPU*q) {
			continue
		}

		return false
	}

	return true
}

func near(a float64, b float64) bool {
	return math.Abs(a-b) <= memoryTolerance*b
}

// readInclude returns the GPU model and per-GPU memory from the Accelerators row of a page's specs include, if it has one.
// A model without a number, an architecture such as "Blackwell", gives way to the GPU the page or its summary names.
func (c *Collector) readInclude(ctx context.Context, base string, pagePath string, text string) (string, float64, error) {
	b, found, gErr := c.readLinked(ctx, base, pagePath, specInclude, text)

	if gErr != nil || !found {
		return "", 0, gErr
	}

	for _, t := range tables(string(b)) {
		for _, cells := range t.rows {
			if !strings.EqualFold(cell(cells, 0), "accelerators") {
				continue
			}

			desc := cell(cells, 2)
			name := gpuModelName(desc)

			if name != "" && !strings.ContainsAny(name, "0123456789") {
				stated, sErr := c.statedModel(ctx, base, pagePath, text)

				if sErr != nil {
					return "", 0, sErr
				}

				if stated != "" {
					name = stated
				}
			}

			return name, number(firstSubmatch(gpuMemory, desc)), nil
		}
	}

	return "", 0, nil
}

// statedModel returns the GPU named in the prose of a page or else of its summary include, or "".
func (c *Collector) statedModel(ctx context.Context, base string, pagePath string, text string) (string, error) {
	if m := firstSubmatch(statedGpu, text); m != "" {
		return strings.ToUpper(m), nil
	}

	b, found, gErr := c.readLinked(ctx, base, pagePath, summaryInclude, text)

	if gErr != nil || !found {
		return "", gErr
	}

	return strings.ToUpper(firstSubmatch(statedGpu, string(b))), nil
}

// readLinked reads the include whose relative path is the first group of re in a page's text, if re matches.
func (c *Collector) readLinked(ctx context.Context, base string, pagePath string, re *regexp.Regexp, text string) ([]byte, bool, error) {
	m := re.FindStringSubmatch(text)

	if m == nil {
		return nil, false, nil
	}

	include := path.Join(path.Dir(pagePath), m[1])

	if !inDocs(include) {
		return nil, false, collector.Fail(collector.ClassParse)
	}

	b, gErr := c.client.GetBytes(ctx, base+include, nil, maxDocBytes)

	if gErr != nil {
		return nil, false, gErr
	}

	return b, true, nil
}

// gpu builds the GPU of a size from its accelerator quantity ("2" or a partition such as "1/6") and accelerator memory.
// Whole GPUs take perGPU when it is given, since the per-size column is not consistently a total, and otherwise the
// per-size memory divided by the count; a partition takes the per-size memory.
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

func cell(cells []string, i int) string {
	if i < 0 || i >= len(cells) {
		return ""
	}

	return cells[i]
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
		parts[i] = strings.TrimSpace(cellMarkup.Replace(p))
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
