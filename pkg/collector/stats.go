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
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Stats counts the HTTP work of the requests made under one context (WithStats): one collection. The client updates it
// concurrently; every method is safe on a nil *Stats, which counts nothing. It holds no URLs or bodies.
type Stats struct {
	requests     atomic.Int64
	retries      atomic.Int64
	throttled    atomic.Int64
	serverErrors atomic.Int64
	bytes        atomic.Int64
	limiterWait  atomic.Int64
	backoffWait  atomic.Int64
	// throttledHosts counts 429 responses by host.
	mu             sync.Mutex
	throttledHosts map[string]int64
}

// StatsSnapshot is a point-in-time copy of Stats.
type StatsSnapshot struct {
	// Requests counts attempts sent upstream, retries included.
	Requests int64
	Retries  int64
	// Throttled counts 429 responses and ServerErrors 5xx responses.
	Throttled    int64
	ServerErrors int64
	// ThrottledHosts lists the hosts that answered 429 with their counts, "host:n" comma-separated in host order.
	ThrottledHosts string
	// Bytes counts response bodies read, decompressed.
	Bytes int64
	// LimiterWait is the time spent waiting for the per-host rate limiter, BackoffWait the time spent sleeping before retries.
	// Both are summed over concurrent requests, so they can exceed the collection's wall time.
	LimiterWait time.Duration
	BackoffWait time.Duration
}

type statsKey struct{}

// WithStats returns a context whose requests through HTTPClient are counted in s.
func WithStats(ctx context.Context, s *Stats) context.Context {
	return context.WithValue(ctx, statsKey{}, s)
}

func statsFrom(ctx context.Context) *Stats {
	s, _ := ctx.Value(statsKey{}).(*Stats)

	return s
}

// Snapshot returns the current counts.
func (s *Stats) Snapshot() StatsSnapshot {
	if s == nil {
		return StatsSnapshot{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	hosts := make([]string, 0, len(s.throttledHosts))

	for _, h := range slices.Sorted(maps.Keys(s.throttledHosts)) {
		hosts = append(hosts, h+":"+strconv.FormatInt(s.throttledHosts[h], 10))
	}

	return StatsSnapshot{Requests: s.requests.Load(), Retries: s.retries.Load(), Throttled: s.throttled.Load(), ServerErrors: s.serverErrors.Load(), ThrottledHosts: strings.Join(hosts, ","), Bytes: s.bytes.Load(), LimiterWait: time.Duration(s.limiterWait.Load()), BackoffWait: time.Duration(s.backoffWait.Load())}
}

func (s *Stats) request() {
	if s != nil {
		s.requests.Add(1)
	}
}

func (s *Stats) retry(wait time.Duration) {
	if s != nil {
		s.retries.Add(1)
		s.backoffWait.Add(int64(wait))
	}
}

func (s *Stats) status(code int, host string) {
	if s == nil {
		return
	}

	switch {
	case code == http.StatusTooManyRequests:
		s.throttled.Add(1)
		s.mu.Lock()

		if s.throttledHosts == nil {
			s.throttledHosts = map[string]int64{}
		}

		s.throttledHosts[host]++
		s.mu.Unlock()
	case code >= 500:
		s.serverErrors.Add(1)
	}
}

func (s *Stats) read(n int) {
	if s != nil {
		s.bytes.Add(int64(n))
	}
}

func (s *Stats) waited(d time.Duration) {
	if s != nil {
		s.limiterWait.Add(int64(d))
	}
}

// countingBody counts the bytes a caller reads from a streamed body.
type countingBody struct {
	io.ReadCloser
	stats *Stats
}

func (b countingBody) Read(p []byte) (int, error) {
	n, rErr := b.ReadCloser.Read(p)
	b.stats.read(n)

	return n, rErr
}
