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
	"sync"
)

// Ordered calls fetch for the indexes 0 to n-1, at most width at a time, and hands each result to use in index order as soon as
// it and every earlier one are in, so a collector fetches concurrently yet builds its output exactly as a sequential loop would.
// A result waiting for use holds its slot, so at most width results are in memory. It stops after index n-1 or once use reports
// done; the first error, from fetch or use, is returned. Either way the calls still in flight are cancelled and awaited, and
// their results are dropped. The requests themselves still go through the client's per-host rate limit.
func Ordered[T any](ctx context.Context, n int, width int, fetch func(ctx context.Context, i int) (T, error), use func(i int, v T) (bool, error)) error {
	type result struct {
		v   T
		err error
	}

	runCtx, cancel := context.WithCancel(ctx)
	results := make([]chan result, n)
	slots := make(chan struct{}, max(width, 1))
	var wg sync.WaitGroup

	for i := range results {
		results[i] = make(chan result, 1)
	}

	defer wg.Wait()
	defer cancel()

	wg.Go(func() {
		for i := range n {
			select {
			case slots <- struct{}{}:
			case <-runCtx.Done():
				return
			}

			wg.Go(func() {
				v, fErr := fetch(runCtx, i)
				results[i] <- result{v: v, err: fErr}
			})
		}
	})

	for i := range n {
		var r result

		select {
		case r = <-results[i]:
		case <-ctx.Done():
			return Fail(ClassTimeout)
		}

		if r.err != nil {
			return r.err
		}

		done, uErr := use(i, r.v)

		if uErr != nil || done {
			return uErr
		}

		<-slots
	}

	return nil
}
