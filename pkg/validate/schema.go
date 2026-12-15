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

// Package validate checks data files against the generated JSON Schema and the sanity guards that run before a file is overwritten.
package validate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/smoxy-io/goSDK/util/errors"
	"google.golang.org/protobuf/proto"
)

// SchemaSuffix is the file suffix of the generated proto-field-name JSON Schema variant.
const SchemaSuffix = ".schema.json"

// schemaBase is the URL schemas are registered under; the generated $id and $ref values are relative to it.
const schemaBase = "https://schema.invalid/v1/schema/"

var (
	ErrSchemaLoad = errors.New("load schema %s: %s")
	ErrNoSchema   = errors.New("no schema for %s")
)

// Schemas validates JSON documents against the generated schema/ directory.
type Schemas struct {
	compiler *jsonschema.Compiler
	compiled map[string]*jsonschema.Schema
}

// SchemaFile returns the schema file name for message m.
func SchemaFile(m proto.Message) string {
	return string(m.ProtoReflect().Descriptor().FullName()) + SchemaSuffix
}

// LoadSchemas registers every *.schema.json file in dir.
func LoadSchemas(dir string) (*Schemas, error) {
	files, gErr := filepath.Glob(filepath.Join(dir, "*"+SchemaSuffix))

	if gErr != nil || len(files) == 0 {
		return nil, ErrSchemaLoad.WithVars(dir, "no schema files")
	}

	c := jsonschema.NewCompiler()
	c.AssertFormat()

	for _, f := range files {
		b, rErr := os.ReadFile(f)

		if rErr != nil {
			return nil, ErrSchemaLoad.WithVars(f, rErr.Error())
		}

		doc, uErr := jsonschema.UnmarshalJSON(bytes.NewReader(b))

		if uErr != nil {
			return nil, ErrSchemaLoad.WithVars(f, uErr.Error())
		}

		if err := c.AddResource(schemaBase+filepath.Base(f), doc); err != nil {
			return nil, ErrSchemaLoad.WithVars(f, err.Error())
		}
	}

	return &Schemas{compiler: c, compiled: map[string]*jsonschema.Schema{}}, nil
}

// Validate checks the JSON document b against the schema file named schemaFile.
func (s *Schemas) Validate(schemaFile string, b []byte) error {
	sch, ok := s.compiled[schemaFile]

	if !ok {
		compiled, cErr := s.compiler.Compile(schemaBase + schemaFile)

		if cErr != nil {
			return ErrNoSchema.WithVars(schemaFile)
		}

		sch = compiled
		s.compiled[schemaFile] = sch
	}

	doc, uErr := jsonschema.UnmarshalJSON(bytes.NewReader(b))

	if uErr != nil {
		return guard(ClassSchema, uErr.Error())
	}

	if err := sch.Validate(doc); err != nil {
		return guard(ClassSchema, strings.ReplaceAll(err.Error(), schemaBase, ""))
	}

	return nil
}
