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

package site

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestBuild(t *testing.T) {
	data, out := t.TempDir(), filepath.Join(t.TempDir(), "site")
	price := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: "0.5"}
	offer := &model.CloudOffer{Id: "acme:r1:box:on_demand", Provider: "acme", Region: "r1", Sku: "box", Kind: model.OfferKind_OFFER_KIND_INSTANCE, Class: model.ResourceClass_RESOURCE_CLASS_VM, Resources: &model.Resources{Vcpu: 1, MemoryGib: 2}, Pricing: &model.CloudOffer_Price{Price: price}, Source: "acme"}
	now := time.Date(2026, 12, 14, 7, 17, 0, 0, time.UTC)

	if _, err := store.Write(data, store.CloudPath("acme", "r1"), &model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{offer}}); err != nil {
		t.Fatal(err)
	}

	zeta := &model.CloudOffer{Id: "zeta:r1:box:on_demand", Provider: "zeta", Region: "r1", Sku: "box", Kind: offer.GetKind(), Class: offer.GetClass(), Resources: offer.GetResources(), Pricing: offer.GetPricing(), Source: "zeta"}

	if _, err := store.Write(data, store.CloudPath("zeta", "r1"), &model.CloudOfferFile{Provider: "zeta", Offers: []*model.CloudOffer{zeta}}); err != nil {
		t.Fatal(err)
	}

	fx := &model.FxRateFile{Publisher: "ecb", Base: "EUR", Date: "2026-12-11", Rates: []*model.FxRate{{Id: "ecb:eur:usd", Currency: "USD", Rate: "1.0704", Source: "ecb-fx"}}}

	if _, err := store.Write(data, store.FxPath("ecb"), fx); err != nil {
		t.Fatal(err)
	}

	cs := &model.ChangeSet{Date: "2026-12-14", Changes: []*model.Change{{Id: zeta.GetId(), Change: model.ChangeType_CHANGE_TYPE_ADDED, New: &model.Record{Record: &model.Record_Offer{Offer: zeta}}}}}

	if _, err := store.Write(data, store.ChangesPath(now), cs); err != nil {
		t.Fatal(err)
	}

	status := &model.Status{Sources: []*model.SourceStatus{{Id: "acme", State: model.SourceState_SOURCE_STATE_OK, LastAttempt: timestamppb.New(now), LastSuccess: timestamppb.New(now), Records: 1}, {Id: "broken", State: model.SourceState_SOURCE_STATE_FAILED, LastAttempt: timestamppb.New(now), Message: "http_status 503"}}}

	if _, err := store.Write(data, "status.json", status); err != nil {
		t.Fatal(err)
	}

	schemas, lErr := validate.LoadSchemas("../../schema")

	if lErr != nil {
		t.Fatal(lErr)
	}

	cfg := Config{DataDir: data, SchemaDir: "../../schema", StatusFile: filepath.Join(data, "status.json"), LicenseFile: "../../licenses/ODbL-1.0.txt", OutDir: out, Schemas: schemas, Now: now}

	if err := Build(cfg); err != nil {
		t.Fatal(err)
	}

	index := &model.Index{}

	if ok, err := store.Load(out, "v1/index.json", index); !ok || err != nil {
		t.Fatalf("index.json: %v", err)
	}

	// The day's changes file is listed first (index entries are sorted by path), as kind CHANGES with its change count.
	changes := index.GetFiles()[0]

	if changes.GetPath() != "changes/2026/2026-12-14.json" || changes.GetKind() != model.FileKind_FILE_KIND_CHANGES || changes.GetRecords() != 1 || changes.GetProvider() != "" || changes.GetSchema() != "schema/dc3.pricing.v1.ChangeSet.schema.json" {
		t.Fatalf("changes entry: %v", changes)
	}

	f := index.GetFiles()[1:]

	if len(f) != 3 || f[0].GetPath() != "cloud/acme/r1.json" || f[0].GetRecords() != 1 || f[0].GetProvider() != "acme" || f[0].GetRegion() != "r1" || len(f[0].GetSha256()) != 64 || f[0].GetSchema() != "schema/dc3.pricing.v1.CloudOfferFile.schema.json" {
		t.Fatalf("index files: %v", f)
	}

	if f[1].GetPath() != "cloud/zeta/r1.json" || f[1].GetProvider() != "zeta" || f[1].GetRegion() != "r1" {
		t.Fatalf("region file entry: %v", f[1])
	}

	// The FX file is listed as kind FX with its publisher as provider and its rate count.
	if f[2].GetPath() != "fx/ecb.json" || f[2].GetKind() != model.FileKind_FILE_KIND_FX || f[2].GetProvider() != "ecb" || f[2].GetRegion() != "" || f[2].GetRecords() != 1 || f[2].GetSchema() != "schema/dc3.pricing.v1.FxRateFile.schema.json" {
		t.Fatalf("fx file entry: %v", f[2])
	}

	if index.GetLicense() != "ODbL-1.0" || index.GetAttribution() != "DC3 Network Inc." || index.GetGeneratedAt().AsTime() != now {
		t.Fatalf("index header: %v", index)
	}

	for _, p := range []string{"LICENSE", "v1/status.json", "v1/cloud/acme/r1.json", "v1/schema/dc3.pricing.v1.CloudOfferFile.schema.json", "v1/schema/google.protobuf.Timestamp.schema.json"} {
		if _, err := os.Stat(filepath.Join(out, p)); err != nil {
			t.Errorf("missing %s", p)
		}
	}

	html, rErr := os.ReadFile(filepath.Join(out, "index.html"))

	if rErr != nil {
		t.Fatal(rErr)
	}

	for _, want := range []string{`class="ok">OK<`, `class="failed">FAILED<`, `href="v1/cloud/acme/r1.json"`, `href="v1/cloud/zeta/r1.json"`, `href="v1/fx/ecb.json"`, "DC3 Network Inc.", `href="LICENSE"`} {
		if !strings.Contains(string(html), want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
}

func TestBuildRejectsInvalidData(t *testing.T) {
	data := t.TempDir()

	if err := store.WriteBytes(data, "v1/cloud/acme/r1.json", []byte(`{"provider": "acme", "offers": []}`+"\n")); err != nil {
		t.Fatal(err)
	}

	if err := store.WriteBytes(data, "status.json", []byte("{}\n")); err != nil {
		t.Fatal(err)
	}

	schemas, _ := validate.LoadSchemas("../../schema")
	cfg := Config{DataDir: data, SchemaDir: "../../schema", StatusFile: filepath.Join(data, "status.json"), LicenseFile: "../../licenses/ODbL-1.0.txt", OutDir: filepath.Join(t.TempDir(), "site"), Schemas: schemas, Now: time.Now()}

	if err := Build(cfg); err == nil {
		t.Fatal("a file with no records was published")
	}
}

func TestBudgetAndInputErrors(t *testing.T) {
	dir := t.TempDir()

	if err := store.WriteBytes(dir, "a/b.bin", make([]byte, 2048)); err != nil {
		t.Fatal(err)
	}

	if checkBudget(dir, 4096) != nil || checkBudget(dir, 1024) == nil {
		t.Fatal("budget check")
	}

	schemas, _ := validate.LoadSchemas("../../schema")
	base := Config{DataDir: t.TempDir(), SchemaDir: "../../schema", LicenseFile: "../../licenses/ODbL-1.0.txt", Schemas: schemas, Now: time.Now()}

	noStatus := base
	noStatus.StatusFile, noStatus.OutDir = filepath.Join(t.TempDir(), "absent.json"), filepath.Join(t.TempDir(), "s1")

	if err := Build(noStatus); err == nil {
		t.Error("missing status accepted")
	}

	stray := base
	stray.DataDir, stray.OutDir = t.TempDir(), filepath.Join(t.TempDir(), "s2")
	stray.StatusFile = filepath.Join(stray.DataDir, "status.json")
	_ = store.WriteBytes(stray.DataDir, "status.json", []byte("{}\n"))
	_ = store.WriteBytes(stray.DataDir, "v1/elsewhere/x.json", []byte("{}\n"))

	if err := Build(stray); err == nil {
		t.Error("unexpected data file published")
	}

	noSchema := base
	noSchema.SchemaDir, noSchema.StatusFile, noSchema.OutDir = t.TempDir(), stray.StatusFile, filepath.Join(t.TempDir(), "s3")

	if err := Build(noSchema); err == nil {
		t.Error("site built without schema files")
	}
}

func TestEmptyDataTreeBuilds(t *testing.T) {
	schemas, _ := validate.LoadSchemas("../../schema")
	data := t.TempDir()
	_ = store.WriteBytes(data, "status.json", []byte("{}\n"))
	out := filepath.Join(t.TempDir(), "site")

	if err := Build(Config{DataDir: data, SchemaDir: "../../schema", StatusFile: filepath.Join(data, "status.json"), LicenseFile: "../../licenses/ODbL-1.0.txt", OutDir: out, Schemas: schemas, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}

	html, _ := os.ReadFile(filepath.Join(out, "index.html"))

	if !strings.Contains(string(html), "No data files published yet.") {
		t.Fatal("empty index page")
	}
}

// TestChangesRetention publishes and indexes only the changes files of the ChangesDays UTC days ending on the build's day; the
// data tree keeps them all, and builds on the same day are byte-identical.
func TestChangesRetention(t *testing.T) {
	data := t.TempDir()
	now := time.Date(2026, 12, 14, 0, 30, 0, 0, time.UTC)
	price := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: "0.5"}
	offer := &model.CloudOffer{Id: "acme:r1:box:on_demand", Provider: "acme", Region: "r1", Sku: "box", Kind: model.OfferKind_OFFER_KIND_INSTANCE, Class: model.ResourceClass_RESOURCE_CLASS_VM, Resources: &model.Resources{Vcpu: 1, MemoryGib: 2}, Pricing: &model.CloudOffer_Price{Price: price}, Source: "acme"}
	// Days before the build's day: up to ChangesDays-1 are published, ChangesDays and older are not.
	ages := map[int]bool{0: true, 1: true, ChangesDays - 1: true, ChangesDays: false, ChangesDays + 1: false, 400: false}

	for age := range ages {
		day := now.AddDate(0, 0, -age)
		cs := &model.ChangeSet{Date: day.Format(time.DateOnly), Changes: []*model.Change{{Id: offer.GetId(), Change: model.ChangeType_CHANGE_TYPE_ADDED, New: &model.Record{Record: &model.Record_Offer{Offer: offer}}}}}

		if _, err := store.Write(data, store.ChangesPath(day), cs); err != nil {
			t.Fatal(err)
		}
	}

	_ = store.WriteBytes(data, "status.json", []byte("{}\n"))
	schemas, _ := validate.LoadSchemas("../../schema")
	cfg := Config{DataDir: data, SchemaDir: "../../schema", StatusFile: filepath.Join(data, "status.json"), LicenseFile: "../../licenses/ODbL-1.0.txt", Schemas: schemas, Now: now}
	build := func(at time.Time) (string, map[string]bool) {
		t.Helper()

		b := cfg
		b.OutDir, b.Now = filepath.Join(t.TempDir(), "site"), at

		if err := Build(b); err != nil {
			t.Fatal(err)
		}

		index := &model.Index{}

		if ok, err := store.Load(b.OutDir, "v1/index.json", index); !ok || err != nil {
			t.Fatalf("index.json: %v", err)
		}

		listed := map[string]bool{}

		for _, f := range index.GetFiles() {
			listed[f.GetPath()] = true
		}

		return b.OutDir, listed
	}

	out, listed := build(now)

	for age, want := range ages {
		rel := strings.TrimPrefix(store.ChangesPath(now.AddDate(0, 0, -age)), store.Version+"/")
		_, sErr := os.Stat(filepath.Join(out, store.Version, rel))

		if listed[rel] != want || (sErr == nil) != want {
			t.Errorf("%s (%d days old): listed %v, published %v; want %v", rel, age, listed[rel], sErr == nil, want)
		}

		if _, err := os.Stat(filepath.Join(data, store.Version, rel)); err != nil {
			t.Errorf("%s left the data tree", rel)
		}
	}

	if len(listed) != 3 {
		t.Fatalf("index lists %d changes files", len(listed))
	}

	// A rebuild at the same time writes the same index; the cut depends only on the build's UTC day, so a build later that day
	// lists the same files.
	again, _ := build(now)
	first, _ := os.ReadFile(filepath.Join(out, "v1", "index.json"))
	second, _ := os.ReadFile(filepath.Join(again, "v1", "index.json"))

	if _, relisted := build(now.Add(23 * time.Hour)); !maps.Equal(listed, relisted) || string(first) != string(second) {
		t.Fatal("builds differ")
	}

	// A changes file whose name is not a date fails the build.
	_ = store.WriteBytes(data, "v1/changes/2026/latest.json", []byte("{}\n"))
	cfg.OutDir = filepath.Join(t.TempDir(), "site")

	if err := Build(cfg); err == nil {
		t.Fatal("a changes file with no date was published")
	}
}

func TestPublishedBoundary(t *testing.T) {
	first := time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	cases := map[string]bool{"changes/2026/2026-09-16.json": true, "changes/2026/2026-09-15.json": false, "changes/2027/2027-01-01.json": true, "cloud/acme/r1.json": true, "hardware/acme.json": true}

	for rel, want := range cases {
		if got, pErr := published(rel, first); pErr != nil || got != want {
			t.Errorf("published(%s) = %v, %v; want %v", rel, got, pErr, want)
		}
	}
}
