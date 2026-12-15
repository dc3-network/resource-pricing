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

// Package heartbeat opens a GitHub issue when a source is STALE or FAILED, or a collect workflow was disabled for inactivity.
package heartbeat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"github.com/smoxy-io/goSDK/util/errors"
)

// IssueTitle identifies heartbeat issues; an open issue with this title is not duplicated.
const IssueTitle = "Heartbeat: collector health needs attention"

// DefaultAPIBase is the GitHub REST API root.
const DefaultAPIBase = "https://api.github.com"

var (
	ErrStatus = errors.New("fetch status.json: %s")
	ErrGitHub = errors.New("github api %s %s: %s")
)

// Config is one heartbeat check.
type Config struct {
	StatusURL string
	Repo      string
	Token     string
	Workflows []string
	// APIBase defaults to DefaultAPIBase.
	APIBase string
	Log     *slog.Logger
}

type workflow struct {
	Path  string `json:"path"`
	State string `json:"state"`
}

type issue struct {
	Title       string `json:"title"`
	PullRequest any    `json:"pull_request"`
}

// Check gathers problems and opens an issue when there are any.
func Check(ctx context.Context, cfg Config) error {
	client := &http.Client{Timeout: 30 * time.Second}

	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
	}

	problems, pErr := sourceProblems(ctx, client, cfg.StatusURL)

	if pErr != nil {
		problems = append(problems, "status.json could not be read: "+pErr.Error())
	}

	var flows struct {
		Workflows []workflow `json:"workflows"`
	}

	if err := github(ctx, client, cfg, http.MethodGet, "/repos/"+cfg.Repo+"/actions/workflows?per_page=100", nil, &flows); err != nil {
		return err
	}

	for _, w := range flows.Workflows {
		if slices.Contains(cfg.Workflows, w.Path) && w.State == "disabled_inactivity" {
			problems = append(problems, "workflow `"+w.Path+"` is disabled for inactivity; re-enable it under Actions.")
		}
	}

	if len(problems) == 0 {
		cfg.Log.Info("heartbeat ok")

		return nil
	}

	var open []issue

	if err := github(ctx, client, cfg, http.MethodGet, "/repos/"+cfg.Repo+"/issues?state=open&per_page=100", nil, &open); err != nil {
		return err
	}

	for _, i := range open {
		if i.PullRequest == nil && i.Title == IssueTitle {
			cfg.Log.Info("heartbeat issue already open", "problems", len(problems))

			return nil
		}
	}

	body := "The weekly heartbeat found:\n\n- " + strings.Join(problems, "\n- ") + "\n\nStatus: " + cfg.StatusURL + "\n"

	return github(ctx, client, cfg, http.MethodPost, "/repos/"+cfg.Repo+"/issues", map[string]string{"title": IssueTitle, "body": body}, nil)
}

func sourceProblems(ctx context.Context, client *http.Client, statusURL string) ([]string, error) {
	req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, statusURL, nil)

	if rErr != nil {
		return nil, ErrStatus.WithVars(rErr.Error())
	}

	resp, dErr := client.Do(req)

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

	status := &model.Status{}

	if err := store.Unmarshal(b, status); err != nil {
		return nil, err
	}

	var problems []string

	for _, s := range status.GetSources() {
		if s.GetState() == model.SourceState_SOURCE_STATE_STALE || s.GetState() == model.SourceState_SOURCE_STATE_FAILED {
			problems = append(problems, "source `"+s.GetId()+"` is "+strings.TrimPrefix(s.GetState().String(), "SOURCE_STATE_")+" ("+s.GetMessage()+")")
		}
	}

	return problems, nil
}

func github(ctx context.Context, client *http.Client, cfg Config, method string, path string, in any, out any) error {
	var body io.Reader

	if in != nil {
		b, mErr := json.Marshal(in)

		if mErr != nil {
			return ErrGitHub.WithVars(method, path, mErr.Error())
		}

		body = bytes.NewReader(b)
	}

	req, rErr := http.NewRequestWithContext(ctx, method, cfg.APIBase+path, body)

	if rErr != nil {
		return ErrGitHub.WithVars(method, path, rErr.Error())
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, dErr := client.Do(req)

	if dErr != nil {
		return ErrGitHub.WithVars(method, path, "request failed")
	}

	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ErrGitHub.WithVars(method, path, resp.Status)
	}

	if out == nil {
		return nil
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return ErrGitHub.WithVars(method, path, err.Error())
	}

	return nil
}
