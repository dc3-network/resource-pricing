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
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
)

// retaining is a fixed collector that also names regions to retain.
type retaining struct {
	*fixed
	retain []string
}

func (r *retaining) Collect(ctx context.Context) (*collector.Result, error) {
	res, cErr := r.fixed.Collect(ctx)

	if cErr != nil {
		return nil, cErr
	}

	res.Retain = r.retain

	return res, nil
}

// TestRetainedRegions covers a region the provider stops pricing but still runs: its previous offers are republished marked
// stale with the date of the collection they come from, which later runs keep, until the collector no longer retains it.
func TestRetainedRegions(t *testing.T) {
	acme := &retaining{fixed: &fixed{id: "acme", offers: []*model.CloudOffer{cloudOffer("acme", "r1", "a", "0.1"), cloudOffer("acme", "r2", "a", "0.2")}}}
	cfg := baseConfig(t, []collector.Source{src("acme", "cloud", collector.MethodAPI, collector.Daily)})
	cfg.Collectors = map[string]collector.Collector{"acme": acme}
	run := func(day int) *model.SourceStatus {
		t.Helper()

		cfg.Now = day1.Add(time.Duration(day) * 24 * time.Hour)
		status, rErr := Run(context.Background(), cfg)

		if rErr != nil {
			t.Fatal(rErr)
		}

		cfg.Previous = status

		return status.GetSources()[0]
	}
	region := func(name string) *model.CloudOffer {
		t.Helper()

		f := &model.CloudOfferFile{}

		if ok, lErr := store.Load(cfg.DataDir, store.CloudPath("acme", name), f); !ok || lErr != nil || len(f.GetOffers()) != 1 {
			return nil
		}

		return f.GetOffers()[0]
	}

	run(0)

	// r2 is no longer priced but retained; r1's price changes.
	acme.offers, acme.retain = []*model.CloudOffer{cloudOffer("acme", "r1", "a", "0.3")}, []string{"r2"}

	for day := 1; day <= 2; day++ {
		st := run(day)
		r2 := region("r2")

		if st.GetState() != model.SourceState_SOURCE_STATE_OK || st.GetRecords() != 2 || region("r1").GetPrice().GetAmount() != "0.3" {
			t.Fatalf("day %d: %v, %d records, r1 %v", day, st.GetState(), st.GetRecords(), region("r1"))
		}

		if r2.GetPrice().GetAmount() != "0.2" || r2.GetAttrs()[attrStale] != "true" || r2.GetAttrs()[attrPriceAsOf] != day1.Format(time.DateOnly) {
			t.Fatalf("day %d: r2 %v", day, r2)
		}
	}

	// A region both priced and retained is a collector error: the source fails and keeps its files.
	acme.offers = append(acme.offers, cloudOffer("acme", "r2", "a", "0.4"))

	if st := run(3); st.GetState() != model.SourceState_SOURCE_STATE_FAILED || st.GetMessage() != collector.ClassInternal || region("r2").GetPrice().GetAmount() != "0.2" {
		t.Fatalf("priced and retained: %v %q, r2 %v", st.GetState(), st.GetMessage(), region("r2"))
	}

	// Once the collector no longer retains r2, its file is removed: a drop in records like any other (here accepted, as an
	// accept_drop run does).
	acme.offers, acme.retain, cfg.AcceptDrop = acme.offers[:1], nil, []string{"acme"}

	if st := run(4); st.GetState() != model.SourceState_SOURCE_STATE_OK || region("r2") != nil {
		t.Fatalf("released: %v, r2 %v", st.GetState(), region("r2"))
	}
}
