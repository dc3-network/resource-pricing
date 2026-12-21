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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// TestMergeAbridged folds changes without records by their change types; the result stays abridged.
func TestMergeAbridged(t *testing.T) {
	day := Abridge(Diff([]*model.Record{offer("a", "1"), offer("b", "1"), offer("c", "1")}, []*model.Record{offer("b", "1.1"), offer("c", "2"), offer("d", "1"), offer("e", "1")}))

	for _, c := range day {
		if !Abridged(c) {
			t.Fatalf("not abridged: %v", c)
		}
	}

	cs := &model.ChangeSet{}
	MergeChanges(cs, day)
	first := cs.GetChanges()
	// a: removed then added; b: changed then removed; c: changed (large) then changed again; d: added then removed; e: added then changed.
	MergeChanges(cs, Diff([]*model.Record{offer("b", "1.1"), offer("c", "2"), offer("d", "1"), offer("e", "1")}, []*model.Record{offer("a", "1"), offer("c", "2.1"), offer("e", "5")}))
	want := map[string]model.ChangeType{"a": model.ChangeType_CHANGE_TYPE_CHANGED, "b": model.ChangeType_CHANGE_TYPE_REMOVED, "c": model.ChangeType_CHANGE_TYPE_CHANGED, "e": model.ChangeType_CHANGE_TYPE_ADDED}

	if len(cs.GetChanges()) != len(want) || len(first) != 5 {
		t.Fatalf("got %v", cs.GetChanges())
	}

	for _, c := range cs.GetChanges() {
		if want[c.GetId()] != c.GetChange() || !Abridged(c) || c.GetLargePriceMove() != (c.GetId() == "c") {
			t.Fatalf("unexpected change %v", c)
		}
	}
}

func TestLoadAndWrite(t *testing.T) {
	root := t.TempDir()
	f := &model.CloudOfferFile{}

	if ok, err := Load(root, CloudPath("acme", "r1"), f); ok || err != nil {
		t.Fatalf("missing file: %v %v", ok, err)
	}

	b, wErr := Write(root, CloudPath("acme", "r1"), &model.CloudOfferFile{Provider: "acme"})

	if wErr != nil || string(b) != "{\n  \"provider\": \"acme\"\n}\n" {
		t.Fatalf("write: %q %v", b, wErr)
	}

	p := filepath.Join(root, "v1", "cloud", "acme", "r1.json")
	old := time.Now().Add(-time.Hour)

	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}

	if err := WriteBytes(root, CloudPath("acme", "r1"), b); err != nil {
		t.Fatal(err)
	}

	if info, _ := os.Stat(p); !info.ModTime().Equal(old) {
		t.Fatal("identical content was rewritten")
	}

	if info, _ := os.Stat(p); info.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}

	if ok, err := Load(root, CloudPath("acme", "r1"), f); !ok || err != nil || f.GetProvider() != "acme" {
		t.Fatalf("load: %v %v %v", ok, err, f)
	}

	if err := WriteBytes(root, "v1/bad.json", []byte(`{"provider": "acme", "surprise": 1}`)); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(root, "v1/bad.json", f); err == nil {
		t.Fatal("unknown field accepted")
	}

	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := WriteBytes(root, "file/child.json", b); err == nil {
		t.Fatal("write under a file succeeded")
	}
}

func TestPathsAndMessages(t *testing.T) {
	if got := ChangesPath(time.Date(2026, 1, 2, 23, 59, 0, 0, time.FixedZone("x", -5*3600))); got != "v1/changes/2026/2026-01-03.json" {
		t.Fatalf("ChangesPath uses local date: %s", got)
	}

	if HardwarePath("intel") != "v1/hardware/intel.json" || FxPath("ecb") != "v1/fx/ecb.json" {
		t.Fatal(HardwarePath("intel"), FxPath("ecb"))
	}

	kinds := map[string]model.FileKind{"cloud/a.json": model.FileKind_FILE_KIND_CLOUD, "cloud/aws/us-east-1.json": model.FileKind_FILE_KIND_CLOUD, "hardware/b.json": model.FileKind_FILE_KIND_HARDWARE, "fx/ecb.json": model.FileKind_FILE_KIND_FX, "changes/2026/2026-01-01.json": model.FileKind_FILE_KIND_CHANGES}

	for rel, want := range kinds {
		if m, k := MessageFor(rel); m == nil || k != want {
			t.Errorf("%s: %v %v", rel, m, k)
		}
	}

	if m, _ := MessageFor("index.json"); m != nil {
		t.Fatal("unknown path mapped")
	}
}

func TestWalkData(t *testing.T) {
	root := t.TempDir()

	if err := WalkData(root, func(string, []byte) error { return nil }); err != nil {
		t.Fatalf("missing v1 dir: %v", err)
	}

	for _, rel := range []string{"v1/cloud/a.json", "v1/.hidden.json", "v1/cloud/notes.txt", "v1/changes/2026/2026-01-01.json", "LICENSE"} {
		if err := WriteBytes(root, rel, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}

	var seen []string

	if err := WalkData(root, func(rel string, _ []byte) error { seen = append(seen, rel); return nil }); err != nil {
		t.Fatal(err)
	}

	if strings.Join(seen, ",") != "changes/2026/2026-01-01.json,cloud/a.json" {
		t.Fatalf("seen %v", seen)
	}
}

func TestRecordHelpers(t *testing.T) {
	market := &model.Record{Record: &model.Record_Offer{Offer: &model.CloudOffer{Id: "m", Pricing: &model.CloudOffer_Market{Market: &model.MarketAggregate{Median: "2.5"}}}}}
	hw := HardwareRecords(&model.HardwarePriceFile{Prices: []*model.HardwarePrice{{Id: "intel:cpu:x", Price: &model.ListPrice{Amount: "100"}}}})
	fx := Records(&model.FxRateFile{Rates: []*model.FxRate{{Id: "ecb:eur:usd", Rate: "1.0704"}}})

	if RecordAmount(market) != "2.5" || RecordID(hw[0]) != "intel:cpu:x" || RecordAmount(hw[0]) != "100" || len(fx) != 1 || RecordID(fx[0]) != "ecb:eur:usd" || RecordAmount(fx[0]) != "1.0704" {
		t.Fatal("record helpers")
	}

	if len(Records(&model.ChangeSet{})) != 0 || len(Records(&model.HardwarePriceFile{Prices: []*model.HardwarePrice{{}}})) != 1 {
		t.Fatal("Records")
	}
}

func TestOwners(t *testing.T) {
	for rel, want := range map[string]string{"cloud/aws/us-east-1.json": "cloud/aws", "hardware/intel.json": "hardware/intel", "fx/ecb.json": "fx/ecb", "changes/2026/2026-01-01.json": "", "LICENSE": ""} {
		if got := Owner(rel); got != want {
			t.Errorf("Owner(%q) = %q; want %q", rel, got, want)
		}
	}

	root := t.TempDir()

	if owners, err := Owners(root); err != nil || len(owners) != 0 {
		t.Fatalf("empty tree: %v %v", owners, err)
	}

	for _, rel := range []string{"v1/cloud/aws/r1.json", "v1/cloud/aws/r2.json", "v1/cloud/gcp/r1.json", "v1/hardware/intel.json", "v1/hardware/.tmp-x", "v1/fx/ecb.json", "v1/fx/old", "v1/changes/2026/2026-01-01.json"} {
		if err := WriteBytes(root, rel, []byte("{}\n")); err != nil {
			t.Fatal(err)
		}
	}

	owners, oErr := Owners(root)

	if oErr != nil || strings.Join(owners, ",") != "cloud/aws,cloud/gcp,hardware/intel,fx/ecb" {
		t.Fatalf("owners %v %v", owners, oErr)
	}

	for _, o := range []string{"cloud/aws", "hardware/intel", "fx/ecb"} {
		if err := RemoveOwner(root, o); err != nil {
			t.Fatal(err)
		}
	}

	if owners, err := Owners(root); err != nil || strings.Join(owners, ",") != "cloud/gcp" {
		t.Fatalf("after removal: %v %v", owners, err)
	}
}
