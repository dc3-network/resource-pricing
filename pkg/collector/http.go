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
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// UserAgent identifies the collector to upstream APIs.
const UserAgent = "dc3-resource-pricing/1 (+https://github.com/dc3-network/resource-pricing)"

const (
	defaultTimeout     = 60 * time.Second
	defaultAttempts    = 4
	defaultBackoff     = time.Second
	maxBackoff         = 60 * time.Second
	defaultRatePerHost = rate.Limit(4)
)

// HTTPClient is the shared client: per-request timeout, retry with exponential backoff on 429 and 5xx, a per-host rate limit and a fixed User-Agent.
type HTTPClient struct {
	client   *http.Client
	attempts int
	backoff  time.Duration
	perHost  rate.Limit
	maxPages int
	mu       sync.Mutex
	limiters map[string]*rate.Limiter
}

// Option configures an HTTPClient.
type Option func(*HTTPClient)

// WithTransport replaces the underlying transport (used for fixture record and replay).
func WithTransport(rt http.RoundTripper) Option {
	return func(c *HTTPClient) { c.client.Transport = rt }
}

// WithBackoff sets the base retry delay.
func WithBackoff(d time.Duration) Option {
	return func(c *HTTPClient) { c.backoff = d }
}

// WithRateLimit sets the per-host request rate.
func WithRateLimit(perSecond float64) Option {
	return func(c *HTTPClient) { c.perHost = rate.Limit(perSecond) }
}

// WithMaxPages makes paginating collectors stop after n pages of each listing; fixture recording and replay only.
func WithMaxPages(n int) Option {
	return func(c *HTTPClient) { c.maxPages = n }
}

// NewHTTPClient returns a client with the default policy.
func NewHTTPClient(opts ...Option) *HTTPClient {
	c := &HTTPClient{client: &http.Client{Timeout: defaultTimeout}, attempts: defaultAttempts, backoff: defaultBackoff, perHost: defaultRatePerHost, limiters: map[string]*rate.Limiter{}}

	for _, o := range opts {
		o(c)
	}

	return c
}

// PageCapReached reports whether a paginating collector must stop after page (1-based) because the client caps pages.
// Production clients have no cap; collectors still apply their own safety limit.
func (c *HTTPClient) PageCapReached(page int) bool {
	return c.maxPages > 0 && page >= c.maxPages
}

// GetJSON fetches rawURL and stream-decodes the JSON body into v. Failures are classified *Error values that never include the URL or body.
func (c *HTTPClient) GetJSON(ctx context.Context, rawURL string, header http.Header, v any) error {
	resp, dErr := c.Get(ctx, rawURL, header)

	if dErr != nil {
		return dErr
	}

	defer resp.Body.Close()

	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return Fail(ClassDecode)
	}

	return nil
}

// GetBytes fetches rawURL and returns its body, failing with decode_error when it exceeds limit bytes.
func (c *HTTPClient) GetBytes(ctx context.Context, rawURL string, header http.Header, limit int64) ([]byte, error) {
	resp, dErr := c.Get(ctx, rawURL, header)

	if dErr != nil {
		return nil, dErr
	}

	defer resp.Body.Close()

	b, rErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))

	if rErr != nil {
		return nil, Fail(ClassNetwork)
	}

	if int64(len(b)) > limit {
		return nil, Fail(ClassDecode)
	}

	return b, nil
}

// Get performs a GET with retries. On success the caller owns the response body.
func (c *HTTPClient) Get(ctx context.Context, rawURL string, header http.Header) (*http.Response, error) {
	var last *Error

	for attempt := 0; attempt < c.attempts; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, c.delay(attempt, last)); err != nil {
				return nil, Fail(ClassTimeout)
			}
		}

		resp, retryAfter, fail := c.try(ctx, rawURL, header)

		if fail == nil {
			return resp, nil
		}

		if !retryable(fail) || ctx.Err() != nil {
			return nil, fail
		}

		last = fail
		last.retryAfter = retryAfter
	}

	return nil, last
}

func (c *HTTPClient) try(ctx context.Context, rawURL string, header http.Header) (*http.Response, time.Duration, *Error) {
	req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)

	if rErr != nil {
		return nil, 0, Fail(ClassInternal)
	}

	for k, vs := range header {
		req.Header[k] = vs
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")

	if err := c.limiter(req.URL.Hostname()).Wait(ctx); err != nil {
		return nil, 0, Fail(ClassTimeout)
	}

	resp, dErr := c.client.Do(req)

	if dErr != nil {
		if ctx.Err() != nil {
			return nil, 0, Fail(ClassTimeout)
		}

		return nil, 0, Fail(ClassNetwork)
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, 0, nil
	}

	// Upstream error bodies are drained and discarded, never stored.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()

	retryAfter, _ := strconv.Atoi(resp.Header.Get("Retry-After"))

	return nil, time.Duration(retryAfter) * time.Second, &Error{Class: ClassHTTP, Status: resp.StatusCode}
}

func (c *HTTPClient) limiter(host string) *rate.Limiter {
	c.mu.Lock()
	defer c.mu.Unlock()

	l, ok := c.limiters[host]

	if !ok {
		l = rate.NewLimiter(c.perHost, 1)
		c.limiters[host] = l
	}

	return l
}

func (c *HTTPClient) delay(attempt int, last *Error) time.Duration {
	d := c.backoff << (attempt - 1)

	if last != nil && last.retryAfter > d {
		d = last.retryAfter
	}

	d = min(d, maxBackoff)

	// Up to 25% jitter spreads retries from concurrent runs.
	return d + time.Duration(rand.Int64N(int64(d)/4+1))
}

func retryable(e *Error) bool {
	switch e.Class {
	case ClassNetwork:
		return true
	case ClassHTTP:
		return e.Status == http.StatusTooManyRequests || e.Status >= 500
	}

	return false
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
