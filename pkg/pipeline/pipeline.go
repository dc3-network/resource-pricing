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
	"runtime/debug"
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
	"google.golang.org/protobuf/types/known/timestamppb"
)

// staleAfter is how long a failing source stays FAILED before it becomes STALE.
const staleAfter = 72 * time.Hour

// collectTimeout bounds one collector run. The slowest source, Azure, takes about 55 s from a workstation (measured
// 2026-12-20), but took 7.5 minutes on a GitHub-hosted runner on 2026-12-17 and hit a 10-minute bound on each of the next three
// days; the "source collected" log shows where such a run spends its time. Every source runs at once, so twenty minutes still
// fits the collect job's 45-minute timeout.
const collectTimeout = 20 * time.Minute

// maxParallel is how many collectors run at once. It is at least the number of daily sources (TestAllDailySourcesRunAtOnce),
// so all of them run in one round, none waits for a slot behind a slow one, and a run's collection is bounded by one
// collectTimeout, well inside the collect job's 45-minute limit. Collectors mostly wait on the network; sources on different
// hosts do not contend, and sources on one host share the client's per-host rate limit.
const maxParallel = 32

// noteDropAccepted marks, in status.message, a record-count drop accepted by Config.AcceptDrop.
const noteDropAccepted = "drop accepted"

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
	// AcceptDrop lists source ids whose record-count drop guards are skipped on this run: a maintainer's override for a
	// provider that retired a region or shrank a file.
	AcceptDrop []string
	// IgnoreCredentials runs collectors whose RequiredEnv is unset (fixture replay only).
	IgnoreCredentials bool
	Log               *slog.Logger
}

// Run collects the selected sources and returns the new status. Neither a failing source nor a file of an earlier run that no
// longer validates, which is removed or abridged (keep, abridgeInvalidChanges), fails the run; only configuration errors and a
// failure to write or remove a file outside a collected source's own writes do. Sources are collected concurrently, then
// validated and written one at a time in id order, so the data tree and the day's change set never depend on which collector
// finished first.
func Run(ctx context.Context, cfg Config) (*model.Status, error) {
	if err := checkConfig(cfg); err != nil {
		return nil, err
	}

	if err := copyLicense(cfg); err != nil {
		return nil, err
	}

	if err := removeUnpublished(cfg); err != nil {
		return nil, err
	}

	if err := abridgeInvalidChanges(cfg); err != nil {
		return nil, err
	}

	prev := map[string]*model.SourceStatus{}

	for _, s := range cfg.Previous.GetSources() {
		prev[s.GetId()] = s
	}

	r := &run{cfg: cfg, now: timestamppb.New(cfg.Now.UTC().Truncate(time.Second)), changes: newDayChanges(cfg)}
	out := &model.Status{}
	var jobs []*job

	for _, src := range cfg.Sources {
		if (cfg.Only != "" && src.ID != cfg.Only) || (cfg.Only == "" && src.Cadence != cfg.Cadence) {
			st, kErr := r.unselected(src, prev[src.ID])

			if kErr != nil {
				return nil, kErr
			}

			if st != nil {
				out.Sources = append(out.Sources, st)
			}

			continue
		}

		jobs = append(jobs, r.start(src, prev[src.ID]))
	}

	r.collect(ctx, jobs)

	for _, j := range jobs {
		st, fErr := r.finish(j)

		if fErr != nil {
			return nil, fErr
		}

		// The records are written; dropping them lets the next source's be collected while this one's are freed.
		j.res = nil
		cfg.Log.Info("source done", "source", j.src.ID, "state", st.GetState().String(), "records", st.GetRecords(), "message", st.GetMessage())
		out.Sources = append(out.Sources, st)
	}

	if err := r.changes.write(); err != nil {
		return nil, err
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

	for _, id := range append([]string{cfg.Only}, cfg.AcceptDrop...) {
		if id != "" && !slices.Contains(ids, id) {
			return ErrUnknownSource.WithVars(id, strings.Join(ids, ", "))
		}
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
	cfg     Config
	now     *timestamppb.Timestamp
	changes *dayChanges
}

// job is one selected source. A job without a collector was settled by start and is not collected.
type job struct {
	src collector.Source
	st  *model.SourceStatus
	c   collector.Collector
	res *collector.Result
	err error
}

// start settles the state of disabled and credential-less sources (finish checks their files) and prepares the rest for
// collection. The published files of a source are read only once collection is done, so they are not held in memory while
// every collector runs.
func (r *run) start(src collector.Source, prev *model.SourceStatus) *job {
	j := &job{src: src, st: &model.SourceStatus{Id: src.ID, LastAttempt: r.now, LastSuccess: prev.GetLastSuccess()}}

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
			queued := time.Now()
			sem <- struct{}{}
			defer func() { <-sem }()

			cctx, cancel := context.WithTimeout(ctx, collectTimeout)
			defer cancel()

			j.res, j.err = r.collectTimed(cctx, j.c, time.Since(queued))
		})
	}

	wg.Wait()
}

// collectTimed runs c and logs, as soon as it returns, how long it took and the HTTP work it did: the per-source timing that
// finish, run later in id order, cannot show. queued is how long the source waited for a collection slot. The log holds counts
// and durations only, never URLs.
func (r *run) collectTimed(ctx context.Context, c collector.Collector, queued time.Duration) (*collector.Result, error) {
	stats := &collector.Stats{}
	start := time.Now()
	res, cErr := r.collectOne(collector.WithStats(ctx, stats), c)
	n := stats.Snapshot()
	outcome := "ok"

	if cErr != nil {
		outcome = Classify(cErr)
	}

	r.cfg.Log.Info("source collected", "source", c.ID(), "outcome", outcome, "queued", queued.Round(time.Millisecond), "duration", time.Since(start).Round(time.Millisecond), "requests", n.Requests, "retries", n.Retries, "http_429", n.Throttled, "http_429_hosts", n.ThrottledHosts, "http_5xx", n.ServerErrors, "bytes", n.Bytes, "limiter_wait", n.LimiterWait.Round(time.Millisecond), "backoff_wait", n.BackoffWait.Round(time.Millisecond))

	return res, cErr
}

// collectOne runs c, turning a panic into an internal_error failure of that source alone. The panic value may hold upstream
// data, so only the stack is logged.
func (r *run) collectOne(ctx context.Context, c collector.Collector) (res *collector.Result, cErr error) {
	defer func() {
		if p := recover(); p != nil {
			r.cfg.Log.Error("collector panicked", "source", c.ID(), "stack", string(debug.Stack()))
			res, cErr = nil, collector.Fail(collector.ClassInternal)
		}
	}()

	return c.Collect(ctx)
}

// finish validates and writes the records of a collected job and returns its status. A source that is not collected, or whose
// collection fails, keeps its previous files when they still validate (see keep). It returns an error only when a file cannot be
// removed.
func (r *run) finish(j *job) (*model.SourceStatus, error) {
	st := j.st
	prior := load(r.cfg.DataDir, j.src)
	st.Records = int32(len(prior.records))

	if j.c == nil {
		return st, r.keep(j.src, st)
	}

	if j.err != nil {
		return st, r.keep(j.src, r.fail(st, j.err))
	}

	res, rErr := retain(j.res, prior.records, st.GetLastSuccess())

	if rErr != nil {
		return st, r.keep(j.src, r.fail(st, rErr))
	}

	files, records, eErr := encode(j.src, res)

	if eErr != nil {
		return st, r.keep(j.src, r.fail(st, eErr))
	}

	moves, written, wErr := r.write(j.src.ID, files, records, prior)

	if wErr != nil {
		return st, r.keep(j.src, r.fail(st, wErr))
	}

	st.State = model.SourceState_SOURCE_STATE_OK
	st.LastSuccess = r.now
	st.Records = int32(len(records))
	var notes []string

	if moves > 0 {
		notes = append(notes, "large_price_move "+strconv.Itoa(moves))
	}

	st.Message = strings.Join(append(notes, written...), "; ")

	return st, nil
}

func (r *run) collectorFor(src collector.Source) collector.Collector {
	if src.Method == collector.MethodManual {
		return &manual{src: src, dir: r.cfg.ManualDir}
	}

	return r.cfg.Collectors[src.ID]
}

// write validates the new files and their changes, writes the files, removes the files they replace and stages the changes for
// the day's change set. It returns the number of large price moves and notes for status.message: an accepted record-count drop
// and changes that could not be published in full. Nothing is written unless every file and the day's change set with these
// changes pass.
func (r *run) write(id string, files []dataFile, records []*model.Record, prior published) (int, []string, error) {
	// The same checks validate:data runs over the whole tree.
	for _, f := range files {
		if err := validate.File(r.cfg.Schemas, strings.TrimPrefix(f.rel, store.Version+"/"), f.b); err != nil {
			return 0, nil, err
		}
	}

	var notes []string
	accepted, dErr := r.dropGuards(id, files, len(records), prior)

	if dErr != nil {
		return 0, nil, dErr
	}

	if accepted {
		notes = append(notes, noteDropAccepted)
	}

	var changes []*model.Change

	// A source's first import is not a change.
	if len(prior.records) > 0 {
		changes = store.Diff(prior.records, records)
	}

	staged, note, sErr := r.changes.stage(changes)

	if sErr != nil {
		return 0, nil, sErr
	}

	if note != "" {
		notes = append(notes, note)
	}

	written := make(map[string]bool, len(files))

	for _, f := range files {
		if err := store.WriteBytes(r.cfg.DataDir, f.rel, f.b); err != nil {
			return 0, nil, err
		}

		written[f.rel] = true
	}

	for _, rel := range prior.paths {
		if written[rel] {
			continue
		}

		if err := store.Remove(r.cfg.DataDir, rel); err != nil {
			return 0, nil, err
		}
	}

	r.changes.commit(staged)

	return store.LargeMoves(changes), notes, nil
}

// dropGuards rejects new files that lose more than 30% of the source's records (validate.CountDrop) or of any one previous file
// (validate.FileDrops). For a source in AcceptDrop a drop is logged and accepted instead, and reported as true.
func (r *run) dropGuards(id string, files []dataFile, records int, prior published) (bool, error) {
	next := make(map[string]int, len(files))

	for _, f := range files {
		next[f.rel] = f.records
	}

	dErr := validate.CountDrop(len(prior.records), records)

	if dErr == nil {
		dErr = validate.FileDrops(prior.counts, next)
	}

	if dErr == nil {
		return false, nil
	}

	if !slices.Contains(r.cfg.AcceptDrop, id) {
		return false, dErr
	}

	r.cfg.Log.Warn("record-count drop accepted", "source", id, "detail", detail(dErr))

	return true, nil
}

// fail marks st FAILED, or STALE once the last success is older than staleAfter. The caller settles the previous files (keep).
func (r *run) fail(st *model.SourceStatus, cause error) *model.SourceStatus {
	st.State = model.SourceState_SOURCE_STATE_FAILED
	st.Message = Classify(cause)

	if ls := st.GetLastSuccess(); ls != nil && r.cfg.Now.Sub(ls.AsTime()) > staleAfter {
		st.State = model.SourceState_SOURCE_STATE_STALE
	}

	r.cfg.Log.Warn("source failed", "source", st.GetId(), "class", st.GetMessage(), "detail", detail(cause))

	return st
}

// Classify maps an error to its publishable message: a fixed class plus, for HTTP errors, the status code. A wrapped
// classified error keeps its class.
func Classify(err error) string {
	if e, ok := as[*collector.Error](err); ok {
		return e.Error()
	}

	if g, ok := as[*validate.GuardError](err); ok && g.Note != "" {
		return "guard " + g.Class + " " + g.Note
	}

	if g, ok := as[*validate.GuardError](err); ok {
		return "guard " + g.Class
	}

	return collector.ClassInternal
}

// detail is logged, never published. Collector errors carry no upstream data by construction.
func detail(err error) string {
	if g, ok := as[*validate.GuardError](err); ok {
		return g.Detail
	}

	return err.Error()
}

// as finds the first error of type T in err's tree, following Unwrap() error and Unwrap() []error as the standard errors.As does.
func as[T error](err error) (T, bool) {
	var zero T

	if t, ok := err.(T); ok {
		return t, true
	}

	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return as[T](u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if t, ok := as[T](e); ok {
				return t, true
			}
		}
	}

	return zero, false
}
