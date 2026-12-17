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

package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
)

const unsetSecret = "RESOURCE_PRICING_TEST_UNSET_SECRET"

// flaky is a fixed collector that fails with err when it is set and declares env as its required environment.
type flaky struct {
	*fixed
	err error
	env []string
}

func (f *flaky) RequiredEnv() []string { return f.env }

func (f *flaky) Collect(ctx context.Context) (*collector.Result, error) {
	if f.err != nil {
		return nil, f.err
	}

	return f.fixed.Collect(ctx)
}

// TestKeptFiles covers the files a source keeps when a run does not replace them, written before a breaking schema change:
// whatever the reason they are kept (a failure, disabled, no credentials, not selected), invalid files are all removed without
// recording changes, the source keeps its state and says so, and the other sources are published. Valid files are kept.
func TestKeptFiles(t *testing.T) {
	fail := func(cfg *Config, acme *flaky) { acme.err = &collector.Error{Class: collector.ClassHTTP, Status: 404} }
	disable := func(cfg *Config, _ *flaky) { cfg.Sources[0].Enabled = false }
	noCredentials := func(cfg *Config, acme *flaky) {
		cfg.Sources[0].RequiredEnv = []string{unsetSecret}
		acme.env = []string{unsetSecret}
	}
	unselect := func(cfg *Config, _ *flaky) { cfg.Only = "beta" }
	cases := []struct {
		name        string
		invalid     bool
		setup       func(cfg *Config, acme *flaky)
		wantState   model.SourceState
		wantMessage string
	}{
		{"failed, valid files", false, fail, model.SourceState_SOURCE_STATE_FAILED, "http_status 404"},
		{"failed, invalid files", true, fail, model.SourceState_SOURCE_STATE_FAILED, "http_status 404; " + notePriorRemoved},
		{"disabled, valid files", false, disable, model.SourceState_SOURCE_STATE_DISABLED, ""},
		{"disabled, invalid files", true, disable, model.SourceState_SOURCE_STATE_DISABLED, notePriorRemoved},
		{"no credentials, invalid files", true, noCredentials, model.SourceState_SOURCE_STATE_SKIPPED_NO_CREDENTIALS, "missing " + unsetSecret + "; " + notePriorRemoved},
		{"not selected, valid files", false, unselect, model.SourceState_SOURCE_STATE_OK, ""},
		{"not selected, invalid files", true, unselect, model.SourceState_SOURCE_STATE_OK, notePriorRemoved},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acme := &flaky{fixed: &fixed{id: "acme"}}

			for _, region := range []string{"r1", "r2"} {
				for i := range 4 {
					acme.offers = append(acme.offers, cloudOffer("acme", region, "s"+strconv.Itoa(i), "0.1"))
				}
			}

			beta := &fixed{id: "beta", offers: []*model.CloudOffer{cloudOffer("beta", "r1", "a", "0.1")}}
			cfg := baseConfig(t, []collector.Source{src("acme", "cloud", collector.MethodAPI, collector.Daily), src("beta", "cloud", collector.MethodAPI, collector.Daily)})
			cfg.Collectors = map[string]collector.Collector{"acme": acme, "beta": beta}
			run := func(now time.Time) map[string]*model.SourceStatus {
				t.Helper()

				cfg.Now = now
				status, rErr := Run(context.Background(), cfg)

				if rErr != nil {
					t.Fatal(rErr)
				}

				cfg.Previous = status
				out := map[string]*model.SourceStatus{}

				for _, st := range status.GetSources() {
					out[st.GetId()] = st
				}

				return out
			}

			run(day1)

			// A schema change renamed a field the files of the last run still carry; one of acme's two files holds it.
			if tc.invalid {
				p := filepath.Join(cfg.DataDir, store.CloudPath("acme", "r2"))
				b, rErr := os.ReadFile(p)

				if rErr != nil {
					t.Fatal(rErr)
				}

				if err := os.WriteFile(p, []byte(strings.ReplaceAll(string(b), `"memory_gib"`, `"memory_gibibytes"`)), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			before := tree(t, cfg.DataDir)
			tc.setup(&cfg, acme)
			beta.offers[0].GetPrice().Amount = "0.2"
			day2 := day1.Add(24 * time.Hour)
			got := run(day2)
			after := tree(t, cfg.DataDir)

			if st := got["acme"]; st.GetState() != tc.wantState || st.GetMessage() != tc.wantMessage {
				t.Fatalf("acme: %v (%q); want %v (%q)", st.GetState(), st.GetMessage(), tc.wantState, tc.wantMessage)
			}

			if st := got["beta"]; st.GetState() != model.SourceState_SOURCE_STATE_OK || !strings.Contains(after["cloud/beta/r1.json"], `"0.2"`) {
				t.Fatalf("beta not published: %v %q", st.GetState(), st.GetMessage())
			}

			if invalid := validate.DataTree(cfg.DataDir, cfg.Schemas, collector.Owners(cfg.Sources), func(string, error) {}); invalid != 0 {
				t.Fatalf("%d invalid files after the run", invalid)
			}

			var acmeFiles []string

			for rel := range after {
				if strings.HasPrefix(rel, "cloud/acme/") {
					acmeFiles = append(acmeFiles, rel)
				}
			}

			wantRecords := int32(8)

			if tc.invalid {
				wantRecords = 0
			}

			if got["acme"].GetRecords() != wantRecords {
				t.Fatalf("acme records %d; want %d", got["acme"].GetRecords(), wantRecords)
			}

			if tc.invalid && len(acmeFiles) != 0 {
				t.Fatalf("acme kept files of which one is invalid: %v", acmeFiles)
			}

			for _, rel := range []string{"cloud/acme/r1.json", "cloud/acme/r2.json"} {
				if !tc.invalid && after[rel] != before[rel] {
					t.Fatalf("%s changed although it is valid", rel)
				}
			}

			// The removal is not a price change: the day's change set holds beta's change alone.
			cs := &model.ChangeSet{}

			if ok, err := store.Load(cfg.DataDir, store.ChangesPath(day2), cs); !ok || err != nil || len(cs.GetChanges()) != 1 || !strings.HasPrefix(cs.GetChanges()[0].GetId(), "beta:") {
				t.Fatalf("changes: %v %v %v", ok, err, cs)
			}

			if !tc.invalid {
				return
			}

			// Restored, the source publishes its files again as a first import, which records no changes either.
			acme.err, acme.env = nil, nil
			cfg.Sources[0] = src("acme", "cloud", collector.MethodAPI, collector.Daily)
			cfg.Only = ""
			day3 := day2.Add(24 * time.Hour)

			if st := run(day3)["acme"]; st.GetState() != model.SourceState_SOURCE_STATE_OK || st.GetRecords() != 8 || st.GetMessage() != "" {
				t.Fatalf("restored acme: %v %d %q", st.GetState(), st.GetRecords(), st.GetMessage())
			}

			if _, err := os.Stat(filepath.Join(cfg.DataDir, store.ChangesPath(day3))); !os.IsNotExist(err) {
				t.Fatal("re-importing the removed files recorded changes")
			}
		})
	}
}

// TestInvalidChangesAbridged abridges a changes file written before a breaking schema change, keeping what changed without the
// records, merges the day's new changes into it, and removes a changes file that does not decode at all.
func TestInvalidChangesAbridged(t *testing.T) {
	acme := &fixed{id: "acme", offers: []*model.CloudOffer{cloudOffer("acme", "r1", "a", "0.1"), cloudOffer("acme", "r1", "b", "0.1")}}
	cfg := baseConfig(t, []collector.Source{src("acme", "cloud", collector.MethodAPI, collector.Daily)})
	cfg.Collectors = map[string]collector.Collector{"acme": acme}
	run := func() {
		t.Helper()

		if _, err := Run(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
	}

	run()
	acme.offers[0].GetPrice().Amount = "0.2"
	run()

	// A schema change renamed a field the records of the day's change set still carry; an earlier day's file is not JSON.
	p := filepath.Join(cfg.DataDir, store.ChangesPath(day1))
	b, rErr := os.ReadFile(p)

	if rErr != nil {
		t.Fatal(rErr)
	}

	if err := os.WriteFile(p, []byte(strings.ReplaceAll(string(b), `"memory_gib"`, `"memory_gibibytes"`)), 0o644); err != nil {
		t.Fatal(err)
	}

	broken := store.ChangesPath(day1.Add(-24 * time.Hour))

	if err := store.WriteBytes(cfg.DataDir, broken, []byte("{")); err != nil {
		t.Fatal(err)
	}

	acme.offers[1].GetPrice().Amount = "0.3"
	run()

	if invalid := validate.DataTree(cfg.DataDir, cfg.Schemas, collector.Owners(cfg.Sources), func(string, error) {}); invalid != 0 {
		t.Fatalf("%d invalid files after the run", invalid)
	}

	if _, err := os.Stat(filepath.Join(cfg.DataDir, broken)); !os.IsNotExist(err) {
		t.Fatal("the undecodable changes file was kept")
	}

	cs := &model.ChangeSet{}

	if ok, err := store.Load(cfg.DataDir, store.ChangesPath(day1), cs); !ok || err != nil || len(cs.GetChanges()) != 2 {
		t.Fatalf("changes: %v %v %v", ok, err, cs)
	}

	// The earlier change is abridged; the new one keeps its records.
	if a := cs.GetChanges()[0]; !store.Abridged(a) || a.GetChange() != model.ChangeType_CHANGE_TYPE_CHANGED || !a.GetLargePriceMove() {
		t.Fatalf("abridged change: %v", a)
	}

	if c := cs.GetChanges()[1]; store.Abridged(c) || c.GetNew().GetOffer().GetPrice().GetAmount() != "0.3" {
		t.Fatalf("new change: %v", c)
	}
}
