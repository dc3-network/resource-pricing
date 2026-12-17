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
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"google.golang.org/protobuf/proto"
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

// load reads the files src publishes: its vendor file, or one file per region of its cloud provider.
// An unreadable file contributes no records.
func load(dataDir string, src collector.Source) published {
	p := published{counts: map[string]int{}}

	if src.FileKind() == model.FileKind_FILE_KIND_HARDWARE {
		f := &model.HardwarePriceFile{}
		rel := store.HardwarePath(src.Provider)

		if ok, lErr := store.Load(dataDir, rel, f); ok {
			p.paths = append(p.paths, rel)

			if lErr == nil {
				p.records = store.HardwareRecords(f)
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

// encode sorts the collected records by id and encodes them as the data files of src: its vendor file, or one file per
// region of its cloud provider. Offers keep their id order within each region.
func encode(src collector.Source, res *collector.Result) ([]dataFile, []*model.Record, error) {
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
