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
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/collector/markdown"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Instance specs come from Microsoft's VM size documentation on Microsoft Learn, which serves each article as Markdown, with
// its includes expanded, to a request that accepts text/markdown. The articles are those the Virtual Machines table of
// contents links under sizes/: each series page has a per-size table of vCPUs and memory, and GPU series pages a per-size
// accelerator table and a host specifications table naming the GPU. Learn serves each page as it is when requested, so a
// docs change mid-run can mix two versions of the documentation; a run reads about 210 pages in about a minute.
const (
	learnHost = "learn.microsoft.com"
	vmDocs    = "https://" + learnHost + "/en-us/azure/virtual-machines/"
	// tocURL is the table of contents the size pages name in their toc_rel metadata ("../../toc.json").
	tocURL      = vmDocs + "toc.json"
	sizesPath   = "/en-us/azure/virtual-machines/sizes/"
	maxDocBytes = 1 << 20
	// memoryTolerance is the relative difference under which two GPU memory figures agree: an MI300X size lists 1,535 GB
	// for 8 GPUs of 192 GB.
	memoryTolerance = 0.01
	// Sanity floors that catch a change of the table of contents or of the Markdown rendering: today the table of contents
	// lists 212 size articles, 171 of them with a size table (the others are family overviews, HPC guides and performance
	// pages).
	minDocArticles = 150
	minSizePages   = 120
)

// skippedDirs under sizes/ hold includes, images, or tables of something other than sizes (retirement and migration targets).
var skippedDirs = []string{"includes", "lifecycle", "media", "retirement"}

var markdownAccept = http.Header{"Accept": {"text/markdown"}}

var (
	sizeName     = regexp.MustCompile(`^(Standard|Basic)_[A-Za-z0-9_-]+$`)
	bareSize     = regexp.MustCompile(`^[A-Z][A-Za-z0-9_-]*[0-9][A-Za-z0-9_-]*$`)
	articlePath  = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	markdownLink = regexp.MustCompile(`\]\(([^)\s]+)`)
	gpuMemory    = regexp.MustCompile(`(?i)\(\s*([0-9]+(?:\.[0-9]+)?)\s*(GI?B)\s*\)`)
	memoryHeader = regexp.MustCompile(`^memory\s*[(:]\s*([a-z]+)\s*\)?$`)
	// statedGpu finds a GPU named in prose, such as "NVIDIA GB200 Tensor Core GPUs" or "NVIDIA Blackwell B300 GPUs".
	statedGpu = regexp.MustCompile(`(?i)\bNVIDIA\s+(?:Blackwell\s+)?([A-Z]+[0-9]+[A-Z0-9]*)(?:\s+Tensor\s+Core)?\s+GPUs?\b`)
)

// tocItem is one entry of a Learn table of contents; its href is relative to the table of contents.
type tocItem struct {
	Href     string    `json:"href,omitempty"`
	Children []tocItem `json:"children,omitempty"`
}

// toc is a Learn table of contents (toc.json).
type toc struct {
	Items []tocItem `json:"items"`
}

// accelerator is a size's row of an accelerator table: the quantity as written and the accelerator memory. Every
// accelerator table heads its memory column "Accelerator-Memory (GB)" or "Accelerator Memory (GB)", so memory is in GB.
type accelerator struct {
	qty    string
	memory float64
}

// docSizes holds what the documentation says about each size, keyed by lowercase size name: its specs, its GPU, and the
// accelerator memory, in GB as the accelerator table states it, of a size whose accelerator row gives no count.
type docSizes struct {
	base        map[string]spec
	gpus        map[string]*model.Gpu
	accelMemory map[string]float64
}

// fetchDocs reads every size article the table of contents lists, in URL order, then the size articles those pages link
// to that it does not list (fetchWidth pages at a time, each read in that order): Learn keeps a retired series' page, such as NCv3's, linked from its family overview after
// dropping it from the table of contents, and its sizes may still be priced. A linked page that no longer exists (404) is
// skipped; any other failure fails the source. It fails with format_changed when the table of contents lists implausibly
// few size articles or implausibly few of them have a size table.
func (c *Collector) fetchDocs(ctx context.Context) (*docSizes, error) {
	pages, lErr := c.listPages(ctx)

	if lErr != nil {
		return nil, lErr
	}

	if len(pages) < minDocArticles {
		return nil, collector.Fail(collector.ClassFormat)
	}

	docs := &docSizes{base: map[string]spec{}, gpus: map[string]*model.Gpu{}, accelMemory: map[string]float64{}}
	linked := map[string]bool{}
	withSizes := 0

	lErr = collector.Ordered(ctx, len(pages), fetchWidth, func(pageCtx context.Context, i int) ([]byte, error) {
		return c.fetchPage(pageCtx, pages[i])
	}, func(i int, b []byte) (bool, error) {
		links, sized, aErr := addPage(pages[i], b, docs)

		if sized {
			withSizes++
		}

		for _, l := range links {
			linked[l] = true
		}

		return false, aErr
	})

	if lErr != nil {
		return nil, lErr
	}

	if withSizes < minSizePages {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var unlisted []string

	for _, l := range slices.Sorted(maps.Keys(linked)) {
		if _, listed := slices.BinarySearch(pages, l); !listed {
			unlisted = append(unlisted, l)
		}
	}

	// A linked page that no longer exists is fetched as nil and skipped.
	uErr := collector.Ordered(ctx, len(unlisted), fetchWidth, func(pageCtx context.Context, i int) ([]byte, error) {
		b, fErr := c.fetchPage(pageCtx, unlisted[i])

		if gone(fErr) {
			return nil, nil
		}

		return b, fErr
	}, func(i int, b []byte) (bool, error) {
		if b == nil {
			return false, nil
		}

		_, _, aErr := addPage(unlisted[i], b, docs)

		return false, aErr
	})

	if uErr != nil {
		return nil, uErr
	}

	return docs, nil
}

// gone reports whether err is a 404: the page does not exist.
func gone(err error) bool {
	e, ok := err.(*collector.Error)

	return ok && e != nil && e.Class == collector.ClassHTTP && e.Status == http.StatusNotFound
}

// listPages returns the sorted, distinct URLs of the size articles the table of contents links: those directly inside a
// directory of sizes/ not in skippedDirs, without fragment or query. Links elsewhere, such as retired series under
// /previous-versions/, are ignored.
func (c *Collector) listPages(ctx context.Context) ([]string, error) {
	var t toc

	if err := c.client.GetJSON(ctx, tocURL, nil, &t); err != nil {
		return nil, err
	}

	base, _ := url.Parse(tocURL)
	seen := map[string]bool{}
	queue := t.Items

	for len(queue) > 0 {
		item := queue[0]
		queue = append(queue[1:], item.Children...)

		if u := articleURL(base, item.Href); u != "" {
			seen[u] = true
		}
	}

	return slices.Sorted(maps.Keys(seen)), nil
}

// articleURL resolves a link against base, the table of contents or the page it is on, and returns the URL of the size
// article it names, or "" when it names none.
func articleURL(base *url.URL, href string) string {
	ref, pErr := url.Parse(href)

	if pErr != nil || href == "" {
		return ""
	}

	u := base.ResolveReference(ref)
	rest, ok := strings.CutPrefix(u.Path, sizesPath)

	if u.Scheme != "https" || u.Host != learnHost || !ok || !articlePath.MatchString(rest) || slices.Contains(skippedDirs, strings.Split(rest, "/")[0]) {
		return ""
	}

	return vmDocs + "sizes/" + rest
}

// readPage adds the sizes of the article at pageURL to docs, reports whether it has a size table, and returns the size
// articles it links to. A size already documented by an earlier page keeps its first values. Memory is converted from the
// unit its column header states, taken literally: most series head it "Memory (GiB)" or "Memory: GiB", but the Ev4, Ev5,
// Ev6, Ev7, Dnv6 and HB/HC/HX pages "Memory (GB)", so Standard_E2s_v5's 16 is 14.901161193847656 GiB. A memory column
// without a unit fails with format_changed.
func (c *Collector) readPage(ctx context.Context, pageURL string, docs *docSizes) ([]string, bool, error) {
	b, gErr := c.fetchPage(ctx, pageURL)

	if gErr != nil {
		return nil, false, gErr
	}

	return addPage(pageURL, b, docs)
}

// fetchPage returns the Markdown of the article at pageURL; it is never nil without an error.
func (c *Collector) fetchPage(ctx context.Context, pageURL string) ([]byte, error) {
	return c.client.GetBytes(ctx, pageURL, markdownAccept, maxDocBytes)
}

// addPage is readPage on an article already fetched.
func addPage(pageURL string, b []byte, docs *docSizes) ([]string, bool, error) {
	text := string(b)
	sized, fErr := addSizes(text, docs)

	if fErr != nil {
		return nil, false, fErr
	}

	return linkedArticles(pageURL, text), sized, nil
}

// linkedArticles returns the size articles the Markdown links of a page at pageURL name.
func linkedArticles(pageURL string, text string) []string {
	base, pErr := url.Parse(pageURL)

	if pErr != nil {
		return nil
	}

	var out []string

	for _, m := range markdownLink.FindAllStringSubmatch(text, -1) {
		if u := articleURL(base, m[1]); u != "" {
			out = append(out, u)
		}
	}

	return out
}

// addSizes adds the sizes of a page's text to docs and reports whether it has a size table.
func addSizes(text string, docs *docSizes) (bool, error) {
	tables := docTables(text)
	accel := map[string]accelerator{}
	sized := false

	for _, t := range tables {
		if t.Header[0] != "size name" && t.Header[0] != "size" {
			continue
		}

		sized = true
		vcpu, memory := t.Column("vcpu", "cores"), t.Column("memory")
		count, accelMemory := t.Column("accelerators"), t.Column("accelerator-memory", "accelerator memory")
		unit, stated := memoryUnit(collector.Cell(t.Header, memory))

		if memory >= 0 && !stated {
			return false, collector.Fail(collector.ClassFormat)
		}

		for _, cells := range t.Rows {
			size, ok := normalizeSize(collector.Cell(cells, 0))

			if !ok {
				continue
			}

			v, m := collector.Number(collector.Cell(cells, vcpu)), unit.GiB(collector.Number(collector.Cell(cells, memory)))

			if _, seen := docs.base[size]; !seen && v > 0 && m > 0 {
				docs.base[size] = spec{vcpu: v, memoryGiB: m}
			}

			q, am := collector.Cell(cells, count), collector.Number(collector.Cell(cells, accelMemory))

			if _, seen := docs.accelMemory[size]; q == "" && am > 0 && !seen {
				docs.accelMemory[size] = am
			}

			if q != "" {
				accel[size] = accelerator{qty: q, memory: am}
			}
		}
	}

	if len(accel) == 0 {
		return sized, nil
	}

	gpuModel, perGPU := hostGPU(tables, text)

	if !perGPUFits(accel, perGPU.amount) {
		perGPU = memorySize{}
	}

	for size, a := range accel {
		if g := gpu(a.qty, a.memory, gpuModel, perGPU); g != nil && docs.gpus[size] == nil {
			docs.gpus[size] = g
		}
	}

	return sized, nil
}

// perGPUFits reports whether the per-GPU memory of a page's host specifications agrees with every whole-GPU row of its
// accelerator table, which gives either that memory or that memory times the count. A row that agrees with neither shows
// the host specifications describe another unit than the sizes' GPU: NVv3 counts each GPU of a two-GPU M60 board, whose
// host specifications give the board's 16 GB. The figures are compared as stated, whatever their units: the GB200 page's
// "192 GiB" is the same figure as its table's 192 GB.
func perGPUFits(accel map[string]accelerator, perGPU float64) bool {
	for _, a := range accel {
		q := collector.Quantity(a.qty)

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

// memorySize is a memory size as a source states it: the amount, in unit.
type memorySize struct {
	amount float64
	unit   collector.Unit
}

// hostGPU returns the GPU model and per-GPU memory from the Accelerators row of a page's host specifications table, if it
// has one. A model without a number, an architecture such as "Blackwell", gives way to the GPU the page's prose names.
// The memory keeps the unit the row states: "(80GB)" for most GPUs, "(192 GiB)" for the GB200.
func hostGPU(tables []markdown.Table, text string) (string, memorySize) {
	for _, t := range tables {
		for _, cells := range t.Rows {
			if !strings.EqualFold(collector.Cell(cells, 0), "accelerators") {
				continue
			}

			desc := collector.Cell(cells, 2)
			name := collector.GPUModel(desc)

			if stated := strings.ToUpper(collector.FirstSubmatch(statedGpu, text)); name != "" && !strings.ContainsAny(name, "0123456789") && stated != "" {
				name = collector.GPUModel(stated)
			}

			m := gpuMemory.FindStringSubmatch(desc)

			if m == nil {
				return name, memorySize{}
			}

			unit, _ := collector.ParseUnit(m[2])

			return name, memorySize{amount: collector.Number(m[1]), unit: unit}
		}
	}

	return "", memorySize{}
}

// gpu builds the GPU of a size from its accelerator quantity ("2" or a partition such as "1/6") and accelerator memory in
// GB. Whole GPUs take perGPU, converted from its stated unit, when it is given, since the per-size column is not
// consistently a total, and otherwise the per-size memory divided by the count; a partition takes the per-size memory.
func gpu(qty string, sizeMemoryGB float64, name string, perGPU memorySize) *model.Gpu {
	q := collector.Quantity(qty)

	switch {
	case q <= 0:
		return nil
	case q < 1:
		return &model.Gpu{Model: name, Fraction: q, VramGb: collector.GB.GB(sizeMemoryGB)}
	case q != float64(int32(q)):
		return nil
	}

	vram := perGPU.unit.GB(perGPU.amount)

	if vram == 0 {
		vram = collector.GB.Each(sizeMemoryGB, q)
	}

	return &model.Gpu{Model: name, Count: int32(q), VramGb: vram}
}

// memoryUnit returns the unit a size table's memory header states ("memory (gib)", "memory: gib", "memory (gb)"), and
// whether it states one.
func memoryUnit(header string) (collector.Unit, bool) {
	return collector.ParseUnit(collector.FirstSubmatch(memoryHeader, header))
}

// normalizeSize returns the lowercase size name of a table cell; older tables omit the "Standard_" prefix.
func normalizeSize(s string) (string, bool) {
	s = strings.ReplaceAll(s, " ", "_")

	if bareSize.MatchString(s) && !sizeName.MatchString(s) {
		s = "Standard_" + s
	}

	return strings.ToLower(s), sizeName.MatchString(s)
}

// docTables returns the tables of a size page, with cells stripped of footnotes, HTML and Markdown markup, and columns
// matched by prefix ("vcpus (qty.)" is the vcpu column). Learn writes footnote marks as superscripts ("Standard_E2_v3^1^")
// and escapes underscores ("Standard\_D2\_v5").
func docTables(md string) []markdown.Table {
	return markdown.Tables(md, markdown.StripHTML(), markdown.StripSuperscript(), markdown.StripMarkup(), markdown.MatchPrefix())
}
