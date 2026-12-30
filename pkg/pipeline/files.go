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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// notePriorRemoved, in status.message, marks a source whose previous files were removed because they no longer validate.
const notePriorRemoved = "previous files removed: invalid under current schema"

// attrStale and attrPriceAsOf mark a retained offer (see retain): stale "true", and the date of the collection its price is from.
const (
	attrStale     = "stale"
	attrPriceAsOf = "price_as_of"
)

// dataFile is one encoded data file.
type dataFile struct {
	rel     string
	b       []byte
	records int
}

// published is what a source currently has in the data tree.
type published struct {
	records []*model.Record
	// paths are the files the source publishes, including unreadable ones, so a new run replaces or removes them.
	paths []string
	// counts are the record counts of the readable files, by path.
	counts map[string]int
}

// load reads the files src publishes: its vendor or publisher file, or one file per region of its cloud provider.
// An unreadable file contributes no records.
func load(dataDir string, src collector.Source) published {
	p := published{counts: map[string]int{}}

	if rel := singleFile(src); rel != "" {
		f, _ := store.MessageFor(strings.TrimPrefix(rel, store.Version+"/"))

		if ok, lErr := store.Load(dataDir, rel, f); ok {
			p.paths = append(p.paths, rel)

			if lErr == nil {
				p.records = store.Records(f)
				p.counts[rel] = len(p.records)
			}
		}

		return p
	}

	// An unreadable provider directory is treated like an empty one; the pipeline then rewrites what it can.
	regions, _ := store.CloudPaths(dataDir, src.Provider)

	for _, rel := range regions {
		f := &model.CloudOfferFile{}
		ok, lErr := store.Load(dataDir, rel, f)

		if !ok {
			continue
		}

		p.paths = append(p.paths, rel)

		if lErr == nil {
			p.records = append(p.records, store.CloudRecords(f)...)
			p.counts[rel] = len(f.GetOffers())
		}
	}

	return p
}

// keep checks the files src keeps from earlier runs because this run does not replace them (the source failed, is disabled,
// lacks credentials or was not selected) as validate:data checks them (validate.File). Files written before a breaking schema
// change would otherwise fail validate:data and, with it, the whole run, publishing nothing for the healthy sources.
//
// When any file is invalid, every file of the source is removed, not only the invalid ones: a provider missing some of its
// regions would pass for complete, and the source's next successful run would report the records of the removed files as
// added. The removal records no changes: the day's change set holds price changes, and a schema migration is not one (it
// would also publish every record of the provider as removed). The source's next successful run then finds no previous files,
// a first import, which records no changes either. st keeps its state; its records become 0 and its message says
// notePriorRemoved. The paths and problems are logged, never published. It returns an error only when a file cannot be removed.
func (r *run) keep(src collector.Source, st *model.SourceStatus) error {
	paths := publishedPaths(r.cfg.DataDir, src)
	invalid := 0

	for _, rel := range paths {
		b, rErr := os.ReadFile(filepath.Join(r.cfg.DataDir, filepath.FromSlash(rel)))

		if os.IsNotExist(rErr) {
			continue
		}

		problem := rErr

		if problem == nil {
			problem = validate.File(r.cfg.Schemas, strings.TrimPrefix(rel, store.Version+"/"), b)
		}

		if problem != nil {
			invalid++
			r.cfg.Log.Warn("previous file invalid", "source", src.ID, "path", rel, "detail", detail(problem))
		}
	}

	if invalid == 0 {
		return nil
	}

	for _, rel := range paths {
		if err := store.Remove(r.cfg.DataDir, rel); err != nil {
			return err
		}

		r.cfg.Log.Warn("removed previous file", "source", src.ID, "path", rel)
	}

	st.Records = 0

	if !strings.Contains(st.GetMessage(), notePriorRemoved) {
		st.Message = strings.Join(slices.DeleteFunc([]string{st.GetMessage(), notePriorRemoved}, func(s string) bool { return s == "" }), "; ")
	}

	return nil
}

// publishedPaths lists the files src may have in the data tree: its vendor or publisher file, whether or not it exists, or the
// region files of its cloud provider. An unreadable provider directory is treated like an empty one.
func publishedPaths(dataDir string, src collector.Source) []string {
	if rel := singleFile(src); rel != "" {
		return []string{rel}
	}

	regions, _ := store.CloudPaths(dataDir, src.Provider)

	return regions
}

// singleFile is the one data file of a hardware or FX source; "" for a cloud source, which has one file per region.
func singleFile(src collector.Source) string {
	switch src.FileKind() {
	case model.FileKind_FILE_KIND_HARDWARE:
		return store.HardwarePath(src.Provider)
	case model.FileKind_FILE_KIND_FX:
		return store.FxPath(src.Provider)
	}

	return ""
}

// unselected settles a source this run does not collect (another cadence, or --source names another source). Its status is
// carried over from prev, and its files are checked like those of a source that fails (keep). The status is nil when prev has
// none.
func (r *run) unselected(src collector.Source, prev *model.SourceStatus) (*model.SourceStatus, error) {
	st := &model.SourceStatus{Id: src.ID}

	if prev != nil {
		st = proto.CloneOf(prev)
	}

	if err := r.keep(src, st); err != nil {
		return nil, err
	}

	if prev == nil {
		return nil, nil
	}

	return st, nil
}

// removeUnpublished removes the files of every provider and vendor that no source in the registry may publish: a source
// removed from sources.yaml or marked redistribute: no. A disabled source keeps its files. It runs on every run, whatever
// sources the run collects.
func removeUnpublished(cfg Config) error {
	owners := collector.Owners(cfg.Sources)
	present, oErr := store.Owners(cfg.DataDir)

	if oErr != nil {
		return oErr
	}

	for _, o := range present {
		if owners[o] {
			continue
		}

		if err := store.RemoveOwner(cfg.DataDir, o); err != nil {
			return err
		}

		cfg.Log.Info("removed files no source publishes", "owner", o)
	}

	return nil
}

// retain adds to res the previous offers of the regions it retains (collector.Result.Retain), marked stale: attrs.stale "true"
// and attrs.price_as_of, the date of the last successful collection, which they keep while they stay retained. A region the
// collector both prices and retains fails with internal_error. Without a previous success there is nothing to retain.
func retain(res *collector.Result, prior []*model.Record, lastSuccess *timestamppb.Timestamp) (*collector.Result, error) {
	if len(res.Retain) == 0 || lastSuccess == nil {
		return res, nil
	}

	retained := make(map[string]bool, len(res.Retain))

	for _, region := range res.Retain {
		retained[region] = true
	}

	if slices.ContainsFunc(res.Offers, func(o *model.CloudOffer) bool { return retained[o.GetRegion()] }) {
		return nil, collector.Fail(collector.ClassInternal)
	}

	asOf := lastSuccess.AsTime().UTC().Format(time.DateOnly)
	out := &collector.Result{Offers: slices.Clone(res.Offers)}

	for _, rec := range prior {
		if !retained[rec.GetOffer().GetRegion()] {
			continue
		}

		o := proto.Clone(rec.GetOffer()).(*model.CloudOffer)

		if o.Attrs == nil {
			o.Attrs = map[string]string{}
		}

		o.Attrs[attrStale] = "true"

		if o.Attrs[attrPriceAsOf] == "" {
			o.Attrs[attrPriceAsOf] = asOf
		}

		out.Offers = append(out.Offers, o)
	}

	return out, nil
}

// encode sorts the collected records by id and encodes them as the data files of src: its vendor or publisher file, or one
// file per region of its cloud provider. Offers keep their id order within each region.
func encode(src collector.Source, res *collector.Result) ([]dataFile, []*model.Record, error) {
	if src.FileKind() == model.FileKind_FILE_KIND_FX {
		f := &model.FxRateFile{Publisher: src.Provider, Base: res.Rates.GetBase(), Date: res.Rates.GetDate(), Rates: res.Rates.GetRates()}
		slices.SortFunc(f.Rates, func(a *model.FxRate, b *model.FxRate) int {
			return strings.Compare(a.GetId(), b.GetId())
		})
		df, mErr := marshal(store.FxPath(src.Provider), f, len(f.GetRates()))

		return []dataFile{df}, store.FxRecords(f), mErr
	}

	if src.FileKind() == model.FileKind_FILE_KIND_HARDWARE {
		slices.SortFunc(res.Prices, func(a *model.HardwarePrice, b *model.HardwarePrice) int {
			return strings.Compare(a.GetId(), b.GetId())
		})
		f := &model.HardwarePriceFile{Vendor: src.Provider, Prices: res.Prices}
		df, mErr := marshal(store.HardwarePath(src.Provider), f, len(f.GetPrices()))

		return []dataFile{df}, store.HardwareRecords(f), mErr
	}

	slices.SortFunc(res.Offers, func(a *model.CloudOffer, b *model.CloudOffer) int {
		return strings.Compare(a.GetId(), b.GetId())
	})

	regions := map[string][]*model.CloudOffer{}

	for _, o := range res.Offers {
		regions[o.GetRegion()] = append(regions[o.GetRegion()], o)
	}

	files := make([]dataFile, 0, len(regions))

	for _, region := range slices.Sorted(maps.Keys(regions)) {
		// validate.File rejects an unsafe region before anything is written: every id must carry it as a plain segment.
		df, mErr := marshal(store.CloudPath(src.Provider, region), &model.CloudOfferFile{Provider: src.Provider, Offers: regions[region]}, len(regions[region]))

		if mErr != nil {
			return nil, nil, mErr
		}

		files = append(files, df)
	}

	return files, store.CloudRecords(&model.CloudOfferFile{Offers: res.Offers}), nil
}

func marshal(rel string, m proto.Message, records int) (dataFile, error) {
	b, mErr := store.Marshal(m)

	return dataFile{rel: rel, b: b, records: records}, mErr
}
