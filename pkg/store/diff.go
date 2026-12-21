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

// FxRecords wraps the rates of f as records.
func FxRecords(f *model.FxRateFile) []*model.Record {
	out := make([]*model.Record, 0, len(f.GetRates()))

	for _, r := range f.GetRates() {
		out = append(out, &model.Record{Record: &model.Record_Fx{Fx: r}})
	}

	return out
}

// Records wraps the records of a cloud, hardware or FX file; any other message has none.
func Records(m proto.Message) []*model.Record {
	switch f := m.(type) {
	case *model.CloudOfferFile:
		return CloudRecords(f)
	case *model.HardwarePriceFile:
		return HardwareRecords(f)
	case *model.FxRateFile:
		return FxRecords(f)
	}

	return nil
}

// RecordID returns the id of the wrapped record.
func RecordID(r *model.Record) string {
	if o := r.GetOffer(); o != nil {
		return o.GetId()
	}

	if x := r.GetFx(); x != nil {
		return x.GetId()
	}

	return r.GetHardware().GetId()
}

// RecordAmount returns the headline amount of the wrapped record: the price amount, the market median, or the FX rate.
func RecordAmount(r *model.Record) string {
	if o := r.GetOffer(); o != nil {
		if m := o.GetMarket(); m != nil {
			return m.GetMedian()
		}

		return o.GetPrice().GetAmount()
	}

	if x := r.GetFx(); x != nil {
		return x.GetRate()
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

// MergeChanges folds changes into cs so that each id has at most one entry describing its net change for the day. cs keeps its
// entries; the slice is replaced, never modified in place.
func MergeChanges(cs *model.ChangeSet, changes []*model.Change) {
	byID := make(map[string]*model.Change, len(cs.GetChanges()))

	for _, c := range cs.GetChanges() {
		byID[c.GetId()] = c
	}

	for _, c := range changes {
		prior, ok := byID[c.GetId()]
		var merged *model.Change

		switch {
		case ok && (Abridged(prior) || Abridged(c)):
			merged = mergeAbridged(prior, c)
		case ok:
			merged = newChange(c.GetId(), prior.GetOld(), c.GetNew())
		case Abridged(c):
			merged = c
		default:
			merged = newChange(c.GetId(), c.GetOld(), c.GetNew())
		}

		if merged != nil {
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

// Abridge returns copies of changes without their old and new records: id, change type and large_price_move only. A day's
// change set holds abridged entries for a source whose full changes would exceed the data file size budget.
func Abridge(changes []*model.Change) []*model.Change {
	out := make([]*model.Change, 0, len(changes))

	for _, c := range changes {
		out = append(out, &model.Change{Id: c.GetId(), Change: c.GetChange(), LargePriceMove: c.GetLargePriceMove()})
	}

	return out
}

// Abridged reports whether c carries neither its old nor its new record.
func Abridged(c *model.Change) bool {
	return c.GetOld() == nil && c.GetNew() == nil
}

// mergeAbridged folds next into prior, the same id's earlier change that day, when either lacks its records. Without both
// records the net change is derived from the change types alone: added then removed nets out, added then changed is added,
// removed then added is changed (equality with the day's first record cannot be checked). The result is abridged.
func mergeAbridged(prior *model.Change, next *model.Change) *model.Change {
	first, last := prior.GetChange(), next.GetChange()
	change := last

	switch {
	case first == model.ChangeType_CHANGE_TYPE_ADDED && last == model.ChangeType_CHANGE_TYPE_REMOVED:
		return nil
	case first == model.ChangeType_CHANGE_TYPE_ADDED:
		change = model.ChangeType_CHANGE_TYPE_ADDED
	case first == model.ChangeType_CHANGE_TYPE_REMOVED && last == model.ChangeType_CHANGE_TYPE_ADDED:
		change = model.ChangeType_CHANGE_TYPE_CHANGED
	}

	large := change == model.ChangeType_CHANGE_TYPE_CHANGED && (prior.GetLargePriceMove() || next.GetLargePriceMove())

	return &model.Change{Id: next.GetId(), Change: change, LargePriceMove: large}
}

// LargeMovescounts the changes flagged as large price moves.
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
