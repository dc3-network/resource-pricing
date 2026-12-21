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

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"github.com/dc3-network/resource-pricing/pkg/store"
)

func TestPreviousStatus(t *testing.T) {
	good := `{"sources": [{"id": "linode", "state": "SOURCE_STATE_OK", "records": 3}]}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good":
			_, _ = w.Write([]byte(good))
		case "/broken":
			_, _ = w.Write([]byte(`{"sources": "nope"}`))
		case "/down":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := collector.NewHTTPClient(collector.WithTransport(srv.Client().Transport), collector.WithBackoff(time.Millisecond))
	ctx := context.Background()

	st, gErr := previousStatus(ctx, client, srv.URL+"/good")

	if gErr != nil || len(st.GetSources()) != 1 || st.GetSources()[0].GetRecords() != 3 {
		t.Fatalf("good: %v %v", st, gErr)
	}

	// Only a 404 means there is no history; an unreachable or unreadable status stops the run rather than reset it.
	if st, err := previousStatus(ctx, client, srv.URL+"/missing"); err != nil || len(st.GetSources()) != 0 {
		t.Errorf("/missing: want empty history, got %v %v", st, err)
	}

	for _, path := range []string{"/broken", "/down"} {
		if st, err := previousStatus(ctx, client, srv.URL+path); err == nil {
			t.Errorf("%s: want an error, got %v", path, st)
		}
	}

	if st, err := previousStatus(ctx, client, ""); err != nil || len(st.GetSources()) != 0 {
		t.Errorf("empty: %v %v", st, err)
	}

	dir := t.TempDir()

	if _, err := store.Write(dir, "status.json", &model.Status{Sources: []*model.SourceStatus{{Id: "x"}}}); err != nil {
		t.Fatal(err)
	}

	if st, err := previousStatus(ctx, client, filepath.Join(dir, "status.json")); err != nil || st.GetSources()[0].GetId() != "x" {
		t.Errorf("file: %v %v", st, err)
	}

	_ = os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{"), 0o644)

	if _, err := previousStatus(ctx, client, filepath.Join(dir, "bad.json")); err == nil {
		t.Error("an explicitly given corrupt file was accepted")
	}
}

func TestUsageErrors(t *testing.T) {
	ctx := context.Background()

	for name, args := range map[string][]string{"no command": nil, "unknown command": {"explode"}, "collect without --status-out": {"collect"}, "bad --now": {"site", "--now", "yesterday"}, "bad flag": {"collect", "--nope"}} {
		if err := run(ctx, args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestCollectReplayEndToEnd runs the collect, validate-data and site commands over the recorded fixtures.
func TestCollectReplayEndToEnd(t *testing.T) {
	root := "../.."
	tmp := t.TempDir()
	data, status, out := filepath.Join(tmp, "data"), filepath.Join(tmp, "status.json"), filepath.Join(tmp, "site")
	common := []string{"--schema", root + "/schema", "--license", root + "/licenses/ODbL-1.0.txt"}
	validateData := []string{"validate-data", "--schema", root + "/schema", "--sources", root + "/sources/sources.yaml", "--data", data}
	buildSite := append([]string{"site", "--sources", root + "/sources/sources.yaml", "--data", data, "--status", status, "--out", out, "--now", "2026-12-14T07:20:00Z"}, common...)
	collect := append([]string{"collect", "--sources", root + "/sources/sources.yaml", "--manual", root + "/manual", "--replay", root + "/testdata", "--data", data, "--status-out", status, "--now", "2026-12-14T07:17:00Z"}, common...)

	if err := run(context.Background(), collect); err != nil {
		t.Fatal(err)
	}

	if err := run(context.Background(), append(collect, "--source", "nope")); err == nil {
		t.Fatal("unknown --source accepted")
	}

	if err := run(context.Background(), append(collect, "--accept-drop", "linode, nope")); err == nil {
		t.Fatal("unknown --accept-drop id accepted")
	}

	if err := run(context.Background(), append(collect, "--accept-drop", " linode,,vultr ")); err != nil {
		t.Fatal(err)
	}

	if err := run(context.Background(), validateData); err != nil {
		t.Fatal(err)
	}

	if err := run(context.Background(), buildSite); err != nil {
		t.Fatal(err)
	}

	index := &model.Index{}

	if ok, err := store.Load(out, "v1/index.json", index); !ok || err != nil {
		t.Fatalf("index: %v %v", ok, err)
	}

	// Every registered collector has fixtures, so each publishes at least one region file (cloud), its vendor file (hardware) or
	// its publisher file (fx).
	published := map[string]bool{}

	for _, f := range index.GetFiles() {
		cloud := f.GetKind() == model.FileKind_FILE_KIND_CLOUD && f.GetRegion() != "" && f.GetPath() == "cloud/"+f.GetProvider()+"/"+f.GetRegion()+".json"
		hardware := f.GetKind() == model.FileKind_FILE_KIND_HARDWARE && f.GetRegion() == "" && f.GetPath() == "hardware/"+f.GetProvider()+".json"

		fx := f.GetKind() == model.FileKind_FILE_KIND_FX && f.GetRegion() == "" && f.GetPath() == "fx/"+f.GetProvider()+".json"

		if cloud || hardware || fx {
			published[f.GetKind().String()+"/"+f.GetProvider()] = true
		}
	}

	for id, c := range collector.Build(collector.NewHTTPClient()) {
		if !published[c.Kind().String()+"/"+c.Provider()] {
			t.Errorf("no data files for %s", id)
		}
	}

	// Every manual hardware source publishes its vendor file from manual/, so a file that no longer validates fails here.
	sources, lErr := collector.LoadSources(root + "/sources/sources.yaml")

	if lErr != nil {
		t.Fatal(lErr)
	}

	paths := map[string]bool{}

	for _, f := range index.GetFiles() {
		paths[f.GetPath()] = f.GetRecords() > 0
	}

	for _, s := range sources {
		if s.Method == collector.MethodManual && s.Built() && s.FileKind() == model.FileKind_FILE_KIND_HARDWARE && !paths["hardware/"+s.Provider+".json"] {
			t.Errorf("no hardware file for manual source %s", s.ID)
		}
	}

	// A valid file of a provider no source in the registry publishes is rejected by validate-data and site.
	b, _ := os.ReadFile(filepath.Join(data, "v1", "cloud", "linode", "us-east.json"))
	_ = store.WriteBytes(data, "v1/cloud/gone/us-east.json", b)

	if err := run(context.Background(), validateData); err == nil {
		t.Fatal("validate-data accepted a file no source publishes")
	}

	if err := run(context.Background(), buildSite); err == nil {
		t.Fatal("site published a file no source publishes")
	}

	_ = os.RemoveAll(filepath.Join(data, "v1", "cloud", "gone"))

	// The ECB file carries the recorded reference day's rates; an FX file of a publisher no source publishes is rejected.
	fx := &model.FxRateFile{}

	if ok, err := store.Load(data, "v1/fx/ecb.json", fx); !ok || err != nil || fx.GetBase() != "EUR" || fx.GetDate() == "" || len(fx.GetRates()) < 25 {
		t.Fatalf("fx file: %v %v %v", ok, err, fx)
	}

	b, _ = os.ReadFile(filepath.Join(data, "v1", "fx", "ecb.json"))
	_ = store.WriteBytes(data, "v1/fx/gone.json", b)

	if err := run(context.Background(), validateData); err == nil {
		t.Fatal("validate-data accepted an FX file no source publishes")
	}

	_ = os.Remove(filepath.Join(data, "v1", "fx", "gone.json"))
	_ = store.WriteBytes(data, "v1/cloud/linode/us-east.json", []byte(`{"provider": "linode"}`+"\n"))

	if err := run(context.Background(), validateData); err == nil {
		t.Fatal("validate-data accepted an empty provider file")
	}
}
