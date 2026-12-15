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
