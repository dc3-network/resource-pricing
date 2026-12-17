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
	"bytes"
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
	// maxJSONBytes bounds a GetJSON body. The largest JSON response read whole is an Azure retail prices page, 0.6 MB (measured
	// 2026-12-17), so this is generous.
	maxJSONBytes = 64 << 20
	// maxStreamBytes bounds a body streamed through Get. The largest is the Azure pricing calculator's data, 65 MB (measured
	// 2026-12-17).
	maxStreamBytes = 512 << 20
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
	// jsonLimit and streamLimit bound GetJSON and Get bodies.
	jsonLimit   int64
	streamLimit int64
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
	c := &HTTPClient{client: &http.Client{Timeout: defaultTimeout}, attempts: defaultAttempts, backoff: defaultBackoff, perHost: defaultRatePerHost, limiters: map[string]*rate.Limiter{}, jsonLimit: maxJSONBytes, streamLimit: maxStreamBytes}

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

// GetJSON fetches rawURL and decodes its JSON body, at most maxJSONBytes, into v. It asks for application/json unless header
// sets Accept. Failures are classified *Error values that never include the URL or body.
func (c *HTTPClient) GetJSON(ctx context.Context, rawURL string, header http.Header, v any) error {
	b, gErr := c.GetBytes(ctx, rawURL, withAccept(header, "application/json"), c.jsonLimit)

	if gErr != nil {
		return gErr
	}

	if err := json.NewDecoder(bytes.NewReader(b)).Decode(v); err != nil {
		return Fail(ClassDecode)
	}

	return nil
}

// GetBytes fetches rawURL and returns its body, failing with decode_error when it exceeds limit bytes. The body is read inside
// each attempt, so a connection lost mid-body is retried like any other network error.
func (c *HTTPClient) GetBytes(ctx context.Context, rawURL string, header http.Header, limit int64) ([]byte, error) {
	var body []byte

	fail := c.do(ctx, rawURL, header, func(resp *http.Response) *Error {
		defer resp.Body.Close()

		b, rErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))

		if rErr != nil {
			return transportFailure(ctx)
		}

		if int64(len(b)) > limit {
			return Fail(ClassDecode)
		}

		body = b

		return nil
	})

	if fail != nil {
		return nil, fail
	}

	return body, nil
}

// Get performs a GET with retries and returns the response for stream parsing; the caller owns its body, which fails to read
// past maxStreamBytes. Only the request is retried: a failure while the caller reads the body is the caller's.
func (c *HTTPClient) Get(ctx context.Context, rawURL string, header http.Header) (*http.Response, error) {
	var out *http.Response

	fail := c.do(ctx, rawURL, header, func(resp *http.Response) *Error {
		resp.Body = http.MaxBytesReader(nil, resp.Body, c.streamLimit)
		out = resp

		return nil
	})

	if fail != nil {
		return nil, fail
	}

	return out, nil
}

// do performs a GET with retries on 429, 5xx and network errors. read handles each 2xx response and closes its body unless it
// hands the body on; a retryable failure it returns retries the request.
func (c *HTTPClient) do(ctx context.Context, rawURL string, header http.Header, read func(resp *http.Response) *Error) *Error {
	var last *Error

	for attempt := 0; attempt < c.attempts; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, c.delay(attempt, last)); err != nil {
				return Fail(ClassTimeout)
			}
		}

		resp, wait, fail := c.try(ctx, rawURL, header)

		if fail == nil {
			fail = read(resp)
		}

		if fail == nil {
			return nil
		}

		if !retryable(fail) || ctx.Err() != nil {
			return fail
		}

		last = fail
		last.retryAfter = wait
	}

	return last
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

	if err := c.limiter(req.URL.Hostname()).Wait(ctx); err != nil {
		return nil, 0, Fail(ClassTimeout)
	}

	resp, dErr := c.client.Do(req)

	if dErr != nil {
		return nil, 0, transportFailure(ctx)
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, 0, nil
	}

	// Upstream error bodies are drained and discarded, never stored.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()

	return nil, retryAfter(resp.Header.Get("Retry-After"), time.Now()), &Error{Class: ClassHTTP, Status: resp.StatusCode}
}

// transportFailure classifies a failed request or body read: a timeout once ctx is done, else a (retryable) network error.
func transportFailure(ctx context.Context) *Error {
	if ctx.Err() != nil {
		return Fail(ClassTimeout)
	}

	return Fail(ClassNetwork)
}

// retryAfter parses a Retry-After value, delay-seconds or an HTTP-date, into a wait from now; 0 when absent or invalid.
func retryAfter(v string, now time.Time) time.Duration {
	if secs, err := strconv.Atoi(v); err == nil {
		return max(time.Duration(secs)*time.Second, 0)
	}

	if at, err := http.ParseTime(v); err == nil {
		return max(at.Sub(now), 0)
	}

	return 0
}

// withAccept returns header with Accept set to accept, unless the caller already set one. header is never modified.
func withAccept(header http.Header, accept string) http.Header {
	if header.Get("Accept") != "" {
		return header
	}

	out := header.Clone()

	if out == nil {
		out = http.Header{}
	}

	out.Set("Accept", accept)

	return out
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
