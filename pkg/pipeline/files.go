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
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"google.golang.org/protobuf/proto"
)

// splitAbove is the encoded size over which a cloud provider is published by region; a variable so tests can lower it.
var splitAbove = validate.MaxFileBytes

// dataFile is one encoded data file.
type dataFile struct {
	rel string
	msg proto.Message
	b   []byte
}

// published is what a source currently has in the data tree.
type published struct {
	records []*model.Record
	// paths are the files the source publishes, including unreadable ones, so a new run replaces or removes them.
	paths []string
}

// load reads the files src publishes: its provider (or vendor) file and, for a cloud provider published by region, its region files.
// An unreadable file contributes no records.
func load(dataDir string, src collector.Source) published {
	var p published

	if src.FileKind() == model.FileKind_FILE_KIND_HARDWARE {
		f := &model.HardwarePriceFile{}
		rel := store.HardwarePath(src.Provider)

		if ok, lErr := store.Load(dataDir, rel, f); ok {
			p.paths = append(p.paths, rel)

			if lErr == nil {
				p.records = store.HardwareRecords(f)
			}
		}

		return p
	}

	// An unreadable region directory is treated like an empty one; the pipeline then rewrites what it can.
	regions, _ := store.CloudRegionPaths(dataDir, src.Provider)

	for _, rel := range append([]string{store.CloudPath(src.Provider)}, regions...) {
		f := &model.CloudOfferFile{}

		if ok, lErr := store.Load(dataDir, rel, f); ok {
			p.paths = append(p.paths, rel)

			if lErr == nil {
				p.records = append(p.records, store.CloudRecords(f)...)
			}
		}
	}

	return p
}

// encode sorts the collected records by id and encodes them as the data files of src: one file, or, when a cloud provider file
// would exceed splitAbove, one file per region.
func encode(src collector.Source, res *collector.Result) ([]dataFile, []*model.Record, error) {
	if src.FileKind() == model.FileKind_FILE_KIND_HARDWARE {
		slices.SortFunc(res.Prices, func(a *model.HardwarePrice, b *model.HardwarePrice) int {
			return strings.Compare(a.GetId(), b.GetId())
		})
		f := &model.HardwarePriceFile{Vendor: src.Provider, Prices: res.Prices}
		df, mErr := marshal(store.HardwarePath(src.Provider), f)

		return []dataFile{df}, store.HardwareRecords(f), mErr
	}

	slices.SortFunc(res.Offers, func(a *model.CloudOffer, b *model.CloudOffer) int {
		return strings.Compare(a.GetId(), b.GetId())
	})
	f := &model.CloudOfferFile{Provider: src.Provider, Offers: res.Offers}
	records := store.CloudRecords(f)
	df, mErr := marshal(store.CloudPath(src.Provider), f)

	if mErr != nil || len(df.b) <= splitAbove {
		return []dataFile{df}, records, mErr
	}

	files, sErr := byRegion(f)

	return files, records, sErr
}

// byRegion encodes one file per region of f. Offers keep their id order within each region.
func byRegion(f *model.CloudOfferFile) ([]dataFile, error) {
	regions := map[string][]*model.CloudOffer{}

	for _, o := range f.GetOffers() {
		regions[o.GetRegion()] = append(regions[o.GetRegion()], o)
	}

	files := make([]dataFile, 0, len(regions))

	for _, region := range slices.Sorted(maps.Keys(regions)) {
		// The guards reject an unsafe region before anything is written, since every id must carry it as a plain segment.
		df, mErr := marshal(store.CloudRegionPath(f.GetProvider(), region), &model.CloudOfferFile{Provider: f.GetProvider(), Offers: regions[region]})

		if mErr != nil {
			return nil, mErr
		}

		files = append(files, df)
	}

	return files, nil
}

func marshal(rel string, m proto.Message) (dataFile, error) {
	b, mErr := store.Marshal(m)

	return dataFile{rel: rel, msg: m, b: b}, mErr
}
