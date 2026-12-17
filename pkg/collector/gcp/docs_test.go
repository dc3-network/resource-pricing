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
	"strconv"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// gpuDocsMarkdown renders tables as the documentation lays them out (see docs.go), with filler machine types up to the floor.
func gpuDocsMarkdown(filler int) string {
	var b strings.Builder

	b.WriteString("## A3 machine series\n\n")
	b.WriteString("| Machine type | vCPU count | Instance memory (GB) | Attached Local SSD (GiB) | Physical NIC count | Maximum network bandwidth (Gbps) | NVIDIA H100 GPU count | GPU memory (GB HBM3) |\n")
	b.WriteString("| `a3-highgpu-1g` | 26 | 234 | 750 | 1 | 25 | 1 | 80 |\n")
	b.WriteString("| `a3-edgegpu-8g` | 208 | 1,872 | 6,000 | 5 | 800 (`asia-south1`) or 400 (all other [A3 Edge regions](https://docs.cloud.google.com/x.md.txt#t)) | 8 | 640 |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n\n")
	b.WriteString("| Machine type | vCPU count | NVIDIA A100 80GB GPU count | GPU memory (GB HBM2e) |\n")
	b.WriteString("| `a2-ultragpu-1g` | 12 | 1 | 80 |\n")
	// a machine type keeps its first row; rows without a count or memory are skipped
	b.WriteString("| `a2-ultragpu-1g` | 12 | 1 | 40 |\n")
	b.WriteString("| `a2-ultragpu-2g` | 24 | - | 160 |\n")
	b.WriteString("| `a2-ultragpu-4g` | 48 | 4 | N/A |\n")
	b.WriteString("|---|---|---|---|\n\n")
	b.WriteString("| Machine type | vCPU count | NVIDIA RTX PRO 6000 GPU count | GPU memory (GB GDDR7) |\n")
	b.WriteString("| `g4-standard-6` | 6 | 1/8 | 12 |\n")
	b.WriteString("| `g4-standard-384` | 384 | 8 | 768 |\n")

	for i := range filler {
		b.WriteString("| `x9-standard-" + strconv.Itoa(i) + "` | 4 | 1 | 24 |\n")
	}

	b.WriteString("|---|---|---|---|\n\n")
	// tables of accelerator types, or without GPU memory, are not read
	b.WriteString("| Accelerator type | NVIDIA T4 GPU count | GPU memory (GB GDDR6) |\n| `nvidia-tesla-t4` | 1 | 16 |\n|---|---|---|\n\n")
	b.WriteString("| Machine type | Number of GPUs | Typical scheduled maintenance event frequency |\n| `n1-t4` | 1 | 15 days |\n")

	return b.String()
}

func TestParseGPUDocs(t *testing.T) {
	docs, pErr := parseGPUDocs([]byte(gpuDocsMarkdown(minDocTypes - 5)))

	if pErr != nil {
		t.Fatal(pErr)
	}

	want := map[string]gpuDoc{
		"a3-highgpu-1g":   {count: 1, vram: 80},
		"a3-edgegpu-8g":   {count: 8, vram: 80},
		"a2-ultragpu-1g":  {count: 1, vram: 80},
		"g4-standard-6":   {count: 0.125, vram: 96},
		"g4-standard-384": {count: 8, vram: 96},
		"x9-standard-0":   {count: 1, vram: 24},
	}

	if len(docs) != minDocTypes {
		t.Errorf("got %d machine types: %v", len(docs), docs)
	}

	for sku, w := range want {
		if docs[sku] != w {
			t.Errorf("%s: got %+v", sku, docs[sku])
		}
	}

	for _, sku := range []string{"a2-ultragpu-2g", "a2-ultragpu-4g", "nvidia-tesla-t4", "n1-t4"} {
		if _, ok := docs[sku]; ok {
			t.Errorf("read %s", sku)
		}
	}

	if _, err := parseGPUDocs([]byte(gpuDocsMarkdown(minDocTypes - 6))); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("too few machine types: %v", err)
	}
}
