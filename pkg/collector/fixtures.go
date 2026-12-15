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
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smoxy-io/goSDK/util/errors"
)

const (
	// MaxFixtureBytes is the size limit of one recorded fixture.
	MaxFixtureBytes = 1 << 20
	// FixturePages caps the pages recorded per listing, so large paginated sources stay small in testdata; replay applies the same cap.
	FixturePages = 5
	// maxFixtureName bounds a fixture name without its extension, well under the common 255-byte file name limit.
	maxFixtureName = 160
)

var (
	ErrFixtureTooLarge = errors.New("fixture %s is %d bytes; trim it below %d")
	ErrFixtureWrite    = errors.New("write fixture %s: %s")
	ErrFixtureTrim     = errors.New("trim fixture %s: %s")

	unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._=-]+`)

	// credentialParams are query parameters that never become part of a fixture name.
	credentialParams = []string{"access_token", "api_key", "apikey", "key", "token"}
)

// FixtureName maps a request to a fixture file name built from host, path and query. Credential parameters are dropped.
func FixtureName(req *http.Request) string {
	q := req.URL.Query()

	for name := range q {
		if slices.Contains(credentialParams, strings.ToLower(name)) {
			q.Del(name)
		}
	}

	name := req.URL.Host + req.URL.EscapedPath()

	if enc := q.Encode(); enc != "" {
		name += "__" + enc
	}

	name = strings.Trim(unsafeChars.ReplaceAllString(name, "_"), "_")

	// A long query (an OData filter) would exceed the file name limit: keep a readable prefix and a hash of the whole name.
	if len(name) > maxFixtureName {
		sum := sha256.Sum256([]byte(name))
		name = name[:maxFixtureName-17] + "_" + hex.EncodeToString(sum[:8])
	}

	return name + ".json"
}

// ReplayTransport serves responses from recorded fixtures in Dirs and never touches the network. A missing fixture is a 404.
type ReplayTransport struct {
	Dirs []string
}

func (t *ReplayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	b, status := []byte(nil), http.StatusNotFound

	for _, dir := range t.Dirs {
		if found, rErr := os.ReadFile(filepath.Join(dir, FixtureName(req))); rErr == nil {
			b, status = found, http.StatusOK

			break
		}
	}

	header := http.Header{"Content-Type": []string{"application/json"}}

	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: req}, nil
}

// NewReplayClient returns a client that serves every request from the fixtures in dirs, without delays or rate limits.
func NewReplayClient(dirs ...string) *HTTPClient {
	return NewHTTPClient(WithTransport(&ReplayTransport{Dirs: dirs}), WithBackoff(time.Millisecond), WithRateLimit(1000), WithMaxPages(FixturePages))
}

// NewRecordClient returns a client that records each successful response into rec.Dir.
func NewRecordClient(rec *RecordTransport) *HTTPClient {
	return NewHTTPClient(WithTransport(rec), WithMaxPages(FixturePages))
}

// Trimmer is implemented by a collector whose raw responses are too large for fixtures. TrimFixture returns the part of a
// response body the collector reads; the trimmed body is both recorded and handed to the collector, so recording exercises it.
type Trimmer interface {
	TrimFixture(req *http.Request, body []byte) ([]byte, error)
}

// RecordTransport performs real requests and saves each successful response body as a fixture, trimmed by Trim when set.
// The HTTP client reports transport failures only as network_error, so the cause of a failed recording is kept in Err.
type RecordTransport struct {
	Dir  string
	Base http.RoundTripper
	Trim func(req *http.Request, body []byte) ([]byte, error)
	Err  error
}

func (t *RecordTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, dErr := t.Base.RoundTrip(req)

	if dErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, dErr
	}

	b, rErr := io.ReadAll(resp.Body)
	resp.Body.Close()

	if rErr != nil {
		return nil, rErr
	}

	name := FixtureName(req)

	if t.Trim != nil {
		trimmed, tErr := t.Trim(req, b)

		if tErr != nil {
			t.Err = ErrFixtureTrim.WithVars(name, tErr.Error())

			return nil, t.Err
		}

		b = trimmed
	}

	if len(b) > MaxFixtureBytes {
		t.Err = ErrFixtureTooLarge.WithVars(name, len(b), MaxFixtureBytes)

		return nil, t.Err
	}

	if err := os.MkdirAll(t.Dir, 0o755); err != nil {
		t.Err = ErrFixtureWrite.WithVars(name, err.Error())

		return nil, t.Err
	}

	if err := os.WriteFile(filepath.Join(t.Dir, name), b, 0o644); err != nil {
		t.Err = ErrFixtureWrite.WithVars(name, err.Error())

		return nil, t.Err
	}

	resp.Body = io.NopCloser(bytes.NewReader(b))

	return resp, nil
}
