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

// UserAgent identifies the collector to upstream APIs. It carries no URL: www.amd.com resets every connection whose User-Agent
// does (checked 2026-12-20).
const UserAgent = "dc3-resource-pricing/1"

// LinkedUserAgent is UserAgent with the project's URL, for a host that refuses UserAgent: www.intel.com answers it with 403
// (checked 2026-12-20). A collector sends it as the User-Agent header of its requests.
const LinkedUserAgent = UserAgent + " (+https://github.com/dc3-network/resource-pricing)"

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
// A Retry-After on a 429 or 503 pauses every request to that host, not only the one retried, so concurrent requests do not run
// into the same throttle.
type HTTPClient struct {
	client   *http.Client
	attempts int
	backoff  time.Duration
	perHost  rate.Limit
	maxPages int
	mu       sync.Mutex
	limiters map[string]*hostLimit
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
	c := &HTTPClient{client: &http.Client{Timeout: defaultTimeout}, attempts: defaultAttempts, backoff: defaultBackoff, perHost: defaultRatePerHost, limiters: map[string]*hostLimit{}, jsonLimit: maxJSONBytes, streamLimit: maxStreamBytes}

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

// PageLimit returns n, or the client's page cap when that is lower: the most pages a collector that fetches pages ahead may request.
func (c *HTTPClient) PageLimit(n int) int {
	if c.maxPages > 0 {
		return min(n, c.maxPages)
	}

	return n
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
		statsFrom(ctx).read(len(b))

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
		resp.Body = countingBody{ReadCloser: http.MaxBytesReader(nil, resp.Body, c.streamLimit), stats: statsFrom(ctx)}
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

	stats := statsFrom(ctx)

	for attempt := 0; attempt < c.attempts; attempt++ {
		if attempt > 0 {
			d := c.delay(attempt, last)
			stats.retry(d)

			if err := sleep(ctx, d); err != nil {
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

	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", UserAgent)
	}

	stats := statsFrom(ctx)
	host := c.limiter(req.URL.Hostname())
	start := time.Now()

	if err := host.wait(ctx); err != nil {
		return nil, 0, Fail(ClassTimeout)
	}

	stats.waited(time.Since(start))
	stats.request()
	resp, dErr := c.client.Do(req)

	if dErr != nil {
		return nil, 0, transportFailure(ctx)
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, 0, nil
	}

	stats.status(resp.StatusCode, req.URL.Hostname())

	// Upstream error bodies are drained and discarded, never stored.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()

	wait := retryAfter(resp.Header.Get("Retry-After"), time.Now())

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		host.pause(min(wait, maxBackoff))
	}

	return nil, wait, &Error{Class: ClassHTTP, Status: resp.StatusCode}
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

func (c *HTTPClient) limiter(host string) *hostLimit {
	c.mu.Lock()
	defer c.mu.Unlock()

	l, ok := c.limiters[host]

	if !ok {
		l = &hostLimit{rate: rate.NewLimiter(c.perHost, 1)}
		c.limiters[host] = l
	}

	return l
}

// hostLimit paces the requests to one host: its rate limit, and a pause while the host asks clients to back off.
type hostLimit struct {
	rate  *rate.Limiter
	mu    sync.Mutex
	until time.Time
}

// wait blocks until the host is not paused and its rate limit admits a request.
func (h *hostLimit) wait(ctx context.Context) error {
	for d := h.paused(); d > 0; d = h.paused() {
		if err := sleep(ctx, d); err != nil {
			return err
		}
	}

	return h.rate.Wait(ctx)
}

func (h *hostLimit) paused() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()

	return time.Until(h.until)
}

// pause holds the host's requests for d from now, unless it is already paused for longer.
func (h *hostLimit) pause(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if t := time.Now().Add(d); t.After(h.until) {
		h.until = t
	}
}

// delay is the wait before a retry: exponential backoff with up to 25% jitter, which spreads retries from concurrent runs, or
// the upstream's Retry-After when that is longer, as given. Both are capped at maxBackoff.
func (c *HTTPClient) delay(attempt int, last *Error) time.Duration {
	d := c.backoff << (attempt - 1)
	d = min(d+time.Duration(rand.Int64N(int64(d)/4+1)), maxBackoff)

	if last != nil && last.retryAfter > d {
		return min(last.retryAfter, maxBackoff)
	}

	return d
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
