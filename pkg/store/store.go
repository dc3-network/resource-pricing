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

// Package store marshals dc3.pricing.v1 messages to canonical JSON and reads and writes the data tree.
package store

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/smoxy-io/goSDK/util/errors"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Version is the published contract version; it matches the proto package version and the URL prefix.
const Version = "v1"

const (
	filePerm = 0o644
	dirPerm  = 0o755
)

var (
	ErrMarshal      = errors.New("marshal %s: %s")
	ErrUnmarshal    = errors.New("unmarshal %s: %s")
	ErrCanonicalize = errors.New("canonicalize: %s")
	ErrTrailingData = errors.New("canonicalize: trailing data after JSON value")
	ErrIO           = errors.New("%s %s: %s")

	marshalOptions   = protojson.MarshalOptions{UseProtoNames: true}
	unmarshalOptions = protojson.UnmarshalOptions{}
)

// Marshal encodes m with protojson (proto field names, unpopulated fields omitted, enums as names) and canonicalizes the result.
func Marshal(m proto.Message) ([]byte, error) {
	b, mErr := marshalOptions.Marshal(m)

	if mErr != nil {
		return nil, ErrMarshal.WithVars(m.ProtoReflect().Descriptor().FullName(), mErr.Error())
	}

	return Canonicalize(b)
}

// Unmarshal decodes protojson data into m, rejecting unknown fields.
func Unmarshal(b []byte, m proto.Message) error {
	if err := unmarshalOptions.Unmarshal(b, m); err != nil {
		return ErrUnmarshal.WithVars(m.ProtoReflect().Descriptor().FullName(), err.Error())
	}

	return nil
}

// Canonicalize re-encodes one JSON value with object keys sorted, number literals preserved verbatim,
// no HTML escaping, two-space indentation and a trailing newline. protojson output is deliberately
// unstable in its whitespace, so every published file passes through here.
func Canonicalize(b []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()

	var v any

	if err := dec.Decode(&v); err != nil {
		return nil, ErrCanonicalize.WithVars(err.Error())
	}

	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, ErrTrailingData
	}

	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")

	if err := enc.Encode(v); err != nil {
		return nil, ErrCanonicalize.WithVars(err.Error())
	}

	return buf.Bytes(), nil
}

// CloudPath is the data-tree path of the file holding a provider's offers in one region.
func CloudPath(provider string, region string) string {
	return path.Join(Version, "cloud", provider, region+".json")
}

// CloudPaths lists the region files of provider under root, sorted.
func CloudPaths(root string, provider string) ([]string, error) {
	dir := path.Join(Version, "cloud", provider)
	entries, rErr := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))

	if os.IsNotExist(rErr) {
		return nil, nil
	}

	if rErr != nil {
		return nil, ErrIO.WithVars("read", dir, rErr.Error())
	}

	var rels []string

	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && strings.HasSuffix(e.Name(), ".json") {
			rels = append(rels, path.Join(dir, e.Name()))
		}
	}

	return rels, nil
}

// Owner returns the owner of a data file path relative to /v1/: cloud/<provider> for a cloud file, hardware/<vendor> for a
// vendor file, fx/<publisher> for an FX file, "" for any other file (a changes file). A source owns the files of its kind and
// provider.
func Owner(rel string) string {
	parts := strings.Split(rel, "/")

	switch {
	case len(parts) >= 2 && parts[0] == "cloud":
		return path.Join(parts[0], parts[1])
	case len(parts) == 2 && singleFileKind(parts[0]):
		return path.Join(parts[0], strings.TrimSuffix(parts[1], ".json"))
	}

	return ""
}

// singleFileKind reports whether kind, a directory under /v1/, holds one file per owner (hardware, fx) rather than a directory
// per owner (cloud).
func singleFileKind(kind string) bool {
	return kind == "hardware" || kind == "fx"
}

// Owners lists the owners (see Owner) with files in the data tree under root: one per cloud provider directory and per
// vendor and publisher file.
func Owners(root string) ([]string, error) {
	var owners []string

	for _, kind := range []string{"cloud", "hardware", "fx"} {
		dir := path.Join(Version, kind)
		entries, rErr := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))

		if os.IsNotExist(rErr) {
			continue
		}

		if rErr != nil {
			return nil, ErrIO.WithVars("read", dir, rErr.Error())
		}

		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") || (singleFileKind(kind) && (e.IsDir() || !strings.HasSuffix(e.Name(), ".json"))) {
				continue
			}

			owners = append(owners, Owner(path.Join(kind, e.Name())))
		}
	}

	return owners, nil
}

// RemoveOwner removes every file of owner (see Owner) from the data tree under root.
func RemoveOwner(root string, owner string) error {
	if kind, _, _ := strings.Cut(owner, "/"); singleFileKind(kind) {
		return Remove(root, path.Join(Version, owner+".json"))
	}

	rel := path.Join(Version, owner)

	if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		return ErrIO.WithVars("remove", rel, err.Error())
	}

	return nil
}

// HardwarePath is the data-tree path of a vendor file.
func HardwarePath(vendor string) string {
	return path.Join(Version, "hardware", vendor+".json")
}

// FxPath is the data-tree path of a publisher's FX reference file.
func FxPath(publisher string) string {
	return path.Join(Version, "fx", publisher+".json")
}

// ChangesPath is the data-tree path of the change file for the UTC day of t.
func ChangesPath(t time.Time) string {
	d := t.UTC()

	return path.Join(Version, "changes", d.Format("2006"), d.Format(time.DateOnly)+".json")
}

// Load reads root/rel into m. It reports false, without error, when the file does not exist.
func Load(root string, rel string, m proto.Message) (bool, error) {
	b, rErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))

	if os.IsNotExist(rErr) {
		return false, nil
	}

	if rErr != nil {
		return false, ErrIO.WithVars("read", rel, rErr.Error())
	}

	return true, Unmarshal(b, m)
}

// Write marshals m canonically and writes it to root/rel. It returns the written bytes.
func Write(root string, rel string, m proto.Message) ([]byte, error) {
	b, mErr := Marshal(m)

	if mErr != nil {
		return nil, mErr
	}

	return b, WriteBytes(root, rel, b)
}

// WriteBytes atomically writes b to root/rel, leaving the file untouched when its content is already b.
func WriteBytes(root string, rel string, b []byte) error {
	target := filepath.Join(root, filepath.FromSlash(rel))

	if current, rErr := os.ReadFile(target); rErr == nil && bytes.Equal(current, b) {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(target), dirPerm); err != nil {
		return ErrIO.WithVars("mkdir", rel, err.Error())
	}

	tmp, cErr := os.CreateTemp(filepath.Dir(target), ".tmp-*")

	if cErr != nil {
		return ErrIO.WithVars("create", rel, cErr.Error())
	}

	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(b); err != nil {
		tmp.Close()

		return ErrIO.WithVars("write", rel, err.Error())
	}

	if err := tmp.Close(); err != nil {
		return ErrIO.WithVars("close", rel, err.Error())
	}

	if err := os.Chmod(tmp.Name(), filePerm); err != nil {
		return ErrIO.WithVars("chmod", rel, err.Error())
	}

	if err := os.Rename(tmp.Name(), target); err != nil {
		return ErrIO.WithVars("rename", rel, err.Error())
	}

	return nil
}

// Remove deletes root/rel, and its directory when that leaves it empty.
func Remove(root string, rel string) error {
	target := filepath.Join(root, filepath.FromSlash(rel))

	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return ErrIO.WithVars("remove", rel, err.Error())
	}

	// Removing a directory that still holds files fails, and is meant to.
	_ = os.Remove(filepath.Dir(target))

	return nil
}

// MessageFor returns an empty message of the type stored at rel (a path relative to /v1/), or nil for an unknown path.
func MessageFor(rel string) (proto.Message, model.FileKind) {
	switch {
	case strings.HasPrefix(rel, "cloud/"):
		return &model.CloudOfferFile{}, model.FileKind_FILE_KIND_CLOUD
	case strings.HasPrefix(rel, "hardware/"):
		return &model.HardwarePriceFile{}, model.FileKind_FILE_KIND_HARDWARE
	case strings.HasPrefix(rel, "fx/"):
		return &model.FxRateFile{}, model.FileKind_FILE_KIND_FX
	case strings.HasPrefix(rel, "changes/"):
		return &model.ChangeSet{}, model.FileKind_FILE_KIND_CHANGES
	}

	return nil, model.FileKind_FILE_KIND_UNSPECIFIED
}

// WalkData calls fn for every JSON data file under root/v1 with its path relative to /v1/.
func WalkData(root string, fn func(rel string, b []byte) error) error {
	base := filepath.Join(root, Version)

	wErr := filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() || strings.HasPrefix(d.Name(), ".") || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}

		b, rErr := os.ReadFile(p)

		if rErr != nil {
			return rErr
		}

		return fn(filepath.ToSlash(strings.TrimPrefix(p, base+string(filepath.Separator))), b)
	})

	if wErr != nil && !os.IsNotExist(wErr) {
		return wErr
	}

	return nil
}
