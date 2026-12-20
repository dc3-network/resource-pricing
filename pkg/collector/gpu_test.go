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

import "testing"

// TestGPUModel covers every GPU name the collectors passed to GPUModel in a live run and a fixture replay on 2026-12-17,
// grouped by collector, and the Vultr gpu_type values of the fixtures.
func TestGPUModel(t *testing.T) {
	cases := []struct {
		raw, want string
	}{
		// aws: the instance type pages, the Deep Learning AMI list, productFamilies and productGPUs
		{"AMD Radeon Pro V520 GPU", "V520"},
		{"NVIDIA A100 GPU", "A100"},
		{"NVIDIA A10G GPU", "A10G"},
		{"NVIDIA B200 GPU", "B200"},
		{"NVIDIA B300 GPU", "B300"},
		{"NVIDIA H100 GPU", "H100"},
		{"NVIDIA H200 GPU", "H200"},
		{"NVIDIA K80", "K80"},
		{"NVIDIA L4 GPU", "L4"},
		{"NVIDIA L40S GPU", "L40S"},
		{"NVIDIA M60 GPU", "M60"},
		{"NVIDIA RTX PRO 4500 GPU", "RTX PRO 4500"},
		{"NVIDIA RTX PRO Server 6000 GPU", "RTX PRO 6000"},
		{"NVIDIA T4 GPU", "T4"},
		{"NVIDIA T4g GPU", "T4G"},
		{"NVIDIA Tesla M60", "M60"},
		{"NVIDIA Tesla V100", "V100"},
		{"NVIDIA V100 GPU", "V100"},
		{"RTX PRO 4500", "RTX PRO 4500"},
		// azure: the size docs' specs includes, the names their prose states, and the pricing calculator
		{"AMD Alveo U250 FPGA (64GB)", "Alveo U250 FPGA"},
		{"AMD Instinct MI25 GPU (16GB)", "MI25"},
		{"AMD Instinct MI300X GPU (192GB)", "MI300X"},
		{"AMD Radeon PRO V620 GPU (32GB)", "V620"},
		{"AMD Radeon™ Pro V710", "V710"},
		{"ASIC VPU", "ASIC VPU"},
		{"B300", "B300"},
		{"GB200", "GB200"},
		{"K80", "K80"},
		{"Nvidia A10 GPU (24GB)", "A10"},
		{"Nvidia A100 GPU (40GB)", "A100"},
		{"Nvidia A100 GPU (80GB)", "A100"},
		{"Nvidia Blackwell GPU (192 GiB)", "Blackwell"},
		{"Nvidia Blackwell Ultra GPU (288GB)", "Blackwell Ultra"},
		{"Nvidia H100 GPU (80GB)", "H100"},
		{"Nvidia H100 GPU (94GB)", "H100"},
		{"Nvidia H200 GPU (141GB)", "H200"},
		{"Nvidia PCIe A100 GPU (80GB)", "A100"},
		{"Nvidia PCIe H100 GPU (94GB)", "H100"},
		{"Nvidia RTX PRO 6000 Blackwell Server Edition GPU (96 GB)", "RTX PRO 6000"},
		{"Nvidia Tesla M60 GPU (16GB)", "M60"},
		{"Nvidia Tesla P40 GPU (24GB)", "P40"},
		{"Nvidia Tesla T4 GPU (16GB)", "T4"},
		{"Nvidia Tesla V100 GPU (16GB)", "V100"},
		{"V100 (NVlink)", "V100"},
		{"80GB A100 (NVlink)", "A100"},
		// digitalocean: the availability table and the GPU pricing page, without the "×8" count
		{"AMD Instinct MI300X", "MI300X"},
		{"AMD Instinct MI325X", "MI325X"},
		{"AMD Instinct™ MI300X", "MI300X"},
		{"AMD Instinct™ MI325X", "MI325X"},
		{"AMD Instinct™ MI350X", "MI350X"},
		{"NVIDIA H100", "H100"},
		{"NVIDIA H200", "H200"},
		{"NVIDIA HGX B300", "B300"},
		{"NVIDIA HGX H100", "H100"},
		{"NVIDIA HGX H200", "H200"},
		{"NVIDIA B300, air-cooled", "B300"},
		{"NVIDIA L40S", "L40S"},
		{"NVIDIA RTX 4000 Ada Generation", "RTX 4000 Ada"},
		{"NVIDIA RTX 4000 Ada", "RTX 4000 Ada"},
		{"NVIDIA RTX 6000 Ada Generation", "RTX 6000 Ada"},
		{"NVIDIA RTX 6000 Ada", "RTX 6000 Ada"},
		// gcp: the GPU price tables
		{"NVIDIA L4 Virtual Workstation", "L4"},
		{"NVIDIA L4", "L4"},
		{"NVIDIA P100 Virtual Workstation", "P100"},
		{"NVIDIA P100", "P100"},
		{"NVIDIA P4 Virtual Workstation", "P4"},
		{"NVIDIA P4", "P4"},
		{"NVIDIA RTX PRO 6000 Virtual Workstation", "RTX PRO 6000"},
		{"NVIDIA RTX PRO 6000", "RTX PRO 6000"},
		{"NVIDIA T4 Virtual Workstation", "T4"},
		{"NVIDIA T4", "T4"},
		{"NVIDIA V100", "V100"},
		{"Nvidia A100", "A100"},
		{"Nvidia H100", "H100"},
		{"Nvidia H200", "H200"},
		// linode: the model a plan label names
		{"RTX4000 Ada", "RTX 4000 Ada"},
		{"RTX6000", "RTX 6000"},
		// upcloud: the plan list's gpuModel and the GPU table of the configurations page
		{"NVIDIA B300 SXM6 AC", "B300"},
		{"NVIDIA RTX PRO 6000 Blackwell Server Edition", "RTX PRO 6000"},
		{"RTX Pro 6000", "RTX Pro 6000"},
		// oci: the price list's GPUs cells, without the "8x" count
		{"NVIDIA RTX PRO 6000 96GB", "RTX PRO 6000"},
		{"Nvidia B200 180GB", "B200"},
		{"Nvidia B200 189GB (NVL72)", "B200"},
		{"Nvidia B300 279GB (NVL72)", "B300"},
		{"Nvidia H200 141GB Tensor Core", "H200"},
		{"NVIDIA H100 80GB Tensor Core", "H100"},
		{"AMD MI300X 192 GB Matrix Core", "MI300X"},
		{"AMD MI355X 288GB Matrix Core", "MI355X"},
		{"NVIDIA A100 40GB Tensor Core", "A100"},
		{"NVIDIA L40S 48GB", "L40S"},
		{"NVIDIA A10 Tensor Core", "A10"},
		{"NVIDIA V100 Tensor Core", "V100"},
		{"NVIDIA P100", "P100"},
		// vultr: gpu_type, with and without the brand prefix
		{"NVIDIA_A100_SXM", "A100"},
		{"A100_SXM", "A100"},
		{"AMD_MI300X", "MI300X"},
		{"MI325X", "MI325X"},
		{"MI355X", "MI355X"},
		{"NVIDIA_B200", "B200"},
		{"GH200", "GH200"},
		{"NVIDIA_H100", "H100"},
		{"L40S", "L40S"},
		// spellings not seen yet
		{"NVIDIA H100 SXM5 80GB", "H100"},
		{"NVIDIA H100 NVL", "H100"},
		{"NVIDIA GB200 NVL72", "GB200"},
		{"NVIDIA Blackwell B300 Tensor Core GPUs", "B300"},
		{"NVIDIA Quadro RTX 6000", "Quadro RTX 6000"},
		{"Rubin", "Rubin"},
		{"NVIDIA", ""},
		{"", ""},
	}

	for _, c := range cases {
		if got := GPUModel(c.raw); got != c.want {
			t.Errorf("GPUModel(%q) = %q; want %q", c.raw, got, c.want)
		}
	}
}

// TestGPUModelDistinct checks that different GPUs keep different names.
func TestGPUModelDistinct(t *testing.T) {
	gpus := []string{"NVIDIA A10 GPU", "NVIDIA A10G GPU", "NVIDIA A100", "NVIDIA A16", "NVIDIA A40", "NVIDIA T4", "NVIDIA T4g GPU", "NVIDIA L4", "NVIDIA L40S",
		"NVIDIA RTX 4000 Ada Generation", "NVIDIA RTX 6000 Ada Generation", "NVIDIA RTX PRO 6000 Blackwell Server Edition", "NVIDIA RTX PRO 4500 GPU",
		"NVIDIA Quadro RTX 6000", "NVIDIA H100", "NVIDIA H200", "NVIDIA GH200", "NVIDIA B200", "NVIDIA GB200", "NVIDIA B300", "NVIDIA P4", "NVIDIA P40",
		"NVIDIA P100", "NVIDIA V100", "NVIDIA M60", "NVIDIA K80", "AMD Instinct MI25", "AMD Instinct MI300X", "AMD Instinct MI325X",
		"AMD Instinct MI350X", "AMD_MI355X", "AMD Radeon Pro V520", "AMD Radeon PRO V620", "AMD Radeon Pro V710"}
	seen := map[string]string{}

	for _, raw := range gpus {
		name := GPUModel(raw)

		if other, dup := seen[name]; dup || name == "" {
			t.Errorf("GPUModel(%q) = %q, as for %q", raw, name, other)
		}

		seen[name] = raw
	}
}
