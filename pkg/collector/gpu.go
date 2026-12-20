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

package collector

import (
	"regexp"
	"strings"
)

var (
	// gpuNotes are notes beside a model: bracketed ("(80GB)", "(NVlink)") or after a comma ("B300, air-cooled").
	gpuNotes = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]|,.*$|™|®`)
	// gpuMemory is a memory size in a model ("A100 80GB"); memory is recorded as vram_gb, not in the name.
	gpuMemory = regexp.MustCompile(`(?i)\b[0-9]+\s*GI?B\b`)
	// gpuNoise is what vendors and providers add to a model: vendor, platform and product line ("HGX", "Tesla", "Instinct",
	// "Radeon PRO"), marketing ("Tensor Core", "Server Edition", "Generation", "Virtual Workstation") and form factor
	// ("PCIe", "SXM5", "NVL", with the cooling of an air-cooled "SXM6 AC"), which does not make a different GPU.
	gpuNoise = regexp.MustCompile(`(?i)\b(nvidia|amd|hgx|tesla|instinct|radeon\s+pro|tensor\s+cores?|matrix\s+cores?|server\s+edition|server|generation|virtual\s+workstation|gpus?|pcie|sxm[0-9]*(\s+ac)?|nvl[0-9]*)\b`)
	// gpuArchitecture names an architecture, which is dropped when a model number remains ("RTX PRO 6000 Blackwell") and
	// kept when it is all there is ("Rubin").
	gpuArchitecture = regexp.MustCompile(`(?i)\b(blackwell|hopper|ampere|rubin)\b`)
	// gpuSeries is a product series written against its number: "RTX4000" is "RTX 4000".
	gpuSeries = regexp.MustCompile(`(?i)\b(rtx|gtx)([0-9])`)
)

// GPUModel names a GPU the same way for every provider: the model as its vendor numbers it, such as "H100", "A10G",
// "MI300X", "RTX 4000 Ada", "RTX PRO 6000" or "Quadro RTX 6000", without vendor, product line, marketing words, form factor
// or memory size ("NVIDIA HGX H100 SXM5 80GB" is "H100"), with words separated by single spaces (underscores count as
// spaces: "NVIDIA_A100_SXM" is "A100") and model numbers in upper case ("T4g" is "T4G"). Form factors (SXM, PCIe, NVL) and
// memory sizes are not part of the name, so one GPU matches across providers; a GPU's memory is its vram_gb. Words that
// tell different GPUs apart are kept: "A10" and "A10G", "RTX 6000 Ada", "RTX PRO 6000" and "Quadro RTX 6000".
func GPUModel(raw string) string {
	s := gpuNotes.ReplaceAllString(strings.ReplaceAll(raw, "_", " "), " ")
	s = gpuNoise.ReplaceAllString(gpuMemory.ReplaceAllString(s, " "), " ")

	if strings.ContainsAny(gpuArchitecture.ReplaceAllString(s, " "), "0123456789") {
		s = gpuArchitecture.ReplaceAllString(s, " ")
	}

	words := strings.Fields(gpuSeries.ReplaceAllString(s, "$1 $2"))

	for i, w := range words {
		if strings.ContainsAny(w, "0123456789") {
			words[i] = strings.ToUpper(w)
		}
	}

	return strings.Join(words, " ")
}
