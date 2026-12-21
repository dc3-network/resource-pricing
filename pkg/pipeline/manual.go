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

package pipeline

import (
	"context"
	"path/filepath"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
)

// manual serves a hand-curated file from manual/<source id>.json, changed only by pull request.
type manual struct {
	src collector.Source
	dir string
}

func (m *manual) ID() string                 { return m.src.ID }
func (m *manual) Kind() model.FileKind       { return m.src.FileKind() }
func (m *manual) Provider() string           { return m.src.Provider }
func (m *manual) Cadence() collector.Cadence { return m.src.Cadence }
func (m *manual) RequiredEnv() []string      { return nil }

func (m *manual) Collect(_ context.Context) (*collector.Result, error) {
	rel := m.src.ID + ".json"

	if m.Kind() == model.FileKind_FILE_KIND_FX {
		f := &model.FxRateFile{}

		if ok, lErr := store.Load(filepath.Clean(m.dir), rel, f); !ok || lErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		return &collector.Result{Rates: f}, nil
	}

	if m.Kind() == model.FileKind_FILE_KIND_HARDWARE {
		f := &model.HardwarePriceFile{}

		if ok, lErr := store.Load(filepath.Clean(m.dir), rel, f); !ok || lErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		return &collector.Result{Prices: f.GetPrices()}, nil
	}

	f := &model.CloudOfferFile{}

	if ok, lErr := store.Load(filepath.Clean(m.dir), rel, f); !ok || lErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	return &collector.Result{Offers: f.GetOffers()}, nil
}
