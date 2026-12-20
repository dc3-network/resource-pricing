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
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// jittery returns i after a random delay, tracking the most calls in flight at once.
func jittery(inFlight *atomic.Int32, most *atomic.Int32) func(ctx context.Context, i int) (int, error) {
	return func(ctx context.Context, i int) (int, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)

		for {
			m := most.Load()

			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}

		if err := sleep(ctx, time.Duration(rand.IntN(3000))*time.Microsecond); err != nil {
			return 0, Fail(ClassTimeout)
		}

		return i, nil
	}
}

func TestOrderedUsesResultsInOrder(t *testing.T) {
	var inFlight, most atomic.Int32
	var got []int

	oErr := Ordered(context.Background(), 50, 4, jittery(&inFlight, &most), func(i int, v int) (bool, error) {
		got = append(got, v)

		return false, nil
	})

	if oErr != nil {
		t.Fatal(oErr)
	}

	want := make([]int, 50)

	for i := range want {
		want[i] = i
	}

	if !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}

	if most.Load() > 4 || most.Load() < 2 {
		t.Fatalf("at most %d calls in flight; want 2 to 4", most.Load())
	}
}

func TestOrderedStopsWhenDone(t *testing.T) {
	var inFlight, most atomic.Int32
	var used []int

	oErr := Ordered(context.Background(), 100, 3, jittery(&inFlight, &most), func(i int, v int) (bool, error) {
		used = append(used, v)

		return v == 9, nil
	})

	if oErr != nil || len(used) != 10 || inFlight.Load() != 0 {
		t.Fatalf("used %v, %d in flight, %v", used, inFlight.Load(), oErr)
	}
}

func TestOrderedReturnsTheFirstErrorInOrder(t *testing.T) {
	var used []int

	fetch := func(ctx context.Context, i int) (int, error) {
		if i >= 5 {
			return 0, &Error{Class: ClassHTTP, Status: 500 + i}
		}

		return i, nil
	}

	oErr := Ordered(context.Background(), 20, 4, fetch, func(i int, v int) (bool, error) {
		used = append(used, v)

		return false, nil
	})

	if oErr == nil || oErr.Error() != "http_status 505" || len(used) != 5 {
		t.Fatalf("used %v, %v", used, oErr)
	}

	uErr := Ordered(context.Background(), 20, 4, fetch, func(i int, v int) (bool, error) {
		if i == 2 {
			return false, Fail(ClassParse)
		}

		return false, nil
	})

	if uErr == nil || uErr.Error() != ClassParse {
		t.Fatalf("use error: %v", uErr)
	}
}

// TestHostPausedByRetryAfter pauses a second request to the host while the first waits out a 429's Retry-After.
func TestHostPausedByRetryAfter(t *testing.T) {
	srv, calls := server(t, `{}`, 429)
	c := fast()
	ctx := context.Background()
	start := time.Now()
	first := make(chan error, 1)

	go func() {
		first <- c.GetJSON(ctx, srv.URL, nil, &struct{}{})
	}()

	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}

	// Let the 429 land before the second request asks.
	time.Sleep(50 * time.Millisecond)

	if err := c.GetJSON(ctx, srv.URL, nil, &struct{}{}); err != nil {
		t.Fatal(err)
	}

	if elapsed := time.Since(start); elapsed < time.Second {
		t.Fatalf("second request sent %s after a 429 with Retry-After: 1", elapsed)
	}

	if err := <-first; err != nil {
		t.Fatal(err)
	}
}
