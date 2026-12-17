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

// Package heartbeat keeps one GitHub issue in step with collector health: it opens the issue when a source is STALE or
// FAILED, a collect job failed or a collect workflow was disabled for inactivity, comments when those problems change, and
// closes it once they are gone.
package heartbeat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/dc3-network/resource-pricing/pkg/validate"
	"github.com/smoxy-io/goSDK/util/errors"
)

// IssueTitle identifies heartbeat issues; an open issue with this title is not duplicated.
const IssueTitle = "Heartbeat: collector health needs attention"

// DefaultAPIBase is the GitHub REST API root.
const DefaultAPIBase = "https://api.github.com"

// jobPrefix starts every job problem, so a check without job results can carry the last reported ones forward.
const jobPrefix = "job `"

var (
	ErrStatus = errors.New("read status.json: %s")
	ErrGitHub = errors.New("github api %s %s: %s")

	// marker holds the sorted problems an issue or comment reported, as a JSON list. json.Marshal escapes '>', so a problem
	// can never end the HTML comment.
	marker  = regexp.MustCompile(`<!-- heartbeat-problems: (.*?) -->`)
	nextRel = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)
)

// Config is one heartbeat check.
type Config struct {
	// StatusURL is the published status.json: read when StatusFile is empty, and linked from the issue.
	StatusURL string
	// StatusFile is a local status.json, such as the one the checked run just wrote; it wins over StatusURL.
	StatusFile string
	Repo       string
	Token      string
	Workflows  []string
	// Jobs are the checked run's job results; empty for a standalone check.
	Jobs []Job
	// RunURL links the checked run.
	RunURL string
	// APIBase defaults to DefaultAPIBase.
	APIBase string
	Log     *slog.Logger
}

// Job is one workflow job's result: success, failure, cancelled or skipped.
type Job struct {
	Name   string
	Result string
}

type workflow struct {
	Path  string `json:"path"`
	State string `json:"state"`
}

type issue struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	PullRequest any    `json:"pull_request"`
}

type comment struct {
	Body string `json:"body"`
}

type checker struct {
	cfg    Config
	client *http.Client
}

// Check gathers problems and opens, comments on or closes the heartbeat issue to match them. Identical problems on
// consecutive checks touch nothing.
func Check(ctx context.Context, cfg Config) error {
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
	}

	c := &checker{cfg: cfg, client: &http.Client{Timeout: 30 * time.Second}}
	problems := jobProblems(cfg.Jobs)
	sources, sErr := c.sourceProblems(ctx)

	if sErr != nil {
		sources = append(sources, "status.json could not be read: "+sErr.Error())
	}

	problems = append(problems, sources...)
	flows, fErr := c.workflowProblems(ctx)

	if fErr != nil {
		return fErr
	}

	problems = append(problems, flows...)
	open, oErr := c.openIssue(ctx)

	if oErr != nil {
		return oErr
	}

	if open == nil && len(problems) == 0 {
		cfg.Log.Info("heartbeat ok")

		return nil
	}

	if open == nil {
		cfg.Log.Info("opening heartbeat issue", "problems", len(problems))

		return c.send(ctx, http.MethodPost, "/repos/"+cfg.Repo+"/issues", map[string]string{"title": IssueTitle, "body": c.report("The heartbeat found:", problems)})
	}

	last, lErr := c.lastReported(ctx, open)

	if lErr != nil {
		return lErr
	}

	// A standalone check cannot see job results, so the last reported job problems stand until a collect run reports.
	if len(cfg.Jobs) == 0 {
		problems = append(problems, slices.DeleteFunc(slices.Clone(last), func(p string) bool { return !strings.HasPrefix(p, jobPrefix) })...)
	}

	issuePath := "/repos/" + cfg.Repo + "/issues/" + strconv.Itoa(open.Number)

	if len(problems) == 0 {
		cfg.Log.Info("closing heartbeat issue", "issue", open.Number)

		if err := c.send(ctx, http.MethodPost, issuePath+"/comments", map[string]string{"body": c.report("All sources are healthy and no collect job failed; closing.", nil)}); err != nil {
			return err
		}

		return c.send(ctx, http.MethodPatch, issuePath, map[string]string{"state": "closed", "state_reason": "completed"})
	}

	if slices.Equal(slices.Sorted(slices.Values(problems)), last) {
		cfg.Log.Info("heartbeat problems unchanged", "issue", open.Number, "problems", len(problems))

		return nil
	}

	cfg.Log.Info("heartbeat problems changed", "issue", open.Number, "problems", len(problems))

	return c.send(ctx, http.MethodPost, issuePath+"/comments", map[string]string{"body": c.report("The problems changed. The heartbeat now finds:", problems)})
}

// report is an issue or comment body: a heading, the problems, the links and the marker.
func (c *checker) report(heading string, problems []string) string {
	b := &strings.Builder{}
	b.WriteString(heading + "\n\n")

	for _, p := range problems {
		b.WriteString("- " + p + "\n")
	}

	if len(problems) > 0 {
		b.WriteString("\n")
	}

	if c.cfg.RunURL != "" {
		b.WriteString("Run: " + c.cfg.RunURL + "\n")
	}

	sorted, _ := json.Marshal(append([]string{}, slices.Sorted(slices.Values(problems))...))
	b.WriteString("Status: " + c.cfg.StatusURL + "\n\n<!-- heartbeat-problems: " + string(sorted) + " -->\n")

	return b.String()
}

func jobProblems(jobs []Job) []string {
	var problems []string

	for _, j := range jobs {
		if j.Result != "" && j.Result != "success" && j.Result != "skipped" {
			problems = append(problems, jobPrefix+j.Name+"` finished with result `"+j.Result+"`; see the run.")
		}
	}

	return problems
}

func (c *checker) sourceProblems(ctx context.Context) ([]string, error) {
	b, rErr := c.readStatus(ctx)

	if rErr != nil {
		return nil, rErr
	}

	status := &model.Status{}

	if err := store.Unmarshal(b, status); err != nil {
		return nil, ErrStatus.WithVars(err.Error())
	}

	var problems []string

	for _, s := range status.GetSources() {
		if s.GetState() != model.SourceState_SOURCE_STATE_STALE && s.GetState() != model.SourceState_SOURCE_STATE_FAILED {
			continue
		}

		p := "source `" + s.GetId() + "` is " + strings.TrimPrefix(s.GetState().String(), "SOURCE_STATE_") + " (" + s.GetMessage() + ")"

		if s.GetState() == model.SourceState_SOURCE_STATE_FAILED && strings.HasPrefix(s.GetMessage(), "guard "+validate.ClassCountDrop) {
			p += ". If the drop is expected (e.g. a retired region), run collect-daily with accept_drop=" + s.GetId() + "."
		}

		problems = append(problems, p)
	}

	return problems, nil
}

// readStatus reads StatusFile when set, else StatusURL.
func (c *checker) readStatus(ctx context.Context) ([]byte, error) {
	if c.cfg.StatusFile != "" {
		b, fErr := os.ReadFile(c.cfg.StatusFile)

		if fErr != nil {
			return nil, ErrStatus.WithVars(fErr.Error())
		}

		return b, nil
	}

	req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.StatusURL, nil)

	if rErr != nil {
		return nil, ErrStatus.WithVars(rErr.Error())
	}

	resp, dErr := c.client.Do(req)

	if dErr != nil {
		return nil, ErrStatus.WithVars("request failed")
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, ErrStatus.WithVars(resp.Status)
	}

	b, bErr := io.ReadAll(resp.Body)

	if bErr != nil {
		return nil, ErrStatus.WithVars(bErr.Error())
	}

	return b, nil
}

func (c *checker) workflowProblems(ctx context.Context) ([]string, error) {
	var flows struct {
		Workflows []workflow `json:"workflows"`
	}

	if _, err := c.do(ctx, http.MethodGet, c.cfg.APIBase+"/repos/"+c.cfg.Repo+"/actions/workflows?per_page=100", nil, &flows); err != nil {
		return nil, err
	}

	var problems []string

	for _, w := range flows.Workflows {
		if slices.Contains(c.cfg.Workflows, w.Path) && w.State == "disabled_inactivity" {
			problems = append(problems, "workflow `"+w.Path+"` is disabled for inactivity; re-enable it under Actions.")
		}
	}

	return problems, nil
}

// openIssue is the open heartbeat issue, or nil.
func (c *checker) openIssue(ctx context.Context) (*issue, error) {
	issues, iErr := list[issue](ctx, c, "/repos/"+c.cfg.Repo+"/issues?state=open&per_page=100")

	if iErr != nil {
		return nil, iErr
	}

	for _, i := range issues {
		if i.PullRequest == nil && i.Title == IssueTitle {
			return &i, nil
		}
	}

	return nil, nil
}

// lastReported is the sorted problem list in the issue's latest marker, from its body or comments; nil when there is none.
func (c *checker) lastReported(ctx context.Context, open *issue) ([]string, error) {
	comments, cErr := list[comment](ctx, c, "/repos/"+c.cfg.Repo+"/issues/"+strconv.Itoa(open.Number)+"/comments?per_page=100")

	if cErr != nil {
		return nil, cErr
	}

	texts := []string{open.Body}

	for _, cm := range comments {
		texts = append(texts, cm.Body)
	}

	var last []string

	for _, text := range texts {
		m := marker.FindAllStringSubmatch(text, -1)

		if len(m) == 0 {
			continue
		}

		var reported []string

		if err := json.Unmarshal([]byte(m[len(m)-1][1]), &reported); err != nil {
			continue
		}

		last = slices.Sorted(slices.Values(reported))
	}

	return last, nil
}

// list reads every page of a GitHub list endpoint, following Link rel="next" only within the API base.
func list[T any](ctx context.Context, c *checker, path string) ([]T, error) {
	var all []T

	for url := c.cfg.APIBase + path; url != ""; {
		var page []T
		next, lErr := c.do(ctx, http.MethodGet, url, nil, &page)

		if lErr != nil {
			return nil, lErr
		}

		all = append(all, page...)
		url = ""

		if strings.HasPrefix(next, c.cfg.APIBase+"/") {
			url = next
		}
	}

	return all, nil
}

func (c *checker) send(ctx context.Context, method string, path string, in any) error {
	_, sErr := c.do(ctx, method, c.cfg.APIBase+path, in, nil)

	return sErr
}

// do makes one GitHub API request and returns the next page's URL, if any. Errors name the path, never the token.
func (c *checker) do(ctx context.Context, method string, url string, in any, out any) (string, error) {
	path := strings.TrimPrefix(url, c.cfg.APIBase)
	var body io.Reader

	if in != nil {
		b, mErr := json.Marshal(in)

		if mErr != nil {
			return "", ErrGitHub.WithVars(method, path, mErr.Error())
		}

		body = bytes.NewReader(b)
	}

	req, rErr := http.NewRequestWithContext(ctx, method, url, body)

	if rErr != nil {
		return "", ErrGitHub.WithVars(method, path, rErr.Error())
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, dErr := c.client.Do(req)

	if dErr != nil {
		return "", ErrGitHub.WithVars(method, path, "request failed")
	}

	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", ErrGitHub.WithVars(method, path, resp.Status)
	}

	next := ""

	if m := nextRel.FindStringSubmatch(resp.Header.Get("Link")); m != nil {
		next = m[1]
	}

	if out == nil {
		return next, nil
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return "", ErrGitHub.WithVars(method, path, err.Error())
	}

	return next, nil
}
