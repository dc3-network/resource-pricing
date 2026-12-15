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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFixtureNameDropsCredentials(t *testing.T) {
	a, _ := http.NewRequest(http.MethodGet, "https://api.example.com/v1/skus?pageSize=5&key=SECRET&b=2", nil)
	b, _ := http.NewRequest(http.MethodGet, "https://api.example.com/v1/skus?b=2&Token=OTHER&pageSize=5", nil)

	if FixtureName(a) != FixtureName(b) || strings.Contains(FixtureName(a), "SECRET") {
		t.Fatalf("names differ or leak: %s / %s", FixtureName(a), FixtureName(b))
	}

	if want := "api.example.com_v1_skus__b=2_pageSize=5.json"; FixtureName(a) != want {
		t.Fatalf("got %s; want %s", FixtureName(a), want)
	}
}

func TestFixtureNameBoundsLength(t *testing.T) {
	long := "https://api.example.com/v1/prices?filter=" + strings.Repeat("x", 300)
	a, _ := http.NewRequest(http.MethodGet, long, nil)
	b, _ := http.NewRequest(http.MethodGet, long+"y", nil)

	if len(FixtureName(a)) > maxFixtureName+len(".json") || FixtureName(a) == FixtureName(b) || !strings.HasPrefix(FixtureName(a), "api.example.com_v1_prices__filter=xxx") {
		t.Fatalf("names: %s / %s", FixtureName(a), FixtureName(b))
	}
}

func TestRecordThenReplay(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			_, _ = w.Write([]byte(`"` + strings.Repeat("x", MaxFixtureBytes) + `"`))
		case "/missing":
			http.NotFound(w, r)
		default:
			_, _ = w.Write([]byte(`{"n": 1}`))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	recorder := &RecordTransport{Dir: dir, Base: http.DefaultTransport}
	rec := NewHTTPClient(WithTransport(recorder), WithBackoff(time.Millisecond), WithRateLimit(1000))

	var v map[string]int

	if err := rec.GetJSON(context.Background(), srv.URL+"/ok?page=1", nil, &v); err != nil || v["n"] != 1 {
		t.Fatalf("record: %v %v", v, err)
	}

	if err := rec.GetJSON(context.Background(), srv.URL+"/big", nil, &v); err == nil || recorder.Err == nil || !strings.Contains(recorder.Err.Error(), "trim it below") {
		t.Fatalf("a fixture over 1 MB was recorded or its cause lost: %v / %v", err, recorder.Err)
	}

	if err := rec.GetJSON(context.Background(), srv.URL+"/missing", nil, &v); err == nil {
		t.Fatal("404 succeeded")
	}

	files, _ := os.ReadDir(dir)

	if len(files) != 1 {
		t.Fatalf("recorded %d files; want only the successful one", len(files))
	}

	srv.Close()

	// Replay finds the fixture in the second directory and never touches the (closed) server.
	replay := NewHTTPClient(WithTransport(&ReplayTransport{Dirs: []string{t.TempDir(), dir}}), WithRateLimit(1000))
	v = nil

	if err := replay.GetJSON(context.Background(), srv.URL+"/ok?page=1", nil, &v); err != nil || v["n"] != 1 {
		t.Fatalf("replay: %v %v", v, err)
	}

	if err := replay.GetJSON(context.Background(), srv.URL+"/ok?page=2", nil, &v); err == nil || err.Error() != "http_status 404" {
		t.Fatalf("missing fixture: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, files[0].Name())); err != nil {
		t.Fatal(err)
	}
}
