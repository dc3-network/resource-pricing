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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/all"
	"github.com/dc3-network/resource-pricing/pkg/collector/linode"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
)

const root = "../.."

var day1 = time.Date(2026, 12, 14, 7, 17, 0, 0, time.UTC)

type harness struct {
	t       *testing.T
	data    string
	schemas *validate.Schemas
	// sources is the linode entry of sources.yaml; registry is the whole file.
	sources  []collector.Source
	registry []collector.Source
}

func newHarness(t *testing.T) *harness {
	schemas, sErr := validate.LoadSchemas(filepath.Join(root, "schema"))

	if sErr != nil {
		t.Fatal(sErr)
	}

	sources, lErr := collector.LoadSources(filepath.Join(root, "sources", "sources.yaml"))

	if lErr != nil {
		t.Fatal(lErr)
	}

	i := slices.IndexFunc(sources, func(s collector.Source) bool { return s.ID == linode.ID })

	return &harness{t: t, data: t.TempDir(), schemas: schemas, sources: sources[i : i+1], registry: sources}
}

// run collects linode from fixtures in dir.
func (h *harness) run(dir string, now time.Time, prev *model.Status) *model.Status {
	h.t.Helper()

	client := collector.NewReplayClient(dir)
	cfg := Config{DataDir: h.data, ManualDir: filepath.Join(root, "manual"), LicenseFile: filepath.Join(root, "licenses", "ODbL-1.0.txt"), Schemas: h.schemas, Sources: h.sources, Collectors: map[string]collector.Collector{linode.ID: linode.New(client)}, Previous: prev, Now: now, Cadence: collector.Daily, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	status, rErr := Run(context.Background(), cfg)

	if rErr != nil {
		h.t.Fatal(rErr)
	}

	return status
}

// snapshot hashes every file in the data tree, the way git would see it.
func (h *harness) snapshot() map[string]string {
	h.t.Helper()

	out := map[string]string{}

	wErr := filepath.WalkDir(h.data, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}

		b, rErr := os.ReadFile(p)

		if rErr != nil {
			return rErr
		}

		sum := sha256.Sum256(b)
		out[strings.TrimPrefix(p, h.data)] = hex.EncodeToString(sum[:])

		return nil
	})

	if wErr != nil {
		h.t.Fatal(wErr)
	}

	return out
}

// fixtures copies the linode fixtures, applying edit to each decoded response.
func fixtures(t *testing.T, edit func(name string, doc map[string]any)) string {
	t.Helper()

	src := filepath.Join(root, "testdata", linode.ID)
	dst := t.TempDir()
	entries, rErr := os.ReadDir(src)

	if rErr != nil {
		t.Fatal(rErr)
	}

	for _, e := range entries {
		b, fErr := os.ReadFile(filepath.Join(src, e.Name()))

		if fErr != nil {
			t.Fatal(fErr)
		}

		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()

		var doc map[string]any

		if err := dec.Decode(&doc); err != nil {
			t.Fatal(err)
		}

		edit(e.Name(), doc)
		out, mErr := json.Marshal(doc)

		if mErr != nil {
			t.Fatal(mErr)
		}

		if err := os.WriteFile(filepath.Join(dst, e.Name()), out, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return dst
}

func sourceStatus(t *testing.T, s *model.Status) *model.SourceStatus {
	t.Helper()

	for _, st := range s.GetSources() {
		if st.GetId() == linode.ID {
			return st
		}
	}

	t.Fatal("no linode status")

	return nil
}

// TestDeterminism proves that a data file is byte-identical across runs when upstream prices have not changed,
// even when the upstream response order changes and the runs happen on different days.
func TestDeterminism(t *testing.T) {
	h := newHarness(t)
	recorded := filepath.Join(root, "testdata", linode.ID)
	st := sourceStatus(t, h.run(recorded, day1, nil))

	if st.GetState() != model.SourceState_SOURCE_STATE_OK || st.GetRecords() == 0 {
		t.Fatalf("first run: %v", st)
	}

	first := h.snapshot()

	reversed := fixtures(t, func(_ string, doc map[string]any) {
		if data, ok := doc["data"].([]any); ok {
			slices.Reverse(data)
		}
	})

	h.run(reversed, day1.Add(time.Hour), &model.Status{Sources: []*model.SourceStatus{st}})
	h.run(recorded, day1.Add(49*time.Hour), nil)

	second := h.snapshot()

	if len(first) != len(second) {
		t.Fatalf("file set changed: %v -> %v", first, second)
	}

	for p, sum := range first {
		if second[p] != sum {
			t.Errorf("%s changed between runs with unchanged upstream prices", p)
		}
	}

	if _, err := os.Stat(filepath.Join(h.data, store.Version, "changes")); !os.IsNotExist(err) {
		t.Error("a changes file was written although nothing changed")
	}
}

// TestCanonicalIgnoresProtojsonWhitespace shows that the published bytes do not depend on protojson's randomized whitespace.
func TestCanonicalIgnoresProtojsonWhitespace(t *testing.T) {
	h := newHarness(t)
	h.run(filepath.Join(root, "testdata", linode.ID), day1, nil)

	b, rErr := os.ReadFile(filepath.Join(h.data, store.CloudPath("linode", "us-east")))

	if rErr != nil {
		t.Fatal(rErr)
	}

	var compact, spaced bytes.Buffer

	if err := json.Compact(&compact, b); err != nil {
		t.Fatal(err)
	}

	if err := json.Indent(&spaced, b, " ", "\t  "); err != nil {
		t.Fatal(err)
	}

	for _, variant := range [][]byte{compact.Bytes(), spaced.Bytes()} {
		c, cErr := store.Canonicalize(variant)

		if cErr != nil || !bytes.Equal(c, b) {
			t.Fatal("canonical form depends on input whitespace")
		}
	}

	f := &model.CloudOfferFile{}

	if err := store.Unmarshal(b, f); err != nil {
		t.Fatal(err)
	}

	again, mErr := store.Marshal(f)

	if mErr != nil || !bytes.Equal(again, b) {
		t.Fatal("unmarshal + marshal is not the identity on a published file")
	}
}

// TestForcedErrorKeepsFile forces a collector error: the previous file stays in place and the status becomes FAILED, then STALE.
func TestForcedErrorKeepsFile(t *testing.T) {
	h := newHarness(t)
	ok := sourceStatus(t, h.run(filepath.Join(root, "testdata", linode.ID), day1, nil))
	before := h.snapshot()
	empty := t.TempDir()

	failed := sourceStatus(t, h.run(empty, day1.Add(24*time.Hour), &model.Status{Sources: []*model.SourceStatus{ok}}))

	if failed.GetState() != model.SourceState_SOURCE_STATE_FAILED || failed.GetMessage() != "http_status 404" {
		t.Fatalf("want FAILED with http_status 404, got %v", failed)
	}

	if failed.GetRecords() != ok.GetRecords() || !failed.GetLastSuccess().AsTime().Equal(ok.GetLastSuccess().AsTime()) {
		t.Fatalf("failed status lost records or last_success: %v", failed)
	}

	stale := sourceStatus(t, h.run(empty, day1.Add(73*time.Hour), &model.Status{Sources: []*model.SourceStatus{failed}}))

	if stale.GetState() != model.SourceState_SOURCE_STATE_STALE {
		t.Fatalf("want STALE after 3 days, got %v", stale)
	}

	after := h.snapshot()

	for p, sum := range before {
		if after[p] != sum {
			t.Errorf("%s changed although the collector failed", p)
		}
	}
}

// TestCountDropGuard rejects a file that lost more than 30% of its records.
func TestCountDropGuard(t *testing.T) {
	h := newHarness(t)
	h.run(filepath.Join(root, "testdata", linode.ID), day1, nil)
	before := h.snapshot()

	// The dedicated and premium plans lose their prices: the listings keep the shape and size the collector's own format
	// checks require, but the records fall by more than 30%.
	shrunk := fixtures(t, func(name string, doc map[string]any) {
		if !strings.Contains(name, "linode_types") {
			return
		}

		for _, item := range doc["data"].([]any) {
			typ := item.(map[string]any)

			if typ["class"] == "dedicated" || typ["class"] == "premium" {
				typ["price"], typ["region_prices"] = map[string]any{}, []any{}
			}
		}
	})

	st := sourceStatus(t, h.run(shrunk, day1.Add(time.Hour), nil))

	if st.GetState() != model.SourceState_SOURCE_STATE_FAILED || st.GetMessage() != "guard "+validate.ClassCountDrop {
		t.Fatalf("want FAILED by the count-drop guard, got %v", st)
	}

	if after := h.snapshot(); after[filepath.FromSlash("/"+store.CloudPath("linode", "us-east"))] != before[filepath.FromSlash("/"+store.CloudPath("linode", "us-east"))] {
		t.Fatal("rejected file overwrote the previous one")
	}
}

// TestPriceChangeIsRecorded writes a ChangeSet entry and flags a move above 50%.
func TestPriceChangeIsRecorded(t *testing.T) {
	h := newHarness(t)
	h.run(filepath.Join(root, "testdata", linode.ID), day1, nil)

	doubled := fixtures(t, func(name string, doc map[string]any) {
		if !strings.Contains(name, "linode_types") {
			return
		}

		for _, item := range doc["data"].([]any) {
			typ := item.(map[string]any)

			if typ["id"] == "g6-nanode-1" {
				typ["price"].(map[string]any)["hourly"] = json.Number("0.02")
			}
		}
	})

	st := sourceStatus(t, h.run(doubled, day1.Add(time.Hour), nil))

	if st.GetState() != model.SourceState_SOURCE_STATE_OK || !strings.HasPrefix(st.GetMessage(), "large_price_move ") {
		t.Fatalf("want OK with large_price_move, got %v", st)
	}

	cs := &model.ChangeSet{}

	if ok, lErr := store.Load(h.data, store.ChangesPath(day1), cs); !ok || lErr != nil {
		t.Fatalf("changes file missing: %v", lErr)
	}

	if len(cs.GetChanges()) == 0 || cs.GetDate() != "2026-12-14" {
		t.Fatalf("unexpected change set: %v", cs)
	}

	for _, c := range cs.GetChanges() {
		if c.GetChange() != model.ChangeType_CHANGE_TYPE_CHANGED || !c.GetLargePriceMove() || !strings.Contains(c.GetId(), ":g6-nanode-1:") {
			t.Fatalf("unexpected change: %v", c)
		}
	}

	// Reverting the price the same day nets the day's change set out to nothing.
	h.run(filepath.Join(root, "testdata", linode.ID), day1.Add(2*time.Hour), nil)

	if _, err := os.Stat(filepath.Join(h.data, store.ChangesPath(day1))); !os.IsNotExist(err) {
		t.Fatal("a reverted change left a changes file behind")
	}
}

type credentialed struct{ collector.Collector }

func (credentialed) RequiredEnv() []string { return []string{"RESOURCE_PRICING_TEST_UNSET_SECRET"} }

// TestMissingCredentialsSkip skips a source whose secret is unset.
func TestMissingCredentialsSkip(t *testing.T) {
	h := newHarness(t)
	h.sources[0].RequiredEnv = []string{"RESOURCE_PRICING_TEST_UNSET_SECRET"}
	c := credentialed{linode.New(collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{t.TempDir()}})))}
	cfg := Config{DataDir: h.data, LicenseFile: filepath.Join(root, "licenses", "ODbL-1.0.txt"), Schemas: h.schemas, Sources: h.sources, Collectors: map[string]collector.Collector{linode.ID: c}, Now: day1, Cadence: collector.Daily, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	status, rErr := Run(context.Background(), cfg)

	if rErr != nil {
		t.Fatal(rErr)
	}

	if st := sourceStatus(t, status); st.GetState() != model.SourceState_SOURCE_STATE_SKIPPED_NO_CREDENTIALS {
		t.Fatalf("want SKIPPED_NO_CREDENTIALS, got %v", st)
	}
}

// TestRegistryMatchesSources keeps the collector declarations and sources.yaml in agreement.
func TestRegistryMatchesSources(t *testing.T) {
	h := newHarness(t)
	cfg := Config{Sources: h.registry, Collectors: collector.Build(collector.NewHTTPClient())}

	if err := checkConfig(cfg); err != nil {
		t.Fatal(err)
	}

	cfg.Only = "no-such-source"

	if err := checkConfig(cfg); err == nil {
		t.Fatal("an unknown --source was accepted")
	}
}

// TestSourceTimingLogged logs each source's duration and HTTP work when its collection returns, with no URL.
func TestSourceTimingLogged(t *testing.T) {
	h := newHarness(t)
	var logged bytes.Buffer
	client := collector.NewReplayClient(filepath.Join(root, "testdata", linode.ID))
	cfg := Config{DataDir: h.data, LicenseFile: filepath.Join(root, "licenses", "ODbL-1.0.txt"), Schemas: h.schemas, Sources: h.sources, Collectors: map[string]collector.Collector{linode.ID: linode.New(client)}, Now: day1, Cadence: collector.Daily, Log: slog.New(slog.NewJSONHandler(&logged, nil))}

	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	var line map[string]any

	for l := range strings.Lines(logged.String()) {
		if strings.Contains(l, `"source collected"`) {
			if err := json.Unmarshal([]byte(l), &line); err != nil {
				t.Fatal(err)
			}
		}
	}

	if line == nil || line["source"] != linode.ID || line["outcome"] != "ok" {
		t.Fatalf("no timing line for linode in:\n%s", logged.String())
	}

	if line["requests"].(float64) < 1 || line["bytes"].(float64) < 1 || line["retries"].(float64) != 0 {
		t.Fatalf("counts: %v", line)
	}

	for _, k := range []string{"queued", "duration", "limiter_wait", "backoff_wait", "http_429", "http_5xx"} {
		if _, ok := line[k]; !ok {
			t.Errorf("missing %s: %v", k, line)
		}
	}

	if strings.Contains(logged.String(), "://") {
		t.Fatalf("log holds a URL:\n%s", logged.String())
	}
}

// TestAllDailySourcesRunAtOnce keeps maxParallel at or above the number of daily sources, so no source waits for a slot.
func TestAllDailySourcesRunAtOnce(t *testing.T) {
	daily := 0

	for _, s := range newHarness(t).registry {
		if s.Cadence == collector.Daily {
			daily++
		}
	}

	if daily > maxParallel {
		t.Fatalf("%d daily sources, maxParallel %d", daily, maxParallel)
	}
}
