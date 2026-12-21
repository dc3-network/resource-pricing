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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// server answers with the given status codes in turn, then 200 with body.
func server(t *testing.T, body string, codes ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))

		if r.Header.Get("User-Agent") != UserAgent {
			t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
		}

		if n <= len(codes) {
			if codes[n-1] == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "1")
			}

			w.WriteHeader(codes[n-1])
			_, _ = w.Write([]byte("upstream error body with secret token=abc"))

			return
		}

		_, _ = w.Write([]byte(body))
	}))

	t.Cleanup(srv.Close)

	return srv, &calls
}

func fast() *HTTPClient {
	return NewHTTPClient(WithBackoff(time.Millisecond), WithRateLimit(1000))
}

func TestRetriesServerErrorsThenSucceeds(t *testing.T) {
	srv, calls := server(t, `{"ok": true}`, 500, 502, 503)

	var v struct{ OK bool }

	if err := fast().GetJSON(context.Background(), srv.URL+"/x?key=secret", nil, &v); err != nil || !v.OK {
		t.Fatalf("got %v, %v", v, err)
	}

	if calls.Load() != 4 {
		t.Fatalf("calls = %d; want 4", calls.Load())
	}
}

func TestGivesUpAfterMaxAttempts(t *testing.T) {
	srv, calls := server(t, `{}`, 500, 500, 500, 500, 500)
	err := fast().GetJSON(context.Background(), srv.URL+"/x?key=secret", nil, &struct{}{})

	if calls.Load() != defaultAttempts {
		t.Fatalf("calls = %d; want %d", calls.Load(), defaultAttempts)
	}

	e, ok := err.(*Error)

	if !ok || e.Error() != "http_status 500" {
		t.Fatalf("got %v", err)
	}

	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatal("error leaks the URL or body")
	}
}

func TestDoesNotRetryClientErrors(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404} {
		srv, calls := server(t, `{}`, code, code)
		err := fast().GetJSON(context.Background(), srv.URL, nil, &struct{}{})

		if calls.Load() != 1 || err.(*Error).Status != code {
			t.Errorf("%d: calls = %d, err = %v", code, calls.Load(), err)
		}
	}
}

func TestHonoursRetryAfterOn429(t *testing.T) {
	srv, calls := server(t, `{}`, 429)
	start := time.Now()

	if err := fast().GetJSON(context.Background(), srv.URL, nil, &struct{}{}); err != nil {
		t.Fatal(err)
	}

	if calls.Load() != 2 || time.Since(start) < time.Second {
		t.Fatalf("calls = %d after %s; want a retry after at least 1s", calls.Load(), time.Since(start))
	}
}

func TestNetworkErrorClass(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	if err := fast().GetJSON(context.Background(), url, nil, &struct{}{}); err == nil || err.Error() != ClassNetwork {
		t.Fatalf("got %v", err)
	}
}

func TestTimeoutClass(t *testing.T) {
	srv, _ := server(t, `{}`, 503, 503, 503)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	slow := NewHTTPClient(WithBackoff(time.Second), WithRateLimit(1000))

	if err := slow.GetJSON(ctx, srv.URL, nil, &struct{}{}); err == nil || err.Error() != ClassTimeout {
		t.Fatalf("got %v", err)
	}
}

func TestDecodeErrorClass(t *testing.T) {
	srv, _ := server(t, `not json`)

	if err := fast().GetJSON(context.Background(), srv.URL, nil, &struct{}{}); err == nil || err.Error() != ClassDecode {
		t.Fatalf("got %v", err)
	}
}

func TestPerHostRateLimit(t *testing.T) {
	srv, _ := server(t, `{}`)
	c := NewHTTPClient(WithRateLimit(10))
	start := time.Now()

	for i := 0; i < 4; i++ {
		if err := c.GetJSON(context.Background(), srv.URL, nil, &struct{}{}); err != nil {
			t.Fatal(err)
		}
	}

	// Burst 1 at 10/s: the 2nd-4th requests wait ~100ms each.
	if elapsed := time.Since(start); elapsed < 250*time.Millisecond {
		t.Fatalf("4 requests took %s; rate limit not applied", elapsed)
	}
}

func TestCallerHeadersAreSent(t *testing.T) {
	var got string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	if err := fast().GetJSON(context.Background(), srv.URL, http.Header{"Authorization": {"Bearer x"}}, &struct{}{}); err != nil || got != "Bearer x" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// TestCallerUserAgentIsSent sends a caller's User-Agent in place of UserAgent.
func TestCallerUserAgentIsSent(t *testing.T) {
	var got string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	if err := fast().GetJSON(context.Background(), srv.URL, http.Header{"User-Agent": {LinkedUserAgent}}, &struct{}{}); err != nil || got != LinkedUserAgent {
		t.Fatalf("got %q, %v", got, err)
	}
}

// TestRetriesBodyReadFailures cuts the first response off mid-body: the read failure is retried, not returned.
func TestRetriesBodyReadFailures(t *testing.T) {
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1)%2 == 1 {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"ok": tr`))

			return
		}

		_, _ = w.Write([]byte(`{"ok": true}`))
	}))
	defer srv.Close()

	var v struct{ OK bool }

	if err := fast().GetJSON(context.Background(), srv.URL, nil, &v); err != nil || !v.OK || calls.Load() != 2 {
		t.Fatalf("got %v, %v after %d calls", v, err, calls.Load())
	}

	b, gErr := fast().GetBytes(context.Background(), srv.URL, nil, 1<<10)

	if gErr != nil || string(b) != `{"ok": true}` || calls.Load() != 4 {
		t.Fatalf("GetBytes: %q, %v after %d calls", b, gErr, calls.Load())
	}
}

func TestBodyLimits(t *testing.T) {
	srv, calls := server(t, `{"data": "0123456789"}`)
	c := fast()
	c.jsonLimit, c.streamLimit = 8, 8

	if err := c.GetJSON(context.Background(), srv.URL, nil, &struct{}{}); err == nil || err.Error() != ClassDecode || calls.Load() != 1 {
		t.Fatalf("GetJSON over its limit: %v after %d calls", err, calls.Load())
	}

	if _, err := c.GetBytes(context.Background(), srv.URL, nil, 8); err == nil || err.Error() != ClassDecode {
		t.Fatalf("GetBytes over its limit: %v", err)
	}

	resp, gErr := c.Get(context.Background(), srv.URL, nil)

	if gErr != nil {
		t.Fatal(gErr)
	}

	defer resp.Body.Close()

	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("Get streamed past its limit")
	}
}

func TestAcceptHeader(t *testing.T) {
	var got string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Accept")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	caller := http.Header{"Accept": {"application/vnd.github+json"}}

	if err := fast().GetJSON(ctx, srv.URL, nil, &struct{}{}); err != nil || got != "application/json" {
		t.Fatalf("GetJSON: Accept %q, %v", got, err)
	}

	if err := fast().GetJSON(ctx, srv.URL, caller, &struct{}{}); err != nil || got != "application/vnd.github+json" || len(caller) != 1 {
		t.Fatalf("GetJSON with the caller's Accept: %q, %v", got, err)
	}

	if _, err := fast().GetBytes(ctx, srv.URL, nil, 1<<10); err != nil || got != "" {
		t.Fatalf("GetBytes: Accept %q, %v", got, err)
	}

	if _, err := fast().GetBytes(ctx, srv.URL, http.Header{"Accept": {"text/markdown"}}, 1<<10); err != nil || got != "text/markdown" {
		t.Fatalf("GetBytes with the caller's Accept: %q, %v", got, err)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 17, 7, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{"": 0, "3": 3 * time.Second, "-5": 0, "soon": 0, now.Add(90 * time.Second).Format(http.TimeFormat): 90 * time.Second, now.Add(-time.Minute).Format(http.TimeFormat): 0}

	for v, want := range cases {
		if got := retryAfter(v, now); got != want {
			t.Errorf("retryAfter(%q) = %s; want %s", v, got, want)
		}
	}
}

func TestDelay(t *testing.T) {
	c := NewHTTPClient(WithBackoff(time.Second))

	for attempt, base := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second} {
		if d := c.delay(attempt, nil); d < base || d > base+base/4 {
			t.Errorf("attempt %d: %s", attempt, d)
		}
	}

	if d := c.delay(1, &Error{retryAfter: 30 * time.Second}); d != 30*time.Second {
		t.Errorf("Retry-After 30s: waited %s; want exactly 30s", d)
	}

	if d := c.delay(1, &Error{retryAfter: time.Hour}); d != maxBackoff {
		t.Errorf("Retry-After 1h: waited %s; want %s", d, maxBackoff)
	}

	if d := c.delay(9, nil); d != maxBackoff {
		t.Errorf("attempt 9: %s", d)
	}
}
