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

package collector

import (
	"context"
	"io"
	"testing"
	"time"
)

func TestStatsCountRequestsRetriesAndBytes(t *testing.T) {
	body := `{"ok": true}`
	srv, _ := server(t, body, 429, 503)
	stats := &Stats{}
	ctx := WithStats(context.Background(), stats)

	if err := fast().GetJSON(ctx, srv.URL, nil, &struct{}{}); err != nil {
		t.Fatal(err)
	}

	got := stats.Snapshot()

	if got.Requests != 3 || got.Retries != 2 || got.Throttled != 1 || got.ServerErrors != 1 || got.ThrottledHosts != "127.0.0.1:1" || got.Bytes != int64(len(body)) {
		t.Fatalf("got %+v", got)
	}

	// The 429 carries Retry-After: 1.
	if got.BackoffWait < time.Second {
		t.Fatalf("backoff wait %s; want at least the 1s Retry-After", got.BackoffWait)
	}
}

func TestStatsCountStreamedBytes(t *testing.T) {
	body := "0123456789"
	srv, _ := server(t, body)
	stats := &Stats{}
	resp, gErr := fast().Get(WithStats(context.Background(), stats), srv.URL, nil)

	if gErr != nil {
		t.Fatal(gErr)
	}

	defer resp.Body.Close()

	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}

	if got := stats.Snapshot(); got.Requests != 1 || got.Bytes != int64(len(body)) {
		t.Fatalf("got %+v", got)
	}
}

func TestStatsLimiterWait(t *testing.T) {
	srv, _ := server(t, `{}`)
	c := NewHTTPClient(WithRateLimit(10))
	stats := &Stats{}
	ctx := WithStats(context.Background(), stats)

	for range 3 {
		if err := c.GetJSON(ctx, srv.URL, nil, &struct{}{}); err != nil {
			t.Fatal(err)
		}
	}

	// Burst 1 at 10/s: the 2nd and 3rd requests wait ~100ms each.
	if got := stats.Snapshot(); got.Requests != 3 || got.LimiterWait < 150*time.Millisecond {
		t.Fatalf("got %+v", got)
	}
}

// TestStatsOptional runs requests without stats and reads a nil *Stats.
func TestStatsOptional(t *testing.T) {
	srv, _ := server(t, `{}`, 500)

	if err := fast().GetJSON(context.Background(), srv.URL, nil, &struct{}{}); err != nil {
		t.Fatal(err)
	}

	var none *Stats

	if got := none.Snapshot(); got != (StatsSnapshot{}) {
		t.Fatalf("nil stats: %+v", got)
	}
}
