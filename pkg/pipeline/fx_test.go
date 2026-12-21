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
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"google.golang.org/protobuf/proto"
)

// fxFixed is an FX collector of publisher "bank" that returns a copy of its file, or fails with err when it is set.
type fxFixed struct {
	file *model.FxRateFile
	err  error
}

func (f *fxFixed) ID() string                 { return "bank-fx" }
func (f *fxFixed) Kind() model.FileKind       { return model.FileKind_FILE_KIND_FX }
func (f *fxFixed) Provider() string           { return "bank" }
func (f *fxFixed) Cadence() collector.Cadence { return collector.Daily }
func (f *fxFixed) RequiredEnv() []string      { return nil }

func (f *fxFixed) Collect(_ context.Context) (*collector.Result, error) {
	if f.err != nil {
		return nil, f.err
	}

	return &collector.Result{Rates: proto.CloneOf(f.file)}, nil
}

// fxRates is a file of EUR rates on date, unsorted as a collector may return them, with USD at usd.
func fxRates(date string, usd string) *model.FxRateFile {
	return &model.FxRateFile{Base: "EUR", Date: date, Rates: []*model.FxRate{{Id: "bank:eur:usd", Currency: "USD", Rate: usd, Source: "bank-fx"}, {Id: "bank:eur:jpy", Currency: "JPY", Rate: "172.87", Source: "bank-fx"}}}
}

// TestFxSource publishes an FX file at fx/<publisher>.json, sorted, with the publisher set by the pipeline; records a day's rate
// move as a change without failing the source, flags a move over 50% without failing it either, and keeps the file when the
// source fails.
func TestFxSource(t *testing.T) {
	s := src("bank-fx", "fx", collector.MethodAPI, collector.Daily)
	s.Provider = "bank"
	cfg := baseConfig(t, []collector.Source{s})
	c := &fxFixed{file: fxRates("2026-12-11", "1.0704")}
	cfg.Collectors = map[string]collector.Collector{c.ID(): c}

	st := run1(t, cfg)["bank-fx"]
	f := &model.FxRateFile{}

	if ok, err := store.Load(cfg.DataDir, store.FxPath("bank"), f); !ok || err != nil || st.GetState() != model.SourceState_SOURCE_STATE_OK || st.GetRecords() != 2 {
		t.Fatalf("first run: %v %v %v", ok, err, st)
	}

	if f.GetPublisher() != "bank" || f.GetDate() != "2026-12-11" || f.GetRates()[0].GetId() != "bank:eur:jpy" || f.GetRates()[1].GetRate() != "1.0704" {
		t.Fatalf("file %v", f)
	}

	if invalid := validate.DataTree(cfg.DataDir, cfg.Schemas, collector.Owners(cfg.Sources), func(string, error) {}); invalid != 0 {
		t.Fatalf("%d invalid files written", invalid)
	}

	// The next working day: the rate moves, as rates do, and the move is a change, not a failure.
	cfg.Now = day1.Add(24 * time.Hour)
	c.file = fxRates("2026-12-14", "1.0711")
	st = run1(t, cfg)["bank-fx"]
	cs := &model.ChangeSet{}

	if ok, err := store.Load(cfg.DataDir, store.ChangesPath(cfg.Now), cs); !ok || err != nil || st.GetState() != model.SourceState_SOURCE_STATE_OK || st.GetMessage() != "" {
		t.Fatalf("second run: %v %v %v", ok, err, st)
	}

	if ch := cs.GetChanges(); len(ch) != 1 || ch[0].GetId() != "bank:eur:usd" || ch[0].GetChange() != model.ChangeType_CHANGE_TYPE_CHANGED || ch[0].GetOld().GetFx().GetRate() != "1.0704" || ch[0].GetNew().GetFx().GetRate() != "1.0711" || ch[0].GetLargePriceMove() {
		t.Fatalf("changes %v", ch)
	}

	// A move over 50% is flagged, not failed.
	c.file = fxRates("2026-12-15", "2.5")
	st = run1(t, cfg)["bank-fx"]

	if st.GetState() != model.SourceState_SOURCE_STATE_OK || st.GetMessage() != "large_price_move 1" {
		t.Fatalf("large move: %v", st)
	}

	// A failing run keeps the file.
	c.err = collector.Fail(collector.ClassFormat)
	st = run1(t, cfg)["bank-fx"]

	if ok, err := store.Load(cfg.DataDir, store.FxPath("bank"), f); !ok || err != nil || st.GetState() != model.SourceState_SOURCE_STATE_FAILED || st.GetRecords() != 2 || f.GetDate() != "2026-12-15" {
		t.Fatalf("failed run: %v %v %v", ok, err, st)
	}

	// An empty result is rejected by the guards and keeps the file too.
	c.err, c.file = nil, &model.FxRateFile{}

	if st = run1(t, cfg)["bank-fx"]; st.GetState() != model.SourceState_SOURCE_STATE_FAILED || st.GetMessage() != "guard no_records" {
		t.Fatalf("empty run: %v", st)
	}

	// Marked redistribute: no, the source's file is removed.
	cfg.Sources[0].Redistribute = collector.RedistributeNo
	run1(t, cfg)

	if ok, _ := store.Load(cfg.DataDir, store.FxPath("bank"), f); ok {
		t.Fatal("file of a redistribute: no source kept")
	}
}

// TestManualFxSource publishes a hand-curated FX file from manual/<id>.json.
func TestManualFxSource(t *testing.T) {
	s := src("bank-fx", "fx", collector.MethodManual, collector.Daily)
	s.Provider = "bank"
	cfg := baseConfig(t, []collector.Source{s})
	file := fxRates("2026-12-11", "1.0704")
	file.Publisher = "bank"

	if _, err := store.Write(cfg.ManualDir, "bank-fx.json", file); err != nil {
		t.Fatal(err)
	}

	if st := run1(t, cfg)["bank-fx"]; st.GetState() != model.SourceState_SOURCE_STATE_OK || st.GetRecords() != 2 {
		t.Fatalf("got %v", st)
	}
}
