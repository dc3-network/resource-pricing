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

package validate

import (
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
	"google.golang.org/protobuf/proto"
)

// DataTree validates every data file under root against its schema and, for cloud, hardware and FX files, the structural guards
// and, unless owners is nil, that a source in the registry publishes it (see Owned). It calls report for each invalid file and
// returns how many there were.
func DataTree(root string, schemas *Schemas, owners map[string]bool, report func(rel string, problem error)) int {
	invalid := 0

	wErr := store.WalkData(root, func(rel string, b []byte) error {
		problem := Owned(rel, owners)

		if problem == nil {
			problem = File(schemas, rel, b)
		}

		if problem != nil {
			invalid++
			report(rel, problem)
		}

		return nil
	})

	if wErr != nil {
		invalid++
		report(root, wErr)
	}

	return invalid
}

// Owned rejects a provider, vendor or publisher file whose owner (store.Owner) is not in owners, the owners of the registry's publishable
// sources (collector.Owners): a source removed from the registry or marked redistribute: no. A nil owners accepts every file.
func Owned(rel string, owners map[string]bool) error {
	if o := store.Owner(rel); owners != nil && o != "" && !owners[o] {
		return guard(ClassUnowned, rel+": no source in the registry publishes "+o)
	}

	return nil
}

// cloudLocation checks that a cloud file sits at cloud/<provider>/<region>.json and holds only that provider and region.
func cloudLocation(rel string, f *model.CloudOfferFile) error {
	parts := strings.Split(strings.TrimSuffix(rel, ".json"), "/")

	if len(parts) != 3 || parts[1] != f.GetProvider() {
		return guard(ClassRecord, rel+": a cloud file must be cloud/<provider>/<region>.json")
	}

	for _, o := range f.GetOffers() {
		if o.GetRegion() != parts[2] {
			return guard(ClassRecord, o.GetId()+": region differs from file "+rel)
		}
	}

	return nil
}

// File validates one data file at rel (relative to /v1/).
func File(schemas *Schemas, rel string, b []byte) error {
	_, dErr := Decode(schemas, rel, b)

	return dErr
}

// Decode validates one data file at rel (relative to /v1/) like File and returns its decoded message.
func Decode(schemas *Schemas, rel string, b []byte) (proto.Message, error) {
	m, _ := store.MessageFor(rel)

	if m == nil {
		return nil, guard(ClassSchema, "unexpected data file "+rel)
	}

	if err := FileSize(rel, len(b)); err != nil {
		return nil, err
	}

	if err := schemas.Validate(SchemaFile(m), b); err != nil {
		return nil, err
	}

	if err := store.Unmarshal(b, m); err != nil {
		return nil, guard(ClassSchema, err.Error())
	}

	switch f := m.(type) {
	case *model.CloudOfferFile:
		if err := cloudLocation(rel, f); err != nil {
			return nil, err
		}

		if err := CloudFile(f); err != nil {
			return nil, err
		}
	case *model.HardwarePriceFile:
		if err := HardwareFile(f); err != nil {
			return nil, err
		}
	case *model.FxRateFile:
		if rel != "fx/"+f.GetPublisher()+".json" {
			return nil, guard(ClassRecord, rel+": an FX file must be fx/<publisher>.json")
		}

		if err := FxFile(f); err != nil {
			return nil, err
		}
	}

	return m, nil
}
