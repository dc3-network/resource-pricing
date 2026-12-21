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
	"bytes"
	"os"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/smoxy-io/goSDK/util/errors"
	"go.yaml.in/yaml/v3"
)

// Source methods.
const (
	MethodAPI    = "api"
	MethodScrape = "scrape"
	MethodManual = "manual"
)

// Redistribution terms.
const (
	RedistributeYes     = "yes"
	RedistributeUnknown = "unknown"
	RedistributeNo      = "no"
)

var (
	ErrSourcesRead    = errors.New("read sources file: %s")
	ErrSourcesInvalid = errors.New("sources file: %s")
)

// Source is one entry of sources/sources.yaml.
type Source struct {
	ID           string   `yaml:"id"`
	Kind         string   `yaml:"kind"`
	Provider     string   `yaml:"provider"`
	Method       string   `yaml:"method"`
	Cadence      Cadence  `yaml:"cadence"`
	RequiredEnv  []string `yaml:"required_env"`
	DocsURL      string   `yaml:"docs_url"`
	TermsURL     string   `yaml:"terms_url"`
	Redistribute string   `yaml:"redistribute"`
	Enabled      bool     `yaml:"enabled"`
	Notes        string   `yaml:"notes"`
}

type sourcesFile struct {
	Sources []Source `yaml:"sources"`
}

// FileKind maps the yaml kind to the published file kind.
func (s Source) FileKind() model.FileKind {
	switch s.Kind {
	case "cloud":
		return model.FileKind_FILE_KIND_CLOUD
	case "hardware":
		return model.FileKind_FILE_KIND_HARDWARE
	case "fx":
		return model.FileKind_FILE_KIND_FX
	}

	return model.FileKind_FILE_KIND_UNSPECIFIED
}

// Built reports whether the source is collected at all.
func (s Source) Built() bool {
	return s.Enabled && s.Redistribute != RedistributeNo
}

// Publishes reports whether the source's files may be published at all: every source except redistribute: no. A disabled source
// keeps its last files, marked DISABLED in status.json, like a failing one; the files of a redistribute: no source are removed.
func (s Source) Publishes() bool {
	return s.Redistribute != RedistributeNo
}

// Owner is the data-tree owner (store.Owner) of the source's files: cloud/<provider>, hardware/<vendor> or fx/<publisher>.
func (s Source) Owner() string {
	return s.Kind + "/" + s.Provider
}

// Owners returns the owners of the files that sources may publish. Any other provider, vendor or publisher file is no source's.
func Owners(sources []Source) map[string]bool {
	out := map[string]bool{}

	for _, s := range sources {
		if s.Publishes() {
			out[s.Owner()] = true
		}
	}

	return out
}

// LoadSources reads and checks the source registry, returning sources sorted by id.
func LoadSources(path string) ([]Source, error) {
	b, rErr := os.ReadFile(path)

	if rErr != nil {
		return nil, ErrSourcesRead.WithVars(rErr.Error())
	}

	var f sourcesFile

	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)

	if err := dec.Decode(&f); err != nil {
		return nil, ErrSourcesInvalid.WithVars(err.Error())
	}

	seen := map[string]bool{}
	// files maps each built source's output (kind/provider) to its id: two built sources must never write the same file.
	files := map[string]string{}

	for _, s := range f.Sources {
		switch {
		case s.ID == "" || seen[s.ID]:
			return nil, ErrSourcesInvalid.WithVars("missing or duplicate id " + s.ID)
		case s.FileKind() == model.FileKind_FILE_KIND_UNSPECIFIED:
			return nil, ErrSourcesInvalid.WithVars(s.ID + ": kind must be cloud, hardware or fx")
		case s.Provider == "":
			return nil, ErrSourcesInvalid.WithVars(s.ID + ": provider is empty")
		case !slices.Contains([]string{MethodAPI, MethodScrape, MethodManual}, s.Method):
			return nil, ErrSourcesInvalid.WithVars(s.ID + ": unknown method " + s.Method)
		case s.Cadence != Daily && s.Cadence != Hourly:
			return nil, ErrSourcesInvalid.WithVars(s.ID + ": cadence must be daily or hourly")
		case !slices.Contains([]string{RedistributeYes, RedistributeUnknown, RedistributeNo}, s.Redistribute):
			return nil, ErrSourcesInvalid.WithVars(s.ID + ": redistribute must be yes, unknown or no")
		case s.Built() && files[s.Kind+"/"+s.Provider] != "":
			return nil, ErrSourcesInvalid.WithVars(s.ID + ": writes the same " + s.Kind + " file as " + files[s.Kind+"/"+s.Provider])
		}

		seen[s.ID] = true

		if s.Built() {
			files[s.Kind+"/"+s.Provider] = s.ID
		}
	}

	slices.SortFunc(f.Sources, func(a Source, b Source) int {
		return strings.Compare(a.ID, b.ID)
	})

	return f.Sources, nil
}

// CheckDeclarations verifies that a collector's declarations agree with its sources.yaml entry.
func CheckDeclarations(s Source, c Collector) error {
	switch {
	case c.Kind() != s.FileKind():
		return ErrSourcesInvalid.WithVars(s.ID + ": kind differs from the collector")
	case c.Provider() != s.Provider:
		return ErrSourcesInvalid.WithVars(s.ID + ": provider differs from the collector")
	case c.Cadence() != s.Cadence:
		return ErrSourcesInvalid.WithVars(s.ID + ": cadence differs from the collector")
	case !slices.Equal(c.RequiredEnv(), s.RequiredEnv) && len(c.RequiredEnv())+len(s.RequiredEnv) > 0:
		return ErrSourcesInvalid.WithVars(s.ID + ": required_env differs from the collector")
	}

	return nil
}
