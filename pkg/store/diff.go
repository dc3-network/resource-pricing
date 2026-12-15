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

package store

import (
	"math/big"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

// largeMove is the relative price move above which a change is flagged.
var largeMove = big.NewRat(1, 2)

// CloudRecords wraps the offers of f as records.
func CloudRecords(f *model.CloudOfferFile) []*model.Record {
	out := make([]*model.Record, 0, len(f.GetOffers()))

	for _, o := range f.GetOffers() {
		out = append(out, &model.Record{Record: &model.Record_Offer{Offer: o}})
	}

	return out
}

// HardwareRecords wraps the prices of f as records.
func HardwareRecords(f *model.HardwarePriceFile) []*model.Record {
	out := make([]*model.Record, 0, len(f.GetPrices()))

	for _, p := range f.GetPrices() {
		out = append(out, &model.Record{Record: &model.Record_Hardware{Hardware: p}})
	}

	return out
}

// RecordID returns the id of the wrapped record.
func RecordID(r *model.Record) string {
	if o := r.GetOffer(); o != nil {
		return o.GetId()
	}

	return r.GetHardware().GetId()
}

// RecordAmount returns the headline amount of the wrapped record: the price amount, or the market median.
func RecordAmount(r *model.Record) string {
	if o := r.GetOffer(); o != nil {
		if m := o.GetMarket(); m != nil {
			return m.GetMedian()
		}

		return o.GetPrice().GetAmount()
	}

	return r.GetHardware().GetPrice().GetAmount()
}

// Diff returns the changes from prev to next, sorted by id. Records are matched by id.
func Diff(prev []*model.Record, next []*model.Record) []*model.Change {
	byID := make(map[string]*model.Record, len(prev))

	for _, r := range prev {
		byID[RecordID(r)] = r
	}

	var changes []*model.Change

	for _, r := range next {
		id := RecordID(r)

		if c := newChange(id, byID[id], r); c != nil {
			changes = append(changes, c)
		}

		delete(byID, id)
	}

	for id, r := range byID {
		changes = append(changes, newChange(id, r, nil))
	}

	sortChanges(changes)

	return changes
}

// MergeChanges folds changes into cs so that each id has at most one entry describing its net change for the day.
func MergeChanges(cs *model.ChangeSet, changes []*model.Change) {
	byID := make(map[string]*model.Change, len(cs.GetChanges()))

	for _, c := range cs.GetChanges() {
		byID[c.GetId()] = c
	}

	for _, c := range changes {
		oldRecord := c.GetOld()

		if prior, ok := byID[c.GetId()]; ok {
			oldRecord = prior.GetOld()
		}

		if merged := newChange(c.GetId(), oldRecord, c.GetNew()); merged != nil {
			byID[c.GetId()] = merged
		} else {
			delete(byID, c.GetId())
		}
	}

	merged := make([]*model.Change, 0, len(byID))

	for _, c := range byID {
		merged = append(merged, c)
	}

	sortChanges(merged)
	cs.Changes = merged
}

// LargeMoves counts the changes flagged as large price moves.
func LargeMoves(changes []*model.Change) int {
	n := 0

	for _, c := range changes {
		if c.GetLargePriceMove() {
			n++
		}
	}

	return n
}

func newChange(id string, oldRecord *model.Record, newRecord *model.Record) *model.Change {
	switch {
	case oldRecord == nil && newRecord == nil:
		return nil
	case oldRecord == nil:
		return &model.Change{Id: id, Change: model.ChangeType_CHANGE_TYPE_ADDED, New: newRecord}
	case newRecord == nil:
		return &model.Change{Id: id, Change: model.ChangeType_CHANGE_TYPE_REMOVED, Old: oldRecord}
	case proto.Equal(oldRecord, newRecord):
		return nil
	}

	large := decimal.MovedMoreThan(RecordAmount(oldRecord), RecordAmount(newRecord), largeMove)

	return &model.Change{Id: id, Change: model.ChangeType_CHANGE_TYPE_CHANGED, Old: oldRecord, New: newRecord, LargePriceMove: large}
}

func sortChanges(changes []*model.Change) {
	slices.SortFunc(changes, func(a *model.Change, b *model.Change) int {
		return strings.Compare(a.GetId(), b.GetId())
	})
}
