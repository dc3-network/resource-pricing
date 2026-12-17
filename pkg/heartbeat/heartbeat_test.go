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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	okStatus    = `{"sources":[{"id":"linode","state":"SOURCE_STATE_OK"},{"id":"aws","state":"SOURCE_STATE_SKIPPED_NO_CREDENTIALS"}]}`
	staleStatus = `{"sources":[{"id":"linode","state":"SOURCE_STATE_OK"},{"id":"aws","state":"SOURCE_STATE_STALE","message":"http_status 503"}]}`
	dropStatus  = `{"sources":[{"id":"linode","state":"SOURCE_STATE_FAILED","message":"guard record_count_drop 2 files"}]}`
)

// fakeGitHub serves status.json and the slice of the GitHub REST API the heartbeat uses, two comments per page.
type fakeGitHub struct {
	mu       sync.Mutex
	status   string
	flows    string
	issues   []map[string]any
	comments map[int][]string
	posts    int
	srv      *httptest.Server
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{status: okStatus, flows: `{"workflows":[{"path":".github/workflows/collect-daily.yml","state":"active"}]}`, comments: map[int][]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status.json", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, _ = io.WriteString(w, f.status)
	})
	mux.HandleFunc("GET /repos/o/r/actions/workflows", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, _ = io.WriteString(w, f.flows)
	})
	mux.HandleFunc("GET /repos/o/r/issues", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var open []map[string]any

		for _, i := range f.issues {
			if i["state"] == "open" {
				open = append(open, i)
			}
		}

		_ = json.NewEncoder(w).Encode(append([]map[string]any{{"number": 99, "title": IssueTitle, "pull_request": map[string]any{}}}, open...))
	})
	mux.HandleFunc("POST /repos/o/r/issues", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		in["number"] = len(f.issues) + 1
		in["state"] = "open"
		f.issues = append(f.issues, in)
		f.posts++
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("GET /repos/o/r/issues/{n}/comments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		n, _ := strconv.Atoi(r.PathValue("n"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		all := f.comments[n]
		start := min(page*2, len(all))
		end := min(start+2, len(all))

		if end < len(all) {
			w.Header().Set("Link", `<`+f.srv.URL+r.URL.Path+`?per_page=100&page=`+strconv.Itoa(page+1)+`>; rel="next", <`+f.srv.URL+`/last>; rel="last"`)
		}

		var out []map[string]string

		for _, b := range all[start:end] {
			out = append(out, map[string]string{"body": b})
		}

		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /repos/o/r/issues/{n}/comments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		n, _ := strconv.Atoi(r.PathValue("n"))
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.comments[n] = append(f.comments[n], in["body"])
		f.posts++
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("PATCH /repos/o/r/issues/{n}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		n, _ := strconv.Atoi(r.PathValue("n"))
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.issues[n-1]["state"] = in["state"]
		f.posts++
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)

	return f
}

func (f *fakeGitHub) config() Config {
	return Config{StatusURL: f.srv.URL + "/v1/status.json", Repo: "o/r", Token: "t", Workflows: []string{".github/workflows/collect-daily.yml"}, APIBase: f.srv.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func (f *fakeGitHub) set(status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
}

func (f *fakeGitHub) snapshot() (int, []map[string]any, map[int][]string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.posts, f.issues, f.comments
}

func check(t *testing.T, cfg Config) {
	t.Helper()

	if err := Check(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestIssueLifecycle(t *testing.T) {
	f := newFakeGitHub(t)
	cfg := f.config()
	cfg.RunURL = "https://github.com/o/r/actions/runs/7"

	// Healthy with no issue: nothing to do.
	check(t, cfg)

	if posts, _, _ := f.snapshot(); posts != 0 {
		t.Fatalf("healthy check wrote %d times", posts)
	}

	// Problems with no issue: open one, with the drop hint, the run and status links and the marker.
	f.set(dropStatus)
	check(t, cfg)
	_, issues, _ := f.snapshot()

	if len(issues) != 1 || issues[0]["title"] != IssueTitle {
		t.Fatalf("issues %v", issues)
	}

	body := issues[0]["body"].(string)

	for _, want := range []string{"The heartbeat found:", "`linode` is FAILED (guard record_count_drop 2 files). If the drop is expected (e.g. a retired region), run collect-daily with accept_drop=linode.", "Run: " + cfg.RunURL, "Status: " + cfg.StatusURL, "<!-- heartbeat-problems: [\"source `linode` is FAILED"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body lacks %q:\n%s", want, body)
		}
	}

	if strings.Contains(body, "weekly") {
		t.Fatalf("body names one schedule:\n%s", body)
	}

	// Identical problems: no new issue, no comment.
	check(t, cfg)

	if posts, _, _ := f.snapshot(); posts != 1 {
		t.Fatalf("identical problems wrote again: %d writes", posts)
	}

	// Changed problems: one comment listing the current ones.
	f.set(staleStatus)
	check(t, cfg)
	posts, issues, comments := f.snapshot()

	if posts != 2 || len(issues) != 1 || len(comments[1]) != 1 || !strings.Contains(comments[1][0], "`aws` is STALE") || strings.Contains(comments[1][0], "linode") {
		t.Fatalf("change: posts %d, issues %d, comments %v", posts, len(issues), comments)
	}

	// The same changed problems again: the latest marker is the comment's, so nothing is written.
	check(t, cfg)

	if posts, _, _ := f.snapshot(); posts != 2 {
		t.Fatalf("unchanged problems wrote again: %d writes", posts)
	}

	// Healthy: comment and close.
	f.set(okStatus)
	check(t, cfg)
	posts, issues, comments = f.snapshot()

	if posts != 4 || issues[0]["state"] != "closed" || !strings.Contains(comments[1][1], "All sources are healthy") {
		t.Fatalf("close: posts %d, issue %v, comments %v", posts, issues[0], comments)
	}

	// Healthy with the issue closed: nothing.
	check(t, cfg)

	if posts, _, _ := f.snapshot(); posts != 4 {
		t.Fatalf("healthy check after close wrote: %d writes", posts)
	}
}

func TestLastReportedReadsEveryCommentPage(t *testing.T) {
	f := newFakeGitHub(t)
	f.set(staleStatus)
	cfg := f.config()
	check(t, cfg)

	// Five comments over three pages; only the last, on page three, carries the current problems.
	_, _, comments := f.snapshot()
	f.mu.Lock()
	stale, _ := json.Marshal([]string{"source `aws` is STALE (http_status 503)"})
	comments[1] = []string{"note", "<!-- heartbeat-problems: [] -->", "note", "note", "<!-- heartbeat-problems: " + string(stale) + " -->"}
	f.mu.Unlock()
	check(t, cfg)

	if posts, _, _ := f.snapshot(); posts != 1 {
		t.Fatalf("the marker on the last page was missed: %d writes", posts)
	}
}

func TestLocalStatusFileWins(t *testing.T) {
	f := newFakeGitHub(t)
	cfg := f.config()
	cfg.StatusFile = filepath.Join(t.TempDir(), "status.json")

	if err := os.WriteFile(cfg.StatusFile, []byte(dropStatus), 0o644); err != nil {
		t.Fatal(err)
	}

	check(t, cfg)
	_, issues, _ := f.snapshot()

	if len(issues) != 1 || !strings.Contains(issues[0]["body"].(string), "`linode` is FAILED") || !strings.Contains(issues[0]["body"].(string), "Status: "+cfg.StatusURL) {
		t.Fatalf("local status ignored: %v", issues)
	}

	// A missing local file is itself a problem; the URL is not read in its place.
	cfg.StatusFile = filepath.Join(t.TempDir(), "missing.json")
	check(t, cfg)
	_, _, comments := f.snapshot()

	if len(comments[1]) != 1 || !strings.Contains(comments[1][0], "status.json could not be read") {
		t.Fatalf("missing local status: %v", comments)
	}
}

func TestJobResults(t *testing.T) {
	f := newFakeGitHub(t)
	cfg := f.config()
	cfg.RunURL = "https://github.com/o/r/actions/runs/8"
	cfg.Jobs = []Job{{Name: "collect", Result: "success"}, {Name: "publish", Result: "failure"}, {Name: "deploy", Result: "skipped"}}
	check(t, cfg)
	_, issues, _ := f.snapshot()

	if len(issues) != 1 {
		t.Fatalf("a failed job opened no issue: %v", issues)
	}

	body := issues[0]["body"].(string)

	if !strings.Contains(body, "job `publish` finished with result `failure`") || strings.Contains(body, "`collect`") || strings.Contains(body, "`deploy`") || !strings.Contains(body, "Run: "+cfg.RunURL) {
		t.Fatalf("body:\n%s", body)
	}

	// A standalone check sees no job results, so it neither closes the issue nor reports a change.
	standalone := f.config()
	check(t, standalone)

	if posts, issues, _ := f.snapshot(); posts != 1 || issues[0]["state"] != "open" {
		t.Fatalf("standalone check dropped the job problem: %d writes, issue %v", posts, issues[0])
	}

	// The next run's jobs succeed: close.
	cfg.Jobs = []Job{{Name: "collect", Result: "success"}, {Name: "publish", Result: "success"}, {Name: "deploy", Result: "success"}}
	check(t, cfg)

	if _, issues, _ := f.snapshot(); issues[0]["state"] != "closed" {
		t.Fatalf("not closed: %v", issues[0])
	}
}

func TestDisabledWorkflowAndErrors(t *testing.T) {
	f := newFakeGitHub(t)
	f.mu.Lock()
	f.flows = `{"workflows":[{"path":".github/workflows/collect-daily.yml","state":"disabled_inactivity"},{"path":".github/workflows/ci.yml","state":"disabled_inactivity"}]}`
	f.mu.Unlock()
	cfg := f.config()
	check(t, cfg)
	_, issues, _ := f.snapshot()

	if len(issues) != 1 || !strings.Contains(issues[0]["body"].(string), "collect-daily.yml") || strings.Contains(issues[0]["body"].(string), "ci.yml") {
		t.Fatalf("issues %v", issues)
	}

	// An unreadable status.json is itself a problem worth reporting.
	cfg.StatusURL = f.srv.URL + "/missing.json"
	check(t, cfg)

	if _, _, comments := f.snapshot(); len(comments[1]) != 1 || !strings.Contains(comments[1][0], "status.json could not be read") {
		t.Fatalf("comments %v", comments)
	}

	// GitHub API failures fail the job instead of passing silently, and never print the token.
	cfg.Repo = "o/other"
	cfg.Token = "secret-token"
	cErr := Check(context.Background(), cfg)

	if cErr == nil || strings.Contains(cErr.Error(), "secret-token") {
		t.Fatalf("API error: %v", cErr)
	}
}
