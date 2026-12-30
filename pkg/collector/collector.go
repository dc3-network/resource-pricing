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

// Package collector defines the collector contract, the collector registry and the shared HTTP client.
package collector

import (
	"context"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/smoxy-io/goSDK/util/errors"
)

// Cadence is how often a source is collected.
type Cadence string

const (
	Daily  Cadence = "daily"
	Hourly Cadence = "hourly"
)

// Error classes published in status.json. They never carry URLs, headers or upstream bodies.
const (
	ClassNetwork  = "network_error"
	ClassHTTP     = "http_status"
	ClassDecode   = "decode_error"
	ClassParse    = "parse_error"
	ClassTimeout  = "timeout"
	ClassInternal = "internal_error"
	// ClassFormat marks an upstream whose format no longer parses as expected, caught by a collector's sanity checks.
	ClassFormat = "format_changed"
)

// Result holds the normalized records of one collection. Exactly one field is used, matching the collector's Kind.
type Result struct {
	Offers []*model.CloudOffer
	Prices []*model.HardwarePrice
	// Rates is an FX reference file; the pipeline sets its publisher and sorts its rates.
	Rates *model.FxRateFile
	// Retain names regions a cloud provider still runs but no longer prices, such as regions it is closing: the pipeline
	// republishes the source's previous offers there, marked stale, rather than removing them.
	Retain []string
}

// Collector collects one source.
type Collector interface {
	// ID is the source registry id (sources/sources.yaml).
	ID() string
	// Kind is the kind of file the source writes.
	Kind() model.FileKind
	// Provider is the provider (cloud), vendor (hardware) or publisher (fx) whose file the source writes.
	Provider() string
	Cadence() Cadence
	// RequiredEnv lists environment variables that must be set for Collect to run.
	RequiredEnv() []string
	// Collect fetches and normalizes the source's records.
	Collect(ctx context.Context) (*Result, error)
}

// Factory builds a collector that makes its requests through client.
type Factory func(client *HTTPClient) Collector

// Error is a classified collection failure that is safe to publish.
type Error struct {
	Class      string
	Status     int
	retryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return e.Class
	}

	return e.Class + " " + strconv.Itoa(e.Status)
}

// Fail returns a classified error.
func Fail(class string) *Error {
	return &Error{Class: class}
}

var (
	ErrDuplicate = errors.New("collector %q registered twice")

	registryMu sync.Mutex
	registry   = map[string]Factory{}
)

// Register adds a collector factory under id. It panics on a duplicate id, which is a programming error.
func Register(id string, f Factory) {
	registryMu.Lock()
	defer registryMu.Unlock()

	if _, ok := registry[id]; ok {
		panic(ErrDuplicate.WithVars(id))
	}

	registry[id] = f
}

// Build instantiates every registered collector, keyed by id.
func Build(client *HTTPClient) map[string]Collector {
	registryMu.Lock()
	defer registryMu.Unlock()

	out := make(map[string]Collector, len(registry))

	for id, f := range registry {
		out[id] = f(client)
	}

	return out
}

// IDs returns the registered collector ids, sorted.
func IDs() []string {
	registryMu.Lock()
	defer registryMu.Unlock()

	ids := make([]string, 0, len(registry))

	for id := range registry {
		ids = append(ids, id)
	}

	slices.Sort(ids)

	return ids
}

// MissingEnv returns the required environment variables of c that are unset.
func MissingEnv(c Collector) []string {
	var missing []string

	for _, name := range c.RequiredEnv() {
		if os.Getenv(name) == "" {
			missing = append(missing, name)
		}
	}

	return missing
}
