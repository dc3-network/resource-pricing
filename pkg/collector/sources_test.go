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
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/model"
)

const goodSource = `
  - id: %s
    kind: cloud
    provider: %s
    method: api
    cadence: daily
    required_env: [ACME_KEY]
    redistribute: unknown
    enabled: true
`

func writeSources(t *testing.T, body string) string {
	t.Helper()

	p := filepath.Join(t.TempDir(), "sources.yaml")

	if err := os.WriteFile(p, []byte("sources:"+body), 0o644); err != nil {
		t.Fatal(err)
	}

	return p
}

func TestLoadSourcesSortsAndParses(t *testing.T) {
	got, lErr := LoadSources(writeSources(t, strings.ReplaceAll(goodSource, "%s", "zeta")+strings.ReplaceAll(goodSource, "%s", "alpha")))

	if lErr != nil {
		t.Fatal(lErr)
	}

	if len(got) != 2 || got[0].ID != "alpha" || got[0].FileKind() != model.FileKind_FILE_KIND_CLOUD || got[0].RequiredEnv[0] != "ACME_KEY" || !got[0].Built() {
		t.Fatalf("got %+v", got)
	}
}

func TestLoadSourcesRejects(t *testing.T) {
	good := strings.ReplaceAll(goodSource, "%s", "a")
	sameProvider := strings.ReplaceAll(strings.ReplaceAll(goodSource, "id: %s", "id: b"), "%s", "a")
	cases := map[string]string{
		"duplicate id": good + good,
		"missing id":   strings.ReplaceAll(good, "id: a", "id: ''"),
		"bad kind":     strings.ReplaceAll(good, "kind: cloud", "kind: storage"),
		"no provider":  strings.ReplaceAll(good, "provider: a", "provider: ''"),
		"bad method":   strings.ReplaceAll(good, "method: api", "method: email"),
		"bad cadence":  strings.ReplaceAll(good, "cadence: daily", "cadence: weekly"),
		"bad terms":    strings.ReplaceAll(good, "redistribute: unknown", "redistribute: maybe"),
		"invalid yaml": good + "\n  - [",
		"non-bool":     strings.ReplaceAll(good, "enabled: true", "enabled: yes please"),
		"unknown key":  strings.ReplaceAll(good, "required_env:", "requried_env:"),
		"same file":    good + sameProvider,
	}

	for name, body := range cases {
		if _, err := LoadSources(writeSources(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// A disabled source may share its provider with the source that replaced it.
	if _, err := LoadSources(writeSources(t, good+strings.ReplaceAll(sameProvider, "enabled: true", "enabled: false"))); err != nil {
		t.Errorf("disabled duplicate rejected: %v", err)
	}

	if _, err := LoadSources(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Error("missing file accepted")
	}
}

// TestFxSource maps kind fx to FX files owned by fx/<publisher>, which a cloud source of the same provider id does not write.
func TestFxSource(t *testing.T) {
	fx := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(goodSource, "kind: cloud", "kind: fx"), "id: %s", "id: a-fx"), "%s", "a")
	got, lErr := LoadSources(writeSources(t, strings.ReplaceAll(goodSource, "%s", "a")+fx))

	if lErr != nil {
		t.Fatal(lErr)
	}

	if got[1].ID != "a-fx" || got[1].FileKind() != model.FileKind_FILE_KIND_FX || got[1].Owner() != "fx/a" || !Owners(got)["fx/a"] {
		t.Fatalf("got %+v", got[1])
	}

	if _, err := LoadSources(writeSources(t, fx+strings.ReplaceAll(fx, "id: a-fx", "id: b-fx"))); err == nil {
		t.Error("two fx sources writing one file accepted")
	}
}

func TestBuilt(t *testing.T) {
	if (Source{Enabled: false, Redistribute: RedistributeYes}).Built() || (Source{Enabled: true, Redistribute: RedistributeNo}).Built() || !(Source{Enabled: true, Redistribute: RedistributeUnknown}).Built() {
		t.Fatal("Built misclassified a source")
	}
}

type fake struct {
	kind    model.FileKind
	cadence Cadence
	env     []string
}

func (f fake) ID() string            { return "a" }
func (f fake) Kind() model.FileKind  { return f.kind }
func (f fake) Provider() string      { return "acme" }
func (f fake) Cadence() Cadence      { return f.cadence }
func (f fake) RequiredEnv() []string { return f.env }
func (f fake) Collect(context.Context) (*Result, error) {
	return &Result{}, nil
}

func TestCheckDeclarationsAndMissingEnv(t *testing.T) {
	s := Source{ID: "a", Kind: "cloud", Provider: "acme", Cadence: Daily, RequiredEnv: []string{"ACME_KEY"}}
	ok := fake{kind: model.FileKind_FILE_KIND_CLOUD, cadence: Daily, env: []string{"ACME_KEY"}}

	if err := CheckDeclarations(s, ok); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []fake{{model.FileKind_FILE_KIND_HARDWARE, Daily, ok.env}, {ok.kind, Hourly, ok.env}, {ok.kind, Daily, nil}} {
		if err := CheckDeclarations(s, bad); err == nil {
			t.Errorf("mismatch accepted: %+v", bad)
		}
	}

	t.Setenv("ACME_KEY", "")

	if m := MissingEnv(ok); len(m) != 1 || m[0] != "ACME_KEY" {
		t.Fatalf("missing = %v", m)
	}

	t.Setenv("ACME_KEY", "set")

	if m := MissingEnv(ok); len(m) != 0 {
		t.Fatalf("missing = %v", m)
	}
}
