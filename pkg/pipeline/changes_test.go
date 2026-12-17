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
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
)

// panicking is a collector whose Collect panics with a value holding a secret.
type panicking struct{ fixed }

func (p *panicking) Collect(_ context.Context) (*collector.Result, error) {
	panic("boom https://secret.example/?key=x")
}

func run1(t *testing.T, cfg Config) map[string]*model.SourceStatus {
	t.Helper()

	status, rErr := Run(context.Background(), cfg)

	if rErr != nil {
		t.Fatal(rErr)
	}

	out := map[string]*model.SourceStatus{}

	for _, st := range status.GetSources() {
		out[st.GetId()] = st
	}

	return out
}

// TestPanicFailsOnlyThatSource recovers a collector's panic as internal_error; the other source is written and the secret in
// the panic value is never logged.
func TestPanicFailsOnlyThatSource(t *testing.T) {
	var logged bytes.Buffer

	cfg := baseConfig(t, []collector.Source{src("boom", "cloud", collector.MethodAPI, collector.Daily), src("calm", "cloud", collector.MethodAPI, collector.Daily)})
	cfg.Collectors = map[string]collector.Collector{"boom": &panicking{fixed{id: "boom"}}, "calm": &fixed{id: "calm", offers: []*model.CloudOffer{cloudOffer("calm", "r1", "a", "1")}}}
	cfg.Log = slog.New(slog.NewTextHandler(&logged, nil))
	got := run1(t, cfg)

	if got["boom"].GetState() != model.SourceState_SOURCE_STATE_FAILED || got["boom"].GetMessage() != collector.ClassInternal {
		t.Fatalf("boom: %v", got["boom"])
	}

	if got["calm"].GetState() != model.SourceState_SOURCE_STATE_OK || len(tree(t, cfg.DataDir)) != 1 {
		t.Fatalf("calm: %v", got["calm"])
	}

	if strings.Contains(logged.String(), "secret") || !strings.Contains(logged.String(), "collector panicked") {
		t.Fatalf("log: %s", logged.String())
	}
}

// TestChangesFailureLeavesData fails the day's change set (a changes file that cannot be read: a directory in its place) before
// anything is written: the source fails and its data file keeps the previous prices. A file that reads but does not validate is
// abridged instead (TestInvalidChangesAbridged).
func TestChangesFailureLeavesData(t *testing.T) {
	c := &fixed{id: "acme", offers: []*model.CloudOffer{cloudOffer("acme", "r1", "a", "1")}}
	cfg := baseConfig(t, []collector.Source{src("acme", "cloud", collector.MethodAPI, collector.Daily)})
	cfg.Collectors = map[string]collector.Collector{"acme": c}
	run1(t, cfg)
	before := tree(t, cfg.DataDir)

	if err := os.MkdirAll(filepath.Join(cfg.DataDir, store.ChangesPath(day1)), 0o755); err != nil {
		t.Fatal(err)
	}

	c.offers = []*model.CloudOffer{cloudOffer("acme", "r1", "a", "2")}

	if st := run1(t, cfg)["acme"]; st.GetState() != model.SourceState_SOURCE_STATE_FAILED {
		t.Fatalf("want FAILED, got %v", st)
	}

	if after := tree(t, cfg.DataDir); after["cloud/acme/r1.json"] != before["cloud/acme/r1.json"] {
		t.Fatal("the data file was written although its changes were not")
	}
}

// TestChangesBudget keeps the day's change set inside the size budget: a source whose full changes do not fit publishes them
// abridged, a source whose abridged changes do not fit either is left out of it, and both still publish their data.
func TestChangesBudget(t *testing.T) {
	sources := map[string]*fixed{"a1": {id: "a1"}, "a2": {id: "a2"}}
	cfg := baseConfig(t, []collector.Source{src("a1", "cloud", collector.MethodAPI, collector.Daily), src("a2", "cloud", collector.MethodAPI, collector.Daily)})
	price := func(amount string) {
		for id, c := range sources {
			c.offers = nil

			for i := range 20 {
				c.offers = append(c.offers, cloudOffer(id, "r1", fmt.Sprintf("s%02d", i), amount))
			}

			cfg.Collectors[id] = c
		}
	}

	price("1")
	run1(t, cfg)

	changesBudget = 4000
	t.Cleanup(func() { changesBudget = validate.MaxFileBytes })
	price("3")
	got := run1(t, cfg)

	if got["a1"].GetState() != model.SourceState_SOURCE_STATE_OK || got["a1"].GetMessage() != "large_price_move 20; "+noteAbridged {
		t.Fatalf("a1: %v", got["a1"])
	}

	if got["a2"].GetState() != model.SourceState_SOURCE_STATE_OK || got["a2"].GetMessage() != "large_price_move 20; "+noteOmitted {
		t.Fatalf("a2: %v", got["a2"])
	}

	cs := &model.ChangeSet{}

	if ok, lErr := store.Load(cfg.DataDir, store.ChangesPath(day1), cs); !ok || lErr != nil || len(cs.GetChanges()) != 20 {
		t.Fatalf("changes: %v %v %d", ok, lErr, len(cs.GetChanges()))
	}

	for _, c := range cs.GetChanges() {
		if !strings.HasPrefix(c.GetId(), "a1:") || !store.Abridged(c) || c.GetChange() != model.ChangeType_CHANGE_TYPE_CHANGED || !c.GetLargePriceMove() {
			t.Fatalf("unexpected change %v", c)
		}
	}

	if !strings.Contains(tree(t, cfg.DataDir)["cloud/a2/r1.json"], `"amount": "3"`) {
		t.Fatal("a2's data was not written")
	}

	if invalid := validate.DataTree(cfg.DataDir, cfg.Schemas, collector.Owners(cfg.Sources), func(string, error) {}); invalid != 0 {
		t.Fatalf("%d invalid files", invalid)
	}
}
