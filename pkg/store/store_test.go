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
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/model"
)

func TestCanonicalize(t *testing.T) {
	in := []byte(`{ "b":1.50, "a":{"z":"<&>","y":[3, 1e2]},"c":12345678901234567890 }`)
	want := "{\n  \"a\": {\n    \"y\": [\n      3,\n      1e2\n    ],\n    \"z\": \"<&>\"\n  },\n  \"b\": 1.50,\n  \"c\": 12345678901234567890\n}\n"
	got, cErr := Canonicalize(in)

	if cErr != nil || string(got) != want {
		t.Fatalf("got %q, %v", got, cErr)
	}

	if _, err := Canonicalize([]byte(`{} {}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
}

func TestMarshalOmitsUnpopulatedAndUsesProtoNames(t *testing.T) {
	b, mErr := Marshal(&model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Amount: "1", MonthlyCap: "720"})
	want := "{\n  \"amount\": \"1\",\n  \"model\": \"PRICING_MODEL_ON_DEMAND\",\n  \"monthly_cap\": \"720\"\n}\n"

	if mErr != nil || string(b) != want {
		t.Fatalf("got %q, %v", b, mErr)
	}
}

func offer(id string, amount string) *model.Record {
	return &model.Record{Record: &model.Record_Offer{Offer: &model.CloudOffer{Id: id, Pricing: &model.CloudOffer_Price{Price: &model.Price{Amount: amount}}}}}
}

func TestDiffAndMerge(t *testing.T) {
	changes := Diff([]*model.Record{offer("a", "1"), offer("b", "1"), offer("c", "1")}, []*model.Record{offer("b", "1.6"), offer("c", "1.2"), offer("d", "1")})
	want := map[string]model.ChangeType{"a": model.ChangeType_CHANGE_TYPE_REMOVED, "b": model.ChangeType_CHANGE_TYPE_CHANGED, "c": model.ChangeType_CHANGE_TYPE_CHANGED, "d": model.ChangeType_CHANGE_TYPE_ADDED}

	if len(changes) != len(want) {
		t.Fatalf("got %v", changes)
	}

	for i, c := range changes {
		if want[c.GetId()] != c.GetChange() || (i > 0 && changes[i-1].GetId() > c.GetId()) {
			t.Fatalf("unexpected or unsorted change %v", c)
		}
	}

	if LargeMoves(changes) != 1 || !changes[1].GetLargePriceMove() {
		t.Fatalf("want only b flagged: %v", changes)
	}

	cs := &model.ChangeSet{}
	MergeChanges(cs, changes)
	MergeChanges(cs, Diff([]*model.Record{offer("b", "1.6"), offer("d", "1")}, []*model.Record{offer("a", "1"), offer("b", "1")}))

	// a: removed then re-added unchanged; b: changed then reverted; d: added then removed. Only c remains.
	if len(cs.GetChanges()) != 1 || cs.GetChanges()[0].GetId() != "c" {
		t.Fatalf("got %v", cs.GetChanges())
	}
}
