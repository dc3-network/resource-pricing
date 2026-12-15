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

package heartbeat

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckOpensOneIssue(t *testing.T) {
	var created []map[string]string
	open := "[]"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"sources":[{"id":"linode","state":"SOURCE_STATE_OK"},{"id":"aws","state":"SOURCE_STATE_STALE","message":"http_status 503"}]}`)
	})
	mux.HandleFunc("GET /repos/o/r/actions/workflows", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"workflows":[{"path":".github/workflows/collect-daily.yml","state":"disabled_inactivity"},{"path":".github/workflows/ci.yml","state":"disabled_inactivity"}]}`)
	})
	mux.HandleFunc("GET /repos/o/r/issues", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, open)
	})
	mux.HandleFunc("POST /repos/o/r/issues", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		created = append(created, in)
		w.WriteHeader(http.StatusCreated)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	cfg := Config{StatusURL: srv.URL + "/v1/status.json", Repo: "o/r", Token: "t", Workflows: []string{".github/workflows/collect-daily.yml"}, APIBase: srv.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	if err := Check(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	if len(created) != 1 || created[0]["title"] != IssueTitle {
		t.Fatalf("created %v", created)
	}

	body := created[0]["body"]

	if !strings.Contains(body, "`aws` is STALE") || !strings.Contains(body, "collect-daily.yml") || strings.Contains(body, "linode") || strings.Contains(body, "ci.yml") {
		t.Fatalf("body: %s", body)
	}

	open = `[{"title":"` + IssueTitle + `"}]`

	if err := Check(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	if len(created) != 1 {
		t.Fatal("a duplicate issue was opened")
	}
}

func TestHealthyOpensNothingAndErrorsSurface(t *testing.T) {
	posted := false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"sources":[{"id":"linode","state":"SOURCE_STATE_OK"},{"id":"aws","state":"SOURCE_STATE_SKIPPED_NO_CREDENTIALS"}]}`)
	})
	mux.HandleFunc("GET /repos/o/r/actions/workflows", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"workflows":[{"path":".github/workflows/collect-daily.yml","state":"active"}]}`)
	})
	mux.HandleFunc("GET /repos/o/r/issues", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "[]")
	})
	mux.HandleFunc("POST /repos/o/r/issues", func(w http.ResponseWriter, _ *http.Request) {
		posted = true
		w.WriteHeader(http.StatusCreated)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := Config{StatusURL: srv.URL + "/v1/status.json", Repo: "o/r", Token: "t", Workflows: []string{".github/workflows/collect-daily.yml"}, APIBase: srv.URL, Log: log}

	if err := Check(context.Background(), cfg); err != nil || posted {
		t.Fatalf("healthy: err %v, touched issues %v", err, posted)
	}

	// An unreadable status.json is itself a problem worth an issue.
	cfg.StatusURL = srv.URL + "/missing.json"

	if err := Check(context.Background(), cfg); err != nil || !posted {
		t.Fatalf("missing status: err %v, issue %v", err, posted)
	}

	// GitHub API failures fail the job instead of passing silently.
	cfg.Repo = "o/other"

	if err := Check(context.Background(), cfg); err == nil {
		t.Fatal("API error swallowed")
	}
}
