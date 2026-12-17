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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"google.golang.org/protobuf/encoding/protojson"
)

// Notes on an OK source whose changes the day's change set cannot hold in full, because it would exceed the data file size
// budget (validate.MaxFileBytes).
const (
	// noteAbridged marks a source whose changes are published without their old and new records: id, change type and flag only.
	noteAbridged = "changes_abridged"
	// noteOmitted marks a source whose changes are left out of the day's change set; even abridged they do not fit.
	noteOmitted = "changes_omitted"
)

// changesBudget is the size budget of the day's change set: the data file budget validate:data enforces (tests lower it).
var changesBudget = validate.MaxFileBytes

// dayChanges is the day's change set: read once, merged source by source in id order, and written once at the end of the run.
type dayChanges struct {
	root    string
	rel     string
	date    string
	schemas *validate.Schemas
	// cs is the change set so far, nil until read; b is its encoding, nil when it holds no changes.
	cs    *model.ChangeSet
	b     []byte
	dirty bool
}

// staged is the day's change set with one source's changes merged in, encoded and validated but not yet committed.
type staged struct {
	cs *model.ChangeSet
	b  []byte
}

func newDayChanges(cfg Config) *dayChanges {
	return &dayChanges{root: cfg.DataDir, rel: store.ChangesPath(cfg.Now), date: cfg.Now.UTC().Format(time.DateOnly), schemas: cfg.Schemas}
}

// stage merges changes into the day's change set and returns the result, encoded and validated, without writing anything.
// When the merged file would exceed the size budget the changes are merged without their records (noteAbridged); when even
// that is too large they are left out (noteOmitted). A nil result has nothing to commit.
func (d *dayChanges) stage(changes []*model.Change) (*staged, string, error) {
	if len(changes) == 0 {
		return nil, "", nil
	}

	if err := d.load(); err != nil {
		return nil, "", err
	}

	full, fErr := d.merge(changes)

	if !tooLarge(fErr) {
		return full, "", fErr
	}

	abridged, aErr := d.merge(store.Abridge(changes))

	if !tooLarge(aErr) {
		return abridged, noteAbridged, aErr
	}

	return nil, noteOmitted, nil
}

// commit makes s, from stage, the day's change set.
func (d *dayChanges) commit(s *staged) {
	if s == nil {
		return
	}

	d.cs, d.b, d.dirty = s.cs, s.b, true
}

// write writes the day's change set, or removes its file when the day's changes netted out. It writes nothing when no source
// committed changes.
func (d *dayChanges) write() error {
	if !d.dirty {
		return nil
	}

	if d.b == nil {
		return store.Remove(d.root, d.rel)
	}

	return store.WriteBytes(d.root, d.rel, d.b)
}

func (d *dayChanges) load() error {
	if d.cs != nil {
		return nil
	}

	cs := &model.ChangeSet{}

	if _, err := store.Load(d.root, d.rel, cs); err != nil {
		return err
	}

	d.cs = cs

	return nil
}

// merge returns the day's change set with changes merged in, checked as validate:data checks the file. d.cs is not modified.
func (d *dayChanges) merge(changes []*model.Change) (*staged, error) {
	cs := &model.ChangeSet{Date: d.date, Changes: d.cs.GetChanges()}
	store.MergeChanges(cs, changes)

	if len(cs.GetChanges()) == 0 {
		return &staged{cs: cs}, nil
	}

	b, mErr := store.Marshal(cs)

	if mErr != nil {
		return nil, mErr
	}

	rel := strings.TrimPrefix(d.rel, store.Version+"/")

	if err := validate.FileSizeWithin(rel, len(b), changesBudget); err != nil {
		return nil, err
	}

	if err := validate.File(d.schemas, rel, b); err != nil {
		return nil, err
	}

	return &staged{cs: cs, b: b}, nil
}

// abridgeInvalidChanges rewrites, abridged (store.Abridge), every changes file that no longer validates (validate.File), or
// removes it when even abridged it does not. The run never rewrites a past day's changes file, and merges into the day's only
// one it can read, so a file written before a breaking schema change would otherwise fail validate:data, and with it every run.
// The records of a change are what a schema change invalidates; its id, change type and large price move flag still say what
// changed that day, as they do for a source whose changes are too large to publish in full. The file is decoded without its
// unknown fields only to read those. The paths are logged. It returns an error only when a file cannot be read or written.
func abridgeInvalidChanges(cfg Config) error {
	dir := filepath.Join(cfg.DataDir, store.Version, "changes")

	wErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") || !strings.HasSuffix(d.Name(), ".json") {
			return walkErr
		}

		b, rErr := os.ReadFile(p)

		if rErr != nil {
			return rErr
		}

		rel := filepath.ToSlash(strings.TrimPrefix(p, filepath.Join(cfg.DataDir, store.Version)+string(filepath.Separator)))
		problem := validate.File(cfg.Schemas, rel, b)

		if problem == nil {
			return nil
		}

		cfg.Log.Warn("changes file invalid", "path", rel, "detail", detail(problem))
		abridged, aErr := abridgeFile(cfg.Schemas, rel, b)

		if aErr != nil {
			cfg.Log.Warn("removed changes file", "path", rel, "detail", detail(aErr))

			return store.Remove(cfg.DataDir, store.Version+"/"+rel)
		}

		cfg.Log.Warn("abridged changes file", "path", rel)

		return store.WriteBytes(cfg.DataDir, store.Version+"/"+rel, abridged)
	})

	if wErr != nil && !os.IsNotExist(wErr) {
		return wErr
	}

	return nil
}

// abridgeFile returns the changes file b, at rel, with its changes abridged, validated as validate:data validates it.
func abridgeFile(schemas *validate.Schemas, rel string, b []byte) ([]byte, error) {
	cs := &model.ChangeSet{}

	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, cs); err != nil {
		return nil, err
	}

	cs.Changes = store.Abridge(cs.GetChanges())
	abridged, mErr := store.Marshal(cs)

	if mErr != nil {
		return nil, mErr
	}

	if err := validate.File(schemas, rel, abridged); err != nil {
		return nil, err
	}

	return abridged, nil
}

func tooLarge(err error) bool {
	g, ok := as[*validate.GuardError](err)

	return ok && g.Class == validate.ClassTooLarge
}
