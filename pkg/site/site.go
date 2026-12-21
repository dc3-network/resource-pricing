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

// Package site builds the GitHub Pages artifact from the data tree, the run status and the generated schema.
package site

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"html/template"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"github.com/smoxy-io/goSDK/util/errors"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// MaxSiteBytes is the size budget of the published site: half the 1 GB Pages limit.
	MaxSiteBytes = 500 << 20
	// ChangesDays is how many days of changes files the site publishes: the UTC day of the build and the days before it. The
	// data branch keeps every changes file. It matches the 90 days of data branch history data:compact keeps.
	ChangesDays = 90
	License     = "ODbL-1.0"
	Attribution = "DC3 Network Inc."
)

var (
	ErrBuild      = errors.New("site build: %s")
	ErrOverBudget = errors.New("site is %d bytes; budget is %d")

	//go:embed index.html.tmpl
	indexTemplate string
	page          = template.Must(template.New("index").Funcs(template.FuncMap{"short": short, "state": state, "ts": ts}).Parse(indexTemplate))
)

// Config is one site build.
type Config struct {
	DataDir     string
	SchemaDir   string
	StatusFile  string
	LicenseFile string
	OutDir      string
	Schemas     *validate.Schemas
	// Owners are the owners of the files the registry's sources may publish (collector.Owners); nil skips the check.
	Owners map[string]bool
	Now    time.Time
}

// Build writes the site to cfg.OutDir, replacing anything there.
func Build(cfg Config) error {
	if err := os.RemoveAll(cfg.OutDir); err != nil {
		return ErrBuild.WithVars(err.Error())
	}

	files, dErr := copyData(cfg)

	if dErr != nil {
		return dErr
	}

	if err := copySchemas(cfg); err != nil {
		return err
	}

	if err := copyFile(cfg.LicenseFile, filepath.Join(cfg.OutDir, "LICENSE")); err != nil {
		return err
	}

	status := &model.Status{}
	b, rErr := os.ReadFile(cfg.StatusFile)

	if rErr != nil {
		return ErrBuild.WithVars("read status: " + rErr.Error())
	}

	if err := store.Unmarshal(b, status); err != nil {
		return err
	}

	index := &model.Index{SchemaVersion: store.Version, GeneratedAt: timestamppb.New(cfg.Now.UTC().Truncate(time.Second)), License: License, Attribution: Attribution, Files: files}

	for rel, m := range map[string]proto.Message{"index.json": index, "status.json": status} {
		if err := writeValidated(cfg, path.Join(store.Version, rel), m); err != nil {
			return err
		}
	}

	if err := writeIndexHTML(cfg, index, status); err != nil {
		return err
	}

	// The budget counts the output directory: what is published, without the changes files older than ChangesDays.
	return checkBudget(cfg.OutDir, MaxSiteBytes)
}

// copyData copies every data file under DataDir/v1 except changes files older than ChangesDays, validating each one, and returns
// their index entries.
func copyData(cfg Config) ([]*model.IndexFile, error) {
	var files []*model.IndexFile

	now := cfg.Now.UTC()
	first := time.Date(now.Year(), now.Month(), now.Day()-(ChangesDays-1), 0, 0, 0, 0, time.UTC)

	wErr := store.WalkData(cfg.DataDir, func(rel string, b []byte) error {
		keep, kErr := published(rel, first)

		if kErr != nil || !keep {
			return kErr
		}

		if err := validate.Owned(rel, cfg.Owners); err != nil {
			return ErrBuild.WithVars(err.Error())
		}

		m, dErr := validate.Decode(cfg.Schemas, rel, b)

		if dErr != nil {
			return ErrBuild.WithVars(rel + ": " + dErr.Error())
		}

		files = append(files, describe(rel, b, m))

		return store.WriteBytes(cfg.OutDir, path.Join(store.Version, rel), b)
	})

	if wErr != nil {
		return nil, ErrBuild.WithVars(wErr.Error())
	}

	return files, nil
}

// published reports whether the data file at rel is published: every file but a changes file for a day before first.
func published(rel string, first time.Time) (bool, error) {
	if !strings.HasPrefix(rel, "changes/") {
		return true, nil
	}

	day, pErr := time.Parse(time.DateOnly, strings.TrimSuffix(path.Base(rel), ".json"))

	if pErr != nil {
		return false, ErrBuild.WithVars("unexpected changes file " + rel)
	}

	return !day.Before(first), nil
}

// describe returns the index entry of a validated data file, decoded as m.
func describe(rel string, b []byte, m proto.Message) *model.IndexFile {
	sum := sha256.Sum256(b)
	entry := &model.IndexFile{Path: rel, Bytes: uint32(len(b)), Sha256: hex.EncodeToString(sum[:]), Schema: "schema/" + validate.SchemaFile(m)}
	// rel is cloud/<provider>/<region>.json, hardware/<vendor>.json, fx/<publisher>.json or changes/<yyyy>/<yyyy-mm-dd>.json;
	// validation checked it.
	parts := strings.Split(strings.TrimSuffix(rel, ".json"), "/")

	switch f := m.(type) {
	case *model.CloudOfferFile:
		entry.Kind, entry.Provider, entry.Region, entry.Records = model.FileKind_FILE_KIND_CLOUD, parts[1], parts[2], int32(len(f.GetOffers()))
	case *model.HardwarePriceFile:
		entry.Kind, entry.Provider, entry.Records = model.FileKind_FILE_KIND_HARDWARE, parts[1], int32(len(f.GetPrices()))
	case *model.FxRateFile:
		entry.Kind, entry.Provider, entry.Records = model.FileKind_FILE_KIND_FX, parts[1], int32(len(f.GetRates()))
	case *model.ChangeSet:
		entry.Kind, entry.Records = model.FileKind_FILE_KIND_CHANGES, int32(len(f.GetChanges()))
	}

	return entry
}

func copySchemas(cfg Config) error {
	files, gErr := filepath.Glob(filepath.Join(cfg.SchemaDir, "*"+validate.SchemaSuffix))

	if gErr != nil || len(files) == 0 {
		return ErrBuild.WithVars("no schema files in " + cfg.SchemaDir)
	}

	for _, f := range files {
		if err := copyFile(f, filepath.Join(cfg.OutDir, store.Version, "schema", filepath.Base(f))); err != nil {
			return err
		}
	}

	return nil
}

func writeValidated(cfg Config, rel string, m proto.Message) error {
	b, mErr := store.Marshal(m)

	if mErr != nil {
		return mErr
	}

	if err := cfg.Schemas.Validate(validate.SchemaFile(m), b); err != nil {
		return ErrBuild.WithVars(rel + ": " + err.Error())
	}

	return store.WriteBytes(cfg.OutDir, rel, b)
}

func writeIndexHTML(cfg Config, index *model.Index, status *model.Status) error {
	var sb strings.Builder

	if err := page.Execute(&sb, map[string]any{"Index": index, "Status": status}); err != nil {
		return ErrBuild.WithVars("render index.html: " + err.Error())
	}

	return store.WriteBytes(cfg.OutDir, "index.html", []byte(sb.String()))
}

func copyFile(src string, dst string) error {
	b, rErr := os.ReadFile(src)

	if rErr != nil {
		return ErrBuild.WithVars(rErr.Error())
	}

	return store.WriteBytes(filepath.Dir(dst), filepath.Base(dst), b)
}

func checkBudget(dir string, limit int64) error {
	var total int64

	wErr := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}

		info, iErr := d.Info()

		if iErr != nil {
			return iErr
		}

		total += info.Size()

		return nil
	})

	if wErr != nil {
		return ErrBuild.WithVars(wErr.Error())
	}

	if total > limit {
		return ErrOverBudget.WithVars(total, limit)
	}

	return nil
}

func short(s string) string {
	if len(s) <= 12 {
		return s
	}

	return s[:12]
}

func state(s model.SourceState) string {
	return strings.TrimPrefix(s.String(), "SOURCE_STATE_")
}

func ts(t *timestamppb.Timestamp) string {
	if t == nil {
		return "never"
	}

	return t.AsTime().UTC().Format(time.RFC3339)
}
