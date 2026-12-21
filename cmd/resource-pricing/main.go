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

// Command resource-pricing collects public list prices into the data tree and builds the published site.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	_ "github.com/dc3-network/resource-pricing/pkg/collector/all"
	"github.com/dc3-network/resource-pricing/pkg/heartbeat"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/pipeline"
	"github.com/dc3-network/resource-pricing/pkg/site"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"github.com/smoxy-io/goSDK/util/errors"
)

// maxStatusBytes bounds the previous status.json; it is 388 bytes for seven sources (measured 2026-12-17).
const maxStatusBytes = 16 << 20

const usage = "usage: resource-pricing <collect|validate-data|site|record-fixtures|heartbeat> [flags]"

var (
	ErrUsage        = errors.New(usage)
	ErrPrevious     = errors.New("previous status: %s")
	ErrInvalidData  = errors.New("%d invalid data files")
	ErrNoStatusFile = errors.New("--status-out is required")

	log = slog.New(slog.NewTextHandler(os.Stderr, nil))
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := run(ctx, os.Args[1:]); err != nil {
		log.Error(err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return ErrUsage
	}

	cmds := map[string]func(context.Context, []string) error{"collect": collect, "validate-data": validateData, "site": buildSite, "record-fixtures": recordFixtures, "heartbeat": checkHeartbeat}
	cmd, ok := cmds[args[0]]

	if !ok {
		return ErrUsage
	}

	return cmd(ctx, args[1:])
}

func collect(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	dataDir := fs.String("data", "build/data", "data tree directory")
	schemaDir := fs.String("schema", "schema", "generated JSON Schema directory")
	sourcesFile := fs.String("sources", "sources/sources.yaml", "source registry")
	manualDir := fs.String("manual", "manual", "hand-curated source files")
	license := fs.String("license", "licenses/ODbL-1.0.txt", "data licence text")
	statusOut := fs.String("status-out", "", "where to write the new status.json")
	previous := fs.String("previous-status", "", "previous status.json: a URL or a file; a missing file or a 404 means no history, any other failure stops the run")
	only := fs.String("source", "", "collect only this source id")
	cadence := fs.String("cadence", string(collector.Daily), "collect sources of this cadence")
	replay := fs.String("replay", "", "serve upstream responses from the fixtures under this directory (testdata) instead of the network")
	now := fs.String("now", "", "run time (RFC 3339); defaults to the current time")
	acceptDrop := fs.String("accept-drop", "", "comma-separated source ids whose record-count drop guards this run skips (a retired region or a shrunk file)")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if *statusOut == "" {
		return ErrNoStatusFile
	}

	runAt, tErr := parseNow(*now)

	if tErr != nil {
		return tErr
	}

	schemas, sErr := validate.LoadSchemas(*schemaDir)

	if sErr != nil {
		return sErr
	}

	sources, lErr := collector.LoadSources(*sourcesFile)

	if lErr != nil {
		return lErr
	}

	client := collector.NewHTTPClient()

	if *replay != "" {
		dirs, gErr := filepath.Glob(filepath.Join(*replay, "*"))

		if gErr != nil {
			return gErr
		}

		client = collector.NewReplayClient(dirs...)
	}

	prev, pErr := previousStatus(ctx, client, *previous)

	if pErr != nil {
		return pErr
	}

	cfg := pipeline.Config{DataDir: *dataDir, ManualDir: *manualDir, LicenseFile: *license, Schemas: schemas, Sources: sources, Collectors: collector.Build(client), Previous: prev, Now: runAt, Only: *only, Cadence: collector.Cadence(*cadence), AcceptDrop: idList(*acceptDrop), IgnoreCredentials: *replay != "", Log: log}
	status, rErr := pipeline.Run(ctx, cfg)

	if rErr != nil {
		return rErr
	}

	_, wErr := store.Write(filepath.Dir(*statusOut), filepath.Base(*statusOut), status)

	return wErr
}

// previousStatus loads the last published status; a missing file or a 404 means there is none.
func previousStatus(ctx context.Context, client *collector.HTTPClient, src string) (*model.Status, error) {
	status := &model.Status{}

	if src == "" {
		return status, nil
	}

	if !strings.Contains(src, "://") {
		if _, err := store.Load(filepath.Dir(src), filepath.Base(src), status); err != nil {
			return nil, ErrPrevious.WithVars(err.Error())
		}

		return status, nil
	}

	// The client retries network errors, 429 and 5xx. Any other failure stops the run: starting without the published status
	// would reset every source's last_success (so a failing source never turns STALE) and, under --source, drop the other
	// sources from status.json. Only a 404, a site that was never deployed, means there is no history.
	b, fErr := client.GetBytes(ctx, src, nil, maxStatusBytes)

	if e, ok := fErr.(*collector.Error); ok && e.Status == http.StatusNotFound {
		log.Warn("no previous status published; starting without status history")

		return status, nil
	}

	if fErr != nil {
		return nil, ErrPrevious.WithVars(fErr.Error())
	}

	if err := store.Unmarshal(b, status); err != nil {
		return nil, ErrPrevious.WithVars(err.Error())
	}

	return status, nil
}

func validateData(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("validate-data", flag.ContinueOnError)
	dataDir := fs.String("data", "build/data", "data tree directory")
	schemaDir := fs.String("schema", "schema", "generated JSON Schema directory")
	sourcesFile := fs.String("sources", "sources/sources.yaml", "source registry; a provider, vendor or publisher file no source publishes is invalid")

	if err := fs.Parse(args); err != nil {
		return err
	}

	schemas, sErr := validate.LoadSchemas(*schemaDir)

	if sErr != nil {
		return sErr
	}

	sources, lErr := collector.LoadSources(*sourcesFile)

	if lErr != nil {
		return lErr
	}

	invalid := validate.DataTree(*dataDir, schemas, collector.Owners(sources), func(rel string, problem error) {
		log.Error("invalid data file", "path", rel, "error", problem.Error())
	})

	if invalid > 0 {
		return ErrInvalidData.WithVars(invalid)
	}

	return nil
}

func buildSite(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("site", flag.ContinueOnError)
	dataDir := fs.String("data", "build/data", "data tree directory")
	schemaDir := fs.String("schema", "schema", "generated JSON Schema directory")
	statusFile := fs.String("status", "build/status.json", "status.json of this run")
	sourcesFile := fs.String("sources", "sources/sources.yaml", "source registry; a provider, vendor or publisher file no source publishes fails the build")
	license := fs.String("license", "licenses/ODbL-1.0.txt", "data licence text")
	out := fs.String("out", "build/site", "site output directory")
	now := fs.String("now", "", "build time (RFC 3339); defaults to the current time")

	if err := fs.Parse(args); err != nil {
		return err
	}

	runAt, tErr := parseNow(*now)

	if tErr != nil {
		return tErr
	}

	schemas, sErr := validate.LoadSchemas(*schemaDir)

	if sErr != nil {
		return sErr
	}

	sources, lErr := collector.LoadSources(*sourcesFile)

	if lErr != nil {
		return lErr
	}

	return site.Build(site.Config{DataDir: *dataDir, SchemaDir: *schemaDir, StatusFile: *statusFile, LicenseFile: *license, OutDir: *out, Schemas: schemas, Owners: collector.Owners(sources), Now: runAt})
}

func recordFixtures(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("record-fixtures", flag.ContinueOnError)
	source := fs.String("source", "", "source id to record")
	dir := fs.String("testdata", "testdata", "fixture root; files go to <testdata>/<source>/")

	if err := fs.Parse(args); err != nil {
		return err
	}

	rec := &collector.RecordTransport{Dir: filepath.Join(*dir, *source), Base: http.DefaultTransport}
	c, ok := collector.Build(collector.NewRecordClient(rec))[*source]

	if !ok {
		return pipeline.ErrUnknownSource.WithVars(*source, strings.Join(collector.IDs(), ", "))
	}

	if t, isTrimmer := c.(collector.Trimmer); isTrimmer {
		rec.Trim = t.TrimFixture
	}

	res, cErr := c.Collect(ctx)

	if rec.Err != nil {
		return rec.Err
	}

	if cErr != nil {
		return cErr
	}

	log.Info("recorded fixtures", "source", *source, "offers", len(res.Offers), "prices", len(res.Prices), "rates", len(res.Rates.GetRates()))

	return nil
}

func checkHeartbeat(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("heartbeat", flag.ContinueOnError)
	statusURL := fs.String("status-url", "https://dc3-network.github.io/resource-pricing/v1/status.json", "published status.json")
	repo := fs.String("repo", os.Getenv("GITHUB_REPOSITORY"), "owner/name")
	statusFile := fs.String("status-file", "", "local status.json, read instead of --status-url (which the issue still links)")
	workflows := fs.String("workflows", ".github/workflows/collect-daily.yml,.github/workflows/collect-hourly.yml", "comma-separated collect workflow paths")
	jobs := fs.String("jobs", "", "comma-separated name=result job results of the checked run, e.g. collect=success,publish=failure")
	runURL := fs.String("run-url", "", "the checked run, linked from the issue")

	if err := fs.Parse(args); err != nil {
		return err
	}

	var results []heartbeat.Job

	for _, j := range idList(*jobs) {
		name, result, _ := strings.Cut(j, "=")
		results = append(results, heartbeat.Job{Name: name, Result: result})
	}

	return heartbeat.Check(ctx, heartbeat.Config{StatusURL: *statusURL, StatusFile: *statusFile, Repo: *repo, Token: os.Getenv("GITHUB_TOKEN"), Workflows: strings.Split(*workflows, ","), Jobs: results, RunURL: *runURL, Log: log})
}

// idList splits a comma-separated list of ids, ignoring blanks and surrounding spaces.
func idList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

func parseNow(s string) (time.Time, error) {
	if s == "" {
		return time.Now().UTC(), nil
	}

	return time.Parse(time.RFC3339, s)
}
