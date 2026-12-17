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
	"context"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/collector/linode"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func src(id string, kind string, method string, cadence collector.Cadence) collector.Source {
	return collector.Source{ID: id, Kind: kind, Provider: id, Method: method, Cadence: cadence, Redistribute: collector.RedistributeUnknown, Enabled: true}
}

func baseConfig(t *testing.T, sources []collector.Source) Config {
	t.Helper()

	schemas, sErr := validate.LoadSchemas(filepath.Join(root, "schema"))

	if sErr != nil {
		t.Fatal(sErr)
	}

	return Config{DataDir: t.TempDir(), ManualDir: t.TempDir(), LicenseFile: filepath.Join(root, "licenses", "ODbL-1.0.txt"), Schemas: schemas, Sources: sources, Collectors: map[string]collector.Collector{}, Now: day1, Cadence: collector.Daily, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func states(s *model.Status) map[string]model.SourceState {
	out := map[string]model.SourceState{}

	for _, st := range s.GetSources() {
		out[st.GetId()] = st.GetState()
	}

	return out
}

// TestManualSources publishes hand-curated cloud and hardware files through the same guards, and fails a missing one.
func TestManualSources(t *testing.T) {
	cfg := baseConfig(t, []collector.Source{src("acme", "cloud", collector.MethodManual, collector.Daily), src("intel", "hardware", collector.MethodManual, collector.Daily), src("ghost", "cloud", collector.MethodManual, collector.Daily)})
	price := &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "EUR", Amount: "0.0137"}
	offer := &model.CloudOffer{Id: "acme:fra:S:on_demand", Provider: "acme", Region: "fra", Sku: "S", Kind: model.OfferKind_OFFER_KIND_INSTANCE, Class: model.ResourceClass_RESOURCE_CLASS_VM, Resources: &model.Resources{Vcpu: 1, MemoryGib: 2}, Pricing: &model.CloudOffer_Price{Price: price}, Source: "acme"}
	hw := &model.HardwarePrice{Id: "intel:cpu:x", Vendor: "intel", Category: model.HardwareCategory_HARDWARE_CATEGORY_CPU, Model: "X", Price: &model.ListPrice{Type: model.ListPriceType_LIST_PRICE_TYPE_RCP, Currency: "USD", Amount: "100"}, Source: "intel", SourceUrl: "https://example.com/x", AsOf: "2026-12-01"}

	if _, err := store.Write(cfg.ManualDir, "acme.json", &model.CloudOfferFile{Provider: "acme", Offers: []*model.CloudOffer{offer}}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Write(cfg.ManualDir, "intel.json", &model.HardwarePriceFile{Vendor: "intel", Prices: []*model.HardwarePrice{hw}}); err != nil {
		t.Fatal(err)
	}

	status, rErr := Run(context.Background(), cfg)

	if rErr != nil {
		t.Fatal(rErr)
	}

	got := states(status)

	if got["acme"] != model.SourceState_SOURCE_STATE_OK || got["intel"] != model.SourceState_SOURCE_STATE_OK || got["ghost"] != model.SourceState_SOURCE_STATE_FAILED {
		t.Fatalf("states %v", got)
	}

	hf := &model.HardwarePriceFile{}

	if ok, err := store.Load(cfg.DataDir, store.HardwarePath("intel"), hf); !ok || err != nil || hf.GetPrices()[0].GetAsOf() != "2026-12-01" {
		t.Fatalf("hardware file: %v %v", ok, err)
	}

	if invalid := validate.DataTree(cfg.DataDir, cfg.Schemas, collector.Owners(cfg.Sources), func(string, error) {}); invalid != 0 {
		t.Fatalf("%d invalid files written", invalid)
	}
}

// TestDisabledAndFiltered covers disabled and non-redistributable sources, --source, and cadence filtering.
func TestDisabledAndFiltered(t *testing.T) {
	off := src("off", "cloud", collector.MethodManual, collector.Daily)
	off.Enabled = false
	no := src("no", "cloud", collector.MethodManual, collector.Daily)
	no.Redistribute = collector.RedistributeNo
	hourly := src("hourly", "cloud", collector.MethodManual, collector.Hourly)
	cfg := baseConfig(t, []collector.Source{off, no, hourly})
	kept := &model.SourceStatus{Id: "hourly", State: model.SourceState_SOURCE_STATE_OK, LastSuccess: timestamppb.New(day1.Add(-time.Hour))}
	cfg.Previous = &model.Status{Sources: []*model.SourceStatus{kept, {Id: "removed-source", State: model.SourceState_SOURCE_STATE_OK}}}

	status, rErr := Run(context.Background(), cfg)

	if rErr != nil {
		t.Fatal(rErr)
	}

	got := states(status)

	if len(got) != 3 || got["off"] != model.SourceState_SOURCE_STATE_DISABLED || got["no"] != model.SourceState_SOURCE_STATE_DISABLED || got["hourly"] != model.SourceState_SOURCE_STATE_OK {
		t.Fatalf("daily run: %v", got)
	}

	// --source runs only that source; the others keep their previous status untouched.
	cfg.Only = "hourly"
	cfg.Previous = status
	status, rErr = Run(context.Background(), cfg)

	if rErr != nil {
		t.Fatal(rErr)
	}

	if got = states(status); got["hourly"] != model.SourceState_SOURCE_STATE_FAILED || got["off"] != model.SourceState_SOURCE_STATE_DISABLED {
		t.Fatalf("--source run: %v", got)
	}

	if len(status.GetSources()) != 3 || status.GetSources()[0].GetId() != "hourly" {
		t.Fatalf("status not sorted by id: %v", status.GetSources())
	}
}

func TestConfigErrors(t *testing.T) {
	client := collector.NewHTTPClient()
	lin := src(linode.ID, "cloud", collector.MethodAPI, collector.Daily)

	cases := map[string]Config{
		"source without collector": {Sources: []collector.Source{lin}, Collectors: map[string]collector.Collector{}},
		"collector without source": {Collectors: map[string]collector.Collector{linode.ID: linode.New(client)}},
		"declaration mismatch":     {Sources: []collector.Source{src(linode.ID, "cloud", collector.MethodAPI, collector.Hourly)}, Collectors: map[string]collector.Collector{linode.ID: linode.New(client)}},
		"unknown --source":         {Sources: []collector.Source{lin}, Collectors: map[string]collector.Collector{linode.ID: linode.New(client)}, Only: "nope"},
		"unknown --accept-drop":    {Sources: []collector.Source{lin}, Collectors: map[string]collector.Collector{linode.ID: linode.New(client)}, AcceptDrop: []string{linode.ID, "nope"}},
	}

	for name, cfg := range cases {
		if err := checkConfig(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	cfg := baseConfig(t, nil)
	cfg.LicenseFile = filepath.Join(t.TempDir(), "absent")

	if _, err := Run(context.Background(), cfg); err == nil {
		t.Error("missing licence accepted")
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]error{"http_status 503": &collector.Error{Class: collector.ClassHTTP, Status: 503}, "network_error": collector.Fail(collector.ClassNetwork), "guard no_records": &validate.GuardError{Class: validate.ClassNoRecords, Detail: "https://secret.example/?key=x"}, "internal_error": io.EOF}

	for want, err := range cases {
		if got := Classify(err); got != want {
			t.Errorf("Classify(%v) = %q; want %q", err, got, want)
		}
	}

	// A wrapped classified error keeps its class, through one or several wrappers.
	inner := &collector.Error{Class: collector.ClassHTTP, Status: 429}

	if got := Classify(wrapped{wrapped{inner}}); got != "http_status 429" {
		t.Errorf("wrapped: %q", got)
	}

	if got := Classify(joined{io.EOF, &validate.GuardError{Class: validate.ClassTooLarge}}); got != "guard "+validate.ClassTooLarge {
		t.Errorf("joined: %q", got)
	}

	// A guard's note is published; its detail never is.
	if got := Classify(&validate.GuardError{Class: validate.ClassCountDrop, Note: "2 files", Detail: "cloud/acme/r1.json 12 -> 0"}); got != "guard record_count_drop 2 files" {
		t.Errorf("note: %q", got)
	}
}

type wrapped struct{ inner error }

func (w wrapped) Error() string { return "wrapped: " + w.inner.Error() }
func (w wrapped) Unwrap() error { return w.inner }

type joined []error

func (j joined) Error() string   { return "joined" }
func (j joined) Unwrap() []error { return j }

// TestUnpublishedFilesRemoved removes the files of a source marked redistribute: no and of providers and vendors no longer in
// the registry, on any run; a disabled source keeps its files and reports their records.
func TestUnpublishedFilesRemoved(t *testing.T) {
	off := src("off", "cloud", collector.MethodManual, collector.Daily)
	off.Enabled = false
	no := src("no", "cloud", collector.MethodManual, collector.Daily)
	no.Redistribute = collector.RedistributeNo
	hourly := src("hourly", "cloud", collector.MethodManual, collector.Hourly)
	cfg := baseConfig(t, []collector.Source{off, no, hourly})
	hw := &model.HardwarePrice{Id: "gonevendor:cpu:x", Vendor: "gonevendor", Category: model.HardwareCategory_HARDWARE_CATEGORY_CPU, Model: "X", Price: &model.ListPrice{Type: model.ListPriceType_LIST_PRICE_TYPE_RCP, Currency: "USD", Amount: "100"}, Source: "gonevendor"}

	for _, p := range []string{"off", "no", "gone", "hourly"} {
		for _, region := range []string{"r1", "r2"} {
			if _, err := store.Write(cfg.DataDir, store.CloudPath(p, region), &model.CloudOfferFile{Provider: p, Offers: []*model.CloudOffer{cloudOffer(p, region, "a", "1")}}); err != nil {
				t.Fatal(err)
			}
		}
	}

	if _, err := store.Write(cfg.DataDir, store.HardwarePath("gonevendor"), &model.HardwarePriceFile{Vendor: "gonevendor", Prices: []*model.HardwarePrice{hw}}); err != nil {
		t.Fatal(err)
	}

	status, rErr := Run(context.Background(), cfg)

	if rErr != nil {
		t.Fatal(rErr)
	}

	got := tree(t, cfg.DataDir)
	want := []string{"cloud/hourly/r1.json", "cloud/hourly/r2.json", "cloud/off/r1.json", "cloud/off/r2.json"}

	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, want) {
		t.Fatalf("files: %v", keys)
	}

	for _, st := range status.GetSources() {
		if wantRecords := map[string]int32{"off": 2, "no": 0}[st.GetId()]; st.GetId() != "hourly" && st.GetRecords() != wantRecords {
			t.Errorf("%s: records %d; want %d", st.GetId(), st.GetRecords(), wantRecords)
		}
	}

	if invalid := validate.DataTree(cfg.DataDir, cfg.Schemas, collector.Owners(cfg.Sources), func(string, error) {}); invalid != 0 {
		t.Fatalf("%d invalid files left", invalid)
	}
}
