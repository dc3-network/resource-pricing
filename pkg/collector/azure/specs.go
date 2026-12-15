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
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// The Azure pricing calculator's data endpoint is public but undocumented. It fills in sizes the documentation lacks.
const calculatorURL = "https://azure.microsoft.com/api/v3/pricing/virtual-machines/calculator/?culture=en-us"

// Sanity floors that catch a change of upstream format: today the documentation yields about 1,350 sizes, the calculator
// about 1,560 Linux sizes, and 95% of priced Azure offers resolve to specs.
const (
	minDocSizes        = 1000
	minCalculatorSizes = 1000
	minCoverage        = 0.9
)

var (
	// constrainedSize is a constrained-vCPU size such as Standard_D32-16s_v3 (the memory of Standard_D32s_v3 with 16 vCPUs)
	// or Standard_M176ds-44_3_v3 (Standard_M176ds_3_v3 with 44 vCPUs).
	constrainedSize = regexp.MustCompile(`^(Standard_[A-Za-z]+[0-9]+)([a-z]*)-([0-9]+)(.*)$`)
	calculatorGpu   = regexp.MustCompile(`^\s*([0-9]+/[0-9]+|[0-9]+(?:\.[0-9]+)?)\s*[xX]?\s*(.*)$`)
	calculatorNoise = regexp.MustCompile(`(?i)\([^)]*\)|\b[0-9]+\s*GB\b`)
)

// spec is what a size provides.
type spec struct {
	vcpu      float64
	memoryGiB float64
	gpu       *model.Gpu
}

// calcOffer is the part of a calculator offer the collector reads.
type calcOffer struct {
	Cores float64 `json:"cores"`
	RAM   float64 `json:"ram"`
	GPU   string  `json:"gpu,omitempty"`
}

// specs resolves sizes from the documentation first and the calculator second.
type specs struct {
	docs *docSizes
	calc map[string]calcOffer
}

// fetchSpecs reads both sources and fails with format_changed when either yields implausibly few sizes.
func (c *Collector) fetchSpecs(ctx context.Context) (*specs, error) {
	docs, dErr := c.fetchDocs(ctx)

	if dErr != nil {
		return nil, dErr
	}

	resp, gErr := c.client.Get(ctx, calculatorURL, nil)

	if gErr != nil {
		return nil, gErr
	}

	defer resp.Body.Close()

	calc, pErr := parseCalculator(resp.Body)

	if pErr != nil {
		return nil, pErr
	}

	if len(docs.base) < minDocSizes || len(calc) < minCalculatorSizes {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return &specs{docs: docs, calc: calc}, nil
}

// resolve returns the spec of sku: documented or listed by the calculator, or derived from the size it is a promotion or
// a constrained-vCPU variant of.
func (s *specs) resolve(sku string) (spec, bool) {
	if sp, ok := s.direct(sku); ok {
		return sp, true
	}

	if base, ok := strings.CutSuffix(sku, "_Promo"); ok {
		return s.resolve(base)
	}

	if m := constrainedSize.FindStringSubmatch(sku); m != nil {
		sp, ok := s.resolve(m[1] + m[2] + m[4])
		sp.vcpu = number(m[3])

		return sp, ok && sp.vcpu > 0
	}

	return spec{}, false
}

func (s *specs) direct(sku string) (spec, bool) {
	key := strings.ToLower(sku)
	c, inCalc := s.calc[calculatorKey(sku)]
	sp, inDocs := s.docs.base[key]

	switch {
	case inDocs:
		sp.gpu = s.docs.gpus[key]
	case inCalc && c.Cores > 0 && c.RAM > 0:
		sp = spec{vcpu: c.Cores, memoryGiB: c.RAM}
	default:
		return spec{}, false
	}

	if sp.gpu == nil && inCalc {
		sp.gpu = c.gpu()
	}

	return sp, true
}

// calculatorKey maps Standard_D2s_v5 to the calculator's linux-d2sv5-standard.
func calculatorKey(sku string) string {
	tier, size, ok := strings.Cut(sku, "_")

	if !ok {
		return ""
	}

	var b strings.Builder

	for _, r := range strings.ToLower(size) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}

	return "linux-" + b.String() + "-" + strings.ToLower(tier)
}

// gpu parses the calculator's free-form GPU text, such as "8x H100", "1/2X A10" or "0.25".
func (o calcOffer) gpu() *model.Gpu {
	m := calculatorGpu.FindStringSubmatch(o.GPU)

	if m == nil {
		return nil
	}

	return gpu(m[1], 0, strings.Join(strings.Fields(calculatorNoise.ReplaceAllString(m[2], " ")), " "), 0)
}

// parseCalculator stream-decodes the calculator response (about 65 MB) and keeps the Linux offers.
func parseCalculator(r io.Reader) (map[string]calcOffer, error) {
	dec := json.NewDecoder(r)
	out := map[string]calcOffer{}

	if err := expectDelim(dec, '{'); err != nil {
		return nil, err
	}

	for dec.More() {
		key, kErr := dec.Token()

		if kErr != nil {
			return nil, collector.Fail(collector.ClassDecode)
		}

		if key != "offers" {
			var skip json.RawMessage

			if err := dec.Decode(&skip); err != nil {
				return nil, collector.Fail(collector.ClassDecode)
			}

			continue
		}

		if err := expectDelim(dec, '{'); err != nil {
			return nil, err
		}

		for dec.More() {
			name, nErr := dec.Token()

			if nErr != nil {
				return nil, collector.Fail(collector.ClassDecode)
			}

			var o calcOffer

			if err := dec.Decode(&o); err != nil {
				return nil, collector.Fail(collector.ClassDecode)
			}

			if s, ok := name.(string); ok && strings.HasPrefix(s, "linux-") {
				out[s] = o
			}
		}

		if err := expectDelim(dec, '}'); err != nil {
			return nil, err
		}
	}

	return out, nil
}

func expectDelim(dec *json.Decoder, want json.Delim) error {
	if t, err := dec.Token(); err != nil || t != want {
		return collector.Fail(collector.ClassDecode)
	}

	return nil
}

// TrimFixture keeps only what the collector reads, so the calculator (65 MB) and the documentation fit in fixtures:
// the calculator's Linux offers' cores, RAM and GPU; the tables and includes of a documentation page; and the name, path
// and type of a contents listing. Price pages are recorded as they are.
func (c *Collector) TrimFixture(req *http.Request, body []byte) ([]byte, error) {
	switch req.URL.Host {
	case "azure.microsoft.com":
		calc, pErr := parseCalculator(bytes.NewReader(body))

		if pErr != nil {
			return nil, pErr
		}

		return json.Marshal(map[string]any{"offers": calc})
	case "raw.githubusercontent.com":
		var kept []string

		for _, line := range strings.Split(string(body), "\n") {
			if t := strings.TrimSpace(line); strings.HasPrefix(t, "|") || strings.Contains(t, "[!INCLUDE") {
				kept = append(kept, t)
			} else if len(kept) > 0 && kept[len(kept)-1] != "" {
				kept = append(kept, "")
			}
		}

		return []byte(strings.Join(kept, "\n")), nil
	case "api.github.com":
		var entries []entry

		if err := json.Unmarshal(body, &entries); err != nil {
			return nil, err
		}

		return json.Marshal(entries)
	}

	return body, nil
}

// withResources attaches specs to offers and drops every offer whose size has none, and every GPU offer without a GPU.
// It fails with format_changed when fewer than minCoverage of the offers resolve.
func withResources(offers []*model.CloudOffer, s *specs) ([]*model.CloudOffer, error) {
	out := make([]*model.CloudOffer, 0, len(offers))

	for _, o := range offers {
		sp, ok := s.resolve(o.GetSku())

		if !ok {
			continue
		}

		o.Resources = &model.Resources{Vcpu: sp.vcpu, MemoryGib: sp.memoryGiB}

		if o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU {
			if sp.gpu == nil {
				continue
			}

			o.Resources.Gpu = sp.gpu
		}

		out = append(out, o)
	}

	if float64(len(out)) < minCoverage*float64(len(offers)) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}
