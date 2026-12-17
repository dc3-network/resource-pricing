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
	"slices"
	"strconv"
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
	return &model.CloudOffer{Id: provider + ":" + region + ":" + sku + ":on_demand", Provider: provider, Region: region, Sku: sku, Kind: model.OfferKind_OFFER_KIND_INSTANCE, Class: model.ResourceClass_RESOURCE_CLASS_VM, Resources: &model.Resources{Vcpu: 1, MemoryGib: 1}, Pricing: &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: "USD", Amount: amount}}, Source: provider}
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

// TestRegionFiles publishes one file per region, is byte-stable, removes the file of a region a run no longer produces, and
// rejects a global or unsafe region before writing anything.
func TestRegionFiles(t *testing.T) {
	c := &fixed{id: "acme"}

	for _, region := range []string{"eu-west", "us-east", "ap-south", "sa-east"} {
		for _, sku := range []string{"a", "b", "c", "d"} {
			c.offers = append(c.offers, cloudOffer("acme", region, sku, "0.1"))
		}
	}

	cfg := baseConfig(t, []collector.Source{src("acme", "cloud", collector.MethodAPI, collector.Daily)})
	cfg.Collectors = map[string]collector.Collector{"acme": c}
	collect := func(wantState model.SourceState) map[string]string {
		t.Helper()

		status, rErr := Run(context.Background(), cfg)

		if rErr != nil {
			t.Fatal(rErr)
		}

		if got := status.GetSources()[0]; got.GetState() != wantState {
			t.Fatalf("state %v (%s); want %v", got.GetState(), got.GetMessage(), wantState)
		}

		return tree(t, cfg.DataDir)
	}

	first := collect(model.SourceState_SOURCE_STATE_OK)
	want := []string{"cloud/acme/ap-south.json", "cloud/acme/eu-west.json", "cloud/acme/sa-east.json", "cloud/acme/us-east.json"}

	if got := slices.Sorted(maps.Keys(first)); !slices.Equal(got, want) {
		t.Fatalf("files: %v", got)
	}

	if !maps.Equal(collect(model.SourceState_SOURCE_STATE_OK), first) {
		t.Fatal("a second run changed the tree")
	}

	// Dropping a region (25% of records) removes its file and records the removals. Its file holds 4 records, fewer than
	// validate.MinFileRecords, so the per-file drop guard (TestFileDropGuard) lets it go.
	c.offers = slices.DeleteFunc(c.offers, func(o *model.CloudOffer) bool { return o.GetRegion() == "ap-south" })
	shrunk := collect(model.SourceState_SOURCE_STATE_OK)

	if _, ok := shrunk["cloud/acme/ap-south.json"]; ok || len(shrunk) != 4 {
		t.Fatalf("after dropping a region: %v", slices.Collect(maps.Keys(shrunk)))
	}

	cs := &model.ChangeSet{}

	if ok, err := store.Load(cfg.DataDir, store.ChangesPath(day1), cs); !ok || err != nil || len(cs.GetChanges()) != 4 {
		t.Fatalf("changes: %v %v %v", ok, err, cs)
	}

	// A global or unsafe region fails the source and leaves the tree as it was.
	kept := c.offers

	for _, region := range []string{"global", "../../escape"} {
		c.offers = append(slices.Clone(kept), cloudOffer("acme", region, "z", "0.1"))

		if after := collect(model.SourceState_SOURCE_STATE_FAILED); !maps.Equal(after, shrunk) {
			t.Fatalf("%s: a rejected run changed the tree", region)
		}
	}
}

// TestFileDropGuard rejects a run that removes a region file or shrinks one by more than 30% while the source as a whole stays
// within the limit, lets a file under validate.MinFileRecords records shrink, and accepts any drop for a source in AcceptDrop.
func TestFileDropGuard(t *testing.T) {
	offers := func(sizes map[string]int) []*model.CloudOffer {
		var out []*model.CloudOffer

		for region, n := range sizes {
			for i := range n {
				out = append(out, cloudOffer("acme", region, "s"+strconv.Itoa(i), "0.1"))
			}
		}

		return out
	}

	c := &fixed{id: "acme", offers: offers(map[string]int{"r1": 12, "r2": 12, "r3": 12, "r4": 12, "r5": 12, "tiny": 5})}
	cfg := baseConfig(t, []collector.Source{src("acme", "cloud", collector.MethodAPI, collector.Daily)})
	cfg.Collectors = map[string]collector.Collector{"acme": c}
	collect := func(sizes map[string]int, wantState model.SourceState, wantMessage string) map[string]string {
		t.Helper()

		c.offers = offers(sizes)
		status, rErr := Run(context.Background(), cfg)

		if rErr != nil {
			t.Fatal(rErr)
		}

		if got := status.GetSources()[0]; got.GetState() != wantState || got.GetMessage() != wantMessage {
			t.Fatalf("%v: state %v (%q); want %v (%q)", sizes, got.GetState(), got.GetMessage(), wantState, wantMessage)
		}

		return tree(t, cfg.DataDir)
	}

	collect(map[string]int{"r1": 12, "r2": 12, "r3": 12, "r4": 12, "r5": 12, "tiny": 5}, model.SourceState_SOURCE_STATE_OK, "")
	// A file under MinFileRecords records may shrink by more than 30%.
	kept := collect(map[string]int{"r1": 12, "r2": 12, "r3": 12, "r4": 12, "r5": 12, "tiny": 2}, model.SourceState_SOURCE_STATE_OK, "")

	// A removed region file (19% of the source's records) and a region file down by a third (6%) are each rejected, as are
	// both at once (26%); the previous files stay.
	rejected := []map[string]int{{"r1": 12, "r2": 12, "r3": 12, "r4": 12, "tiny": 2}, {"r1": 8, "r2": 12, "r3": 12, "r4": 12, "r5": 12, "tiny": 2}, {"r1": 8, "r2": 12, "r3": 12, "r4": 12, "tiny": 2}}
	notes := []string{"1 file", "1 file", "2 files"}

	for i, sizes := range rejected {
		if after := collect(sizes, model.SourceState_SOURCE_STATE_FAILED, "guard "+validate.ClassCountDrop+" "+notes[i]); !maps.Equal(after, kept) {
			t.Fatalf("%v: a rejected run changed the tree", sizes)
		}
	}

	// The source-level guard still rejects a drop of more than 30% overall, before the per-file guard.
	collect(map[string]int{"r1": 12, "r2": 12, "tiny": 2}, model.SourceState_SOURCE_STATE_FAILED, "guard "+validate.ClassCountDrop)

	// The override accepts the drop, notes it, removes the region file and records the removals.
	cfg.AcceptDrop = []string{"acme"}
	accepted := collect(map[string]int{"r1": 8, "r2": 12, "r3": 12, "r4": 12, "tiny": 2}, model.SourceState_SOURCE_STATE_OK, "drop accepted")

	if _, ok := accepted["cloud/acme/r5.json"]; ok {
		t.Fatal("the accepted run kept the removed region's file")
	}

	cs := &model.ChangeSet{}

	if ok, err := store.Load(cfg.DataDir, store.ChangesPath(day1), cs); !ok || err != nil || len(cs.GetChanges()) != 16+3 {
		t.Fatalf("changes: %v %v %d", ok, err, len(cs.GetChanges()))
	}

	// It also skips the source-level guard, and notes nothing when there is no drop to accept.
	collect(map[string]int{"r2": 12, "tiny": 2}, model.SourceState_SOURCE_STATE_OK, "drop accepted")
	collect(map[string]int{"r2": 12, "tiny": 2}, model.SourceState_SOURCE_STATE_OK, "")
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
