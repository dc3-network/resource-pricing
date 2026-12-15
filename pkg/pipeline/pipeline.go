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

// Package pipeline runs collectors and turns their output into the data tree:
// collect -> normalize -> validate -> write -> diff, with per-source status.
package pipeline

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"github.com/smoxy-io/goSDK/util/errors"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// staleAfter is how long a failing source stays FAILED before it becomes STALE.
const staleAfter = 72 * time.Hour

// collectTimeout bounds one collector run.
const collectTimeout = 20 * time.Minute

// maxParallel is how many collectors run at once.
const maxParallel = 4

var (
	ErrUnknownSource = errors.New("unknown source %q; known sources: %s")
	ErrNoCollector   = errors.New("source %q (method %s) has no registered collector")
	ErrNoSource      = errors.New("collector %q has no entry in the sources file")
	ErrLicense       = errors.New("copy data licence: %s")
)

// Config is one pipeline run.
type Config struct {
	DataDir     string
	ManualDir   string
	LicenseFile string
	Schemas     *validate.Schemas
	Sources     []collector.Source
	Collectors  map[string]collector.Collector
	Previous    *model.Status
	Now         time.Time
	// Only restricts the run to one source id; empty runs every source of Cadence.
	Only    string
	Cadence collector.Cadence
	// IgnoreCredentials runs collectors whose RequiredEnv is unset (fixture replay only).
	IgnoreCredentials bool
	Log               *slog.Logger
}

// Run collects the selected sources and returns the new status. A failing source never fails the run;
// only configuration errors do. Sources are collected concurrently, then validated and written one at a time in id order,
// so the data tree and the day's change set never depend on which collector finished first.
func Run(ctx context.Context, cfg Config) (*model.Status, error) {
	if err := checkConfig(cfg); err != nil {
		return nil, err
	}

	if err := copyLicense(cfg); err != nil {
		return nil, err
	}

	prev := map[string]*model.SourceStatus{}

	for _, s := range cfg.Previous.GetSources() {
		prev[s.GetId()] = s
	}

	r := &run{cfg: cfg, now: timestamppb.New(cfg.Now.UTC().Truncate(time.Second))}
	out := &model.Status{}
	var jobs []*job

	for _, src := range cfg.Sources {
		if (cfg.Only != "" && src.ID != cfg.Only) || (cfg.Only == "" && src.Cadence != cfg.Cadence) {
			if p, ok := prev[src.ID]; ok {
				out.Sources = append(out.Sources, p)
			}

			continue
		}

		jobs = append(jobs, r.start(src, prev[src.ID]))
	}

	r.collect(ctx, jobs)

	for _, j := range jobs {
		st := r.finish(j)
		cfg.Log.Info("source done", "source", j.src.ID, "state", st.GetState().String(), "records", st.GetRecords(), "message", st.GetMessage())
		out.Sources = append(out.Sources, st)
	}

	slices.SortFunc(out.Sources, func(a *model.SourceStatus, b *model.SourceStatus) int {
		return strings.Compare(a.GetId(), b.GetId())
	})

	return out, nil
}

func checkConfig(cfg Config) error {
	ids := make([]string, 0, len(cfg.Sources))

	for _, s := range cfg.Sources {
		ids = append(ids, s.ID)
		c, ok := cfg.Collectors[s.ID]

		if s.Method == collector.MethodManual {
			continue
		}

		if !ok {
			return ErrNoCollector.WithVars(s.ID, s.Method)
		}

		if err := collector.CheckDeclarations(s, c); err != nil {
			return err
		}
	}

	for id := range cfg.Collectors {
		if !slices.Contains(ids, id) {
			return ErrNoSource.WithVars(id)
		}
	}

	if cfg.Only != "" && !slices.Contains(ids, cfg.Only) {
		return ErrUnknownSource.WithVars(cfg.Only, strings.Join(ids, ", "))
	}

	return nil
}

func copyLicense(cfg Config) error {
	b, rErr := os.ReadFile(cfg.LicenseFile)

	if rErr != nil {
		return ErrLicense.WithVars(rErr.Error())
	}

	return store.WriteBytes(cfg.DataDir, "LICENSE", b)
}

type run struct {
	cfg Config
	now *timestamppb.Timestamp
}

// job is one selected source. A job without a collector was settled by start and is not collected.
type job struct {
	src   collector.Source
	st    *model.SourceStatus
	c     collector.Collector
	prior published
	res   *collector.Result
	err   error
}

// start settles disabled and credential-less sources and prepares the rest for collection.
func (r *run) start(src collector.Source, prev *model.SourceStatus) *job {
	prior := load(r.cfg.DataDir, src)
	j := &job{src: src, prior: prior, st: &model.SourceStatus{Id: src.ID, LastAttempt: r.now, LastSuccess: prev.GetLastSuccess(), Records: int32(len(prior.records))}}

	if !src.Built() {
		j.st.State = model.SourceState_SOURCE_STATE_DISABLED

		return j
	}

	c := r.collectorFor(src)

	if missing := collector.MissingEnv(c); len(missing) > 0 && !r.cfg.IgnoreCredentials {
		j.st.State = model.SourceState_SOURCE_STATE_SKIPPED_NO_CREDENTIALS
		j.st.Message = "missing " + strings.Join(missing, ", ")

		return j
	}

	j.c = c

	return j
}

// collect runs the collectors of jobs, at most maxParallel at a time. Collectors share the client's per-host rate limits.
func (r *run) collect(ctx context.Context, jobs []*job) {
	var wg sync.WaitGroup

	sem := make(chan struct{}, maxParallel)

	for _, j := range jobs {
		if j.c == nil {
			continue
		}

		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()

			cctx, cancel := context.WithTimeout(ctx, collectTimeout)
			defer cancel()

			j.res, j.err = j.c.Collect(cctx)
		})
	}

	wg.Wait()
}

// finish validates and writes the records of a collected job and returns its status.
func (r *run) finish(j *job) *model.SourceStatus {
	st := j.st

	if j.c == nil {
		return st
	}

	if j.err != nil {
		return r.fail(st, j.err)
	}

	files, records, eErr := encode(j.src, j.res)

	if eErr != nil {
		return r.fail(st, eErr)
	}

	moves, wErr := r.write(files, records, j.prior)

	if wErr != nil {
		return r.fail(st, wErr)
	}

	st.State = model.SourceState_SOURCE_STATE_OK
	st.LastSuccess = r.now
	st.Records = int32(len(records))

	if moves > 0 {
		st.Message = "large_price_move " + strconv.Itoa(moves)
	}

	return st
}

func (r *run) collectorFor(src collector.Source) collector.Collector {
	if src.Method == collector.MethodManual {
		return &manual{src: src, dir: r.cfg.ManualDir}
	}

	return r.cfg.Collectors[src.ID]
}

// write validates the new files, writes them, removes the files they replace and records the changes.
// It returns the number of large price moves. Nothing is written unless every file passes.
func (r *run) write(files []dataFile, records []*model.Record, prior published) (int, error) {
	for _, f := range files {
		if err := validate.FileSize(f.rel, len(f.b)); err != nil {
			return 0, err
		}

		if err := r.cfg.Schemas.Validate(validate.SchemaFile(f.msg), f.b); err != nil {
			return 0, err
		}

		if err := guards(f.msg); err != nil {
			return 0, err
		}
	}

	count := len(prior.records)

	if err := validate.CountDrop(count, len(records)); err != nil {
		return 0, err
	}

	written := make(map[string]bool, len(files))

	for _, f := range files {
		if err := store.WriteBytes(r.cfg.DataDir, f.rel, f.b); err != nil {
			return 0, err
		}

		written[f.rel] = true
	}

	for _, rel := range prior.paths {
		if written[rel] {
			continue
		}

		if err := store.Remove(r.cfg.DataDir, rel); err != nil {
			return 0, err
		}
	}

	// A source's first import is not a change.
	if count == 0 {
		return 0, nil
	}

	changes := store.Diff(prior.records, records)

	if len(changes) == 0 {
		return 0, nil
	}

	return store.LargeMoves(changes), r.recordChanges(changes)
}

func (r *run) recordChanges(changes []*model.Change) error {
	rel := store.ChangesPath(r.cfg.Now)
	cs := &model.ChangeSet{}

	if _, err := store.Load(r.cfg.DataDir, rel, cs); err != nil {
		return err
	}

	cs.Date = r.cfg.Now.UTC().Format(time.DateOnly)
	store.MergeChanges(cs, changes)

	if len(cs.GetChanges()) == 0 {
		return os.RemoveAll(filepath.Join(r.cfg.DataDir, filepath.FromSlash(rel)))
	}

	b, mErr := store.Marshal(cs)

	if mErr != nil {
		return mErr
	}

	if err := r.cfg.Schemas.Validate(validate.SchemaFile(cs), b); err != nil {
		return err
	}

	return store.WriteBytes(r.cfg.DataDir, rel, b)
}

// fail marks st FAILED, or STALE once the last success is older than staleAfter. The previous file is kept.
func (r *run) fail(st *model.SourceStatus, cause error) *model.SourceStatus {
	st.State = model.SourceState_SOURCE_STATE_FAILED
	st.Message = Classify(cause)

	if ls := st.GetLastSuccess(); ls != nil && r.cfg.Now.Sub(ls.AsTime()) > staleAfter {
		st.State = model.SourceState_SOURCE_STATE_STALE
	}

	r.cfg.Log.Warn("source failed", "source", st.GetId(), "class", st.GetMessage(), "detail", detail(cause))

	return st
}

// Classify maps an error to its publishable message: a fixed class plus, for HTTP errors, the status code.
func Classify(err error) string {
	switch e := err.(type) {
	case *collector.Error:
		return e.Error()
	case *validate.GuardError:
		return "guard " + e.Class
	}

	return collector.ClassInternal
}

// detail is logged, never published. Collector errors carry no upstream data by construction.
func detail(err error) string {
	if g, ok := err.(*validate.GuardError); ok {
		return g.Detail
	}

	return err.Error()
}

func guards(file proto.Message) error {
	switch f := file.(type) {
	case *model.CloudOfferFile:
		return validate.CloudFile(f)
	case *model.HardwarePriceFile:
		return validate.HardwareFile(f)
	}

	return collector.Fail(collector.ClassInternal)
}
