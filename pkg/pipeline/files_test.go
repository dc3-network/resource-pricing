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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
)

// fixed is a cloud collector that returns a copy of its offers, after waiting for start when start is set.
type fixed struct {
	id     string
	offers []*model.CloudOffer
	start  *sync.WaitGroup
}

func (f *fixed) ID() string                 { return f.id }
func (f *fixed) Kind() model.FileKind       { return model.FileKind_FILE_KIND_CLOUD }
func (f *fixed) Provider() string           { return f.id }
func (f *fixed) Cadence() collector.Cadence { return collector.Daily }
func (f *fixed) RequiredEnv() []string      { return nil }

func (f *fixed) Collect(ctx context.Context) (*collector.Result, error) {
	if f.start != nil {
		f.start.Done()
		done := make(chan struct{})

		go func() {
			f.start.Wait()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			return nil, collector.Fail(collector.ClassTimeout)
		}
	}

	return &collector.Result{Offers: slices.Clone(f.offers)}, nil
}

func cloudOffer(provider string, region string, sku string, amount string) *model.CloudOffer {
	return &model.CloudOffer{Id: provider + ":" + region + ":" + sku + ":on_demand", Provider: provider, Region: region, Sku: sku, Kind: model.OfferKind_OFFER_KIND_INSTANCE, Class: model.ResourceClass_RESOURCE_CLASS_VM, Pricing: &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: amount}}, Source: provider}
}

func tree(t *testing.T, dir string) map[string]string {
	t.Helper()

	out := map[string]string{}

	if err := store.WalkData(dir, func(rel string, b []byte) error {
		out[rel] = string(b)

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	return out
}

// TestRegionSplit publishes a provider over the size budget as one file per region, switches layouts both ways without a
// spurious change, removes the files a run no longer produces, and rejects an unsafe region before writing anything.
func TestRegionSplit(t *testing.T) {
	c := &fixed{id: "acme"}

	for _, region := range []string{"eu-west", "us-east", "ap-south", "sa-east"} {
		for _, sku := range []string{"a", "b", "c", "d"} {
			c.offers = append(c.offers, cloudOffer("acme", region, sku, "0.1"))
		}
	}

	cfg := baseConfig(t, []collector.Source{src("acme", "cloud", collector.MethodAPI, collector.Daily)})
	cfg.Collectors = map[string]collector.Collector{"acme": c}
	collect := func(limit int, wantState model.SourceState) map[string]string {
		t.Helper()

		splitAbove = limit
		defer func() { splitAbove = validate.MaxFileBytes }()

		status, rErr := Run(context.Background(), cfg)

		if rErr != nil {
			t.Fatal(rErr)
		}

		if got := status.GetSources()[0]; got.GetState() != wantState {
			t.Fatalf("state %v (%s); want %v", got.GetState(), got.GetMessage(), wantState)
		}

		return tree(t, cfg.DataDir)
	}

	single := collect(validate.MaxFileBytes, model.SourceState_SOURCE_STATE_OK)

	if _, ok := single["cloud/acme.json"]; !ok || len(single) != 1 {
		t.Fatalf("single layout: %v", slices.Collect(maps.Keys(single)))
	}

	split := collect(100, model.SourceState_SOURCE_STATE_OK)
	want := []string{"cloud/acme/ap-south.json", "cloud/acme/eu-west.json", "cloud/acme/sa-east.json", "cloud/acme/us-east.json"}

	if got := slices.Sorted(maps.Keys(split)); !slices.Equal(got, want) {
		t.Fatalf("split layout: %v", got)
	}

	if !maps.Equal(collect(100, model.SourceState_SOURCE_STATE_OK), split) {
		t.Fatal("a second split run changed the tree")
	}

	// Dropping a region (25% of records) removes its file and records the removals.
	c.offers = slices.DeleteFunc(c.offers, func(o *model.CloudOffer) bool { return o.GetRegion() == "ap-south" })
	shrunk := collect(100, model.SourceState_SOURCE_STATE_OK)

	if _, ok := shrunk["cloud/acme/ap-south.json"]; ok || len(shrunk) != 4 {
		t.Fatalf("after dropping a region: %v", slices.Collect(maps.Keys(shrunk)))
	}

	cs := &model.ChangeSet{}

	if ok, err := store.Load(cfg.DataDir, store.ChangesPath(day1), cs); !ok || err != nil || len(cs.GetChanges()) != 4 {
		t.Fatalf("changes: %v %v %v", ok, err, cs)
	}

	// Back under the budget: one file again, the region directory gone, and no change beyond the earlier removals.
	merged := collect(validate.MaxFileBytes, model.SourceState_SOURCE_STATE_OK)

	if _, ok := merged["cloud/acme.json"]; !ok || len(merged) != 2 {
		t.Fatalf("merged layout: %v", slices.Collect(maps.Keys(merged)))
	}

	if _, err := os.Stat(filepath.Join(cfg.DataDir, "v1", "cloud", "acme")); !os.IsNotExist(err) {
		t.Fatal("empty region directory left behind")
	}

	// An unsafe region fails the source and leaves the tree as it was.
	c.offers = append(c.offers, cloudOffer("acme", "../../escape", "a", "0.1"))

	if after := collect(100, model.SourceState_SOURCE_STATE_FAILED); !maps.Equal(after, merged) {
		t.Fatal("a rejected run changed the tree")
	}
}

// TestCollectorsRunConcurrently fails unless every collector is running at the same time: each waits for all to start.
func TestCollectorsRunConcurrently(t *testing.T) {
	var start sync.WaitGroup

	ids := []string{"c3", "c1", "c2"}
	start.Add(len(ids))
	cfg := baseConfig(t, nil)

	for _, id := range ids {
		cfg.Sources = append(cfg.Sources, src(id, "cloud", collector.MethodAPI, collector.Daily))
		cfg.Collectors[id] = &fixed{id: id, offers: []*model.CloudOffer{cloudOffer(id, "r1", "a", "1")}, start: &start}
	}

	status, rErr := Run(context.Background(), cfg)

	if rErr != nil {
		t.Fatal(rErr)
	}

	for _, st := range status.GetSources() {
		if st.GetState() != model.SourceState_SOURCE_STATE_OK {
			t.Fatalf("%s: %v %s", st.GetId(), st.GetState(), st.GetMessage())
		}
	}

	if len(tree(t, cfg.DataDir)) != len(ids) {
		t.Fatal("not every collector wrote its file")
	}
}
