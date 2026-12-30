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

package aws

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"google.golang.org/protobuf/proto"
)

var paris = location{Name: "EU (Paris)", Code: "eu-west-3", Type: "AWS Region"}

func sample(instance string, price string) row {
	return row{RateCode: "9VM7UK989AFPG8BX.JRTCKXETXF.6YS6EN2CT7", Price: price, Location: paris.Name, InstanceFamily: "General purpose", InstanceType: instance, VCPU: "2", Memory: "8 GiB", Storage: ebsOnly, OperatingSystem: "Linux", PreInstalledSW: "NA", LicenseModel: "No License required"}
}

func TestParseVCPUAndMemory(t *testing.T) {
	for in, want := range map[string]float64{"192": 192, " 2 ": 2, "0": 0, "-4": 0, "2.5": 0, "": 0, "n/a": 0} {
		if got := parseVCPU(in); got != want {
			t.Errorf("parseVCPU(%q) = %v", in, got)
		}
	}

	for in, want := range map[string]float64{"1536 GiB": 1536, "0.5 GiB": 0.5, "15.25 GiB": 15.25, "1,024 GiB": 1024, " 8 GiB ": 8, "8 GB": 0, "8GiB": 0, "GiB": 0, "NA": 0, "": 0} {
		if got := parseMemory(in); got != want {
			t.Errorf("parseMemory(%q) = %v", in, got)
		}
	}
}

func TestOfferFiltersRows(t *testing.T) {
	edit := func(f func(*row)) row {
		r := sample("m5.large", "0.1120000000")
		f(&r)

		return r
	}
	dropped := map[string]row{
		"windows":           edit(func(r *row) { r.OperatingSystem = "Windows" }),
		"pre-installed sql": edit(func(r *row) { r.PreInstalledSW = "SQL Std" }),
		"byol":              edit(func(r *row) { r.LicenseModel = "Bring your own license" }),
		"reserved term":     edit(func(r *row) { r.RateCode = "9VM7UK989AFPG8BX.4NA7Y494T4.6YS6EN2CT7" }),
		"no term":           edit(func(r *row) { r.RateCode = "9VM7UK989AFPG8BX" }),
		"other location":    edit(func(r *row) { r.Location = "EU (Milan)" }),
		"bad type":          edit(func(r *row) { r.InstanceType = "m5 large" }),
		"zero price":        edit(func(r *row) { r.Price = "0.0000000000" }),
		"no vcpu":           edit(func(r *row) { r.VCPU = "" }),
		"bad memory":        edit(func(r *row) { r.Memory = "8 GB" }),
		"undocumented gpu":  edit(func(r *row) { r.InstanceType, r.InstanceFamily = "p3.2xlarge", gpuFamily }),
	}

	for name, r := range dropped {
		if o, oErr := offer(r, paris, nil); o != nil || oErr != nil {
			t.Errorf("%s: kept (%v, %v)", name, o, oErr)
		}
	}

	if _, oErr := offer(edit(func(r *row) { r.Price = "1/2" }), paris, nil); oErr == nil || oErr.Error() != collector.ClassParse {
		t.Errorf("bad amount: %v", oErr)
	}
}

func TestOfferClasses(t *testing.T) {
	accels := map[string]accelerator{"g4dn.metal": {name: "NVIDIA T4 GPU", count: 8, memoryGB: gib(16)}, "f2.6xlarge": {name: "Xilinx Virtex UltraScale+ (VU47P) FPGA", count: 1, memoryGB: gib(80)}}
	cases := []struct {
		instance, family string
		class            model.ResourceClass
	}{
		{"m5.metal", "General purpose", model.ResourceClass_RESOURCE_CLASS_BAREMETAL},
		{"i7i.metal-48xl", "Storage optimized", model.ResourceClass_RESOURCE_CLASS_BAREMETAL},
		{"g4dn.metal", gpuFamily, model.ResourceClass_RESOURCE_CLASS_GPU},
		{"f2.6xlarge", "FPGA Instances", model.ResourceClass_RESOURCE_CLASS_VM},
		{"metal.large", "General purpose", model.ResourceClass_RESOURCE_CLASS_VM},
	}

	for _, c := range cases {
		r := sample(c.instance, "1")
		r.InstanceFamily = c.family
		o, _ := offer(r, paris, accels)

		if o.GetClass() != c.class {
			t.Errorf("%s: class %v", c.instance, o.GetClass())
		}
	}

	r := sample("f2.6xlarge", "1.9850000000")
	r.InstanceFamily = "FPGA Instances"
	o, _ := offer(r, location{Name: paris.Name, Code: "eu-west-3-lz-1", Type: "AWS Local Zone"}, accels)

	if o.GetId() != "aws:eu-west-3-lz-1:f2.6xlarge:on_demand:linux" || o.GetPrice().GetAmount() != "1.985" || o.GetAttrs()["location_type"] != "local_zone" || o.GetAttrs()["accelerator_count"] != "1" || o.GetAttrs()["accelerator"] != "Xilinx Virtex UltraScale+ (VU47P) FPGA" || o.GetAttrs()["accelerator_memory_gib"] != "80" {
		t.Fatalf("got %v", o)
	}

	// an accelerator without stated memory publishes none
	r = sample("inf1.xlarge", "1")
	r.InstanceFamily = "Machine Learning ASIC Instances"
	o, _ = offer(r, paris, map[string]accelerator{"inf1.xlarge": {name: "AWS Inferentia inference accelerator", count: 1}})

	if _, set := o.GetAttrs()["accelerator_memory_gib"]; set || o.GetAttrs()["accelerator_count"] != "1" {
		t.Fatalf("got %v", o)
	}
}

func TestParseStorage(t *testing.T) {
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"EBS only", 0, true},
		{"1 x 1900 NVMe SSD", 1900, true},
		{"12 x 3750 NVMe SSD", 45000, true},
		{"1 x 1875GB", 1875, true},
		{"6 x 3750GB", 22500, true},
		{"2 X 900 GB NVMe SSD", 1800, true},
		{"2x3800 GB NVMe SSD", 7600, true},
		{"1 x 2000 HDD", 2000, true},
		{"8 x 5625 GB NVMe", 45000, true},
		{"900 GB NVMe SSD", 900, true},
		{" 1 x 937 SSD ", 937, true},
		{"", 0, false},
		{"EBS", 0, false},
		{"0 x 900 NVMe SSD", 0, false},
		{"1 x 0 SSD", 0, false},
		{"2 x 900 TB NVMe SSD", 0, false},
		{"2 x 900 GB Optane", 0, false},
	}

	for _, c := range cases {
		if got, ok := parseStorage(c.in); got != c.want || ok != c.ok {
			t.Errorf("parseStorage(%q) = %v, %v", c.in, got, ok)
		}
	}

	r := sample("i4i.large", "1")
	r.Storage = "1 x 468 NVMe SSD"

	if o, _ := offer(r, paris, nil); o.GetResources().GetStorageGb() != 468 {
		t.Errorf("storage: got %v", o)
	}

	// a Storage value that does not parse keeps the offer without storage
	r.Storage = "1 x 468 Optane"

	if o, _ := offer(r, paris, nil); o == nil || o.GetResources().GetStorageGb() != 0 {
		t.Errorf("odd storage: got %v", o)
	}
}

func TestProductGPUs(t *testing.T) {
	cases := []struct {
		instance string
		vcpu     string
		gpu      *model.Gpu
	}{
		{"g7.metal", "192", &model.Gpu{Model: "RTX PRO 4500", Count: 8, VramGb: 32}},
		// a type whose vCPUs no longer match the product page is dropped rather than mislabelled
		{"g7.metal", "96", nil},
		// p2 and g3s come from the Batch table, not productGPUs
		{"p2.16xlarge", "64", nil},
		// a type in neither the guides nor productGPUs is dropped
		{"p9.xlarge", "4", nil},
	}

	for _, c := range cases {
		r := sample(c.instance, "1")
		r.InstanceFamily, r.VCPU = gpuFamily, c.vcpu
		o, oErr := offer(r, paris, map[string]accelerator{})

		if oErr != nil || !proto.Equal(o.GetResources().GetGpu(), c.gpu) || (c.gpu == nil) != (o == nil) {
			t.Errorf("%s: got %v, %v", c.instance, o, oErr)
		}
	}

	// the guides take precedence over productGPUs
	r := sample("g7.metal", "1")
	r.InstanceFamily, r.VCPU = gpuFamily, "192"
	o, _ := offer(r, paris, map[string]accelerator{"g7.metal": {name: "NVIDIA RTX PRO 4500 GPU", count: 8, memoryGB: 31}})

	if o.GetResources().GetGpu().GetVramGb() != 31 {
		t.Errorf("guides: got %v", o)
	}
}

func TestLocationURL(t *testing.T) {
	if got := locationURL("EU (Paris)"); got != planURL+"EU%20%28Paris%29/Linux/index.json" {
		t.Fatalf("got %s", got)
	}

	if got := locationURL("US East (Verizon) - Boston"); got != planURL+"US%20East%20%28Verizon%29%20-%20Boston/Linux/index.json" {
		t.Fatalf("got %s", got)
	}
}

func TestCheckTotals(t *testing.T) {
	cases := []struct {
		offers, types, rows, odd int
		capped, ok               bool
	}{
		{minOffers, minInstanceTypes, minOffers, 0, false, true},
		{minOffers - 1, minInstanceTypes, minOffers - 1, 0, false, false},
		{minOffers, minInstanceTypes - 1, minOffers, 0, false, false},
		// a capped replay reads a few locations
		{10, 5, 10, 0, true, true},
		{94, 5, 100, 0, true, false},
		{95, 5, 100, 0, true, true},
		{minOffers, minInstanceTypes, 2 * minOffers, 0, false, false},
		// a few Storage values that do not parse drop only their storage; more mean the field changed format
		{minOffers, minInstanceTypes, minOffers, minOffers / 100, false, true},
		{minOffers, minInstanceTypes, minOffers, minOffers/100 + 1, false, false},
		{100, 5, 100, 2, true, false},
	}

	for _, c := range cases {
		if err := checkTotals(c.offers, c.types, tally{rows: c.rows, oddStorage: c.odd}, c.capped); (err == nil) != c.ok || (err != nil && err.Error() != collector.ClassFormat) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// site is a synthetic upstream: the plan metadata, the locations index and one file per location.
type site struct {
	md      map[string]any
	index   map[string]location
	files   map[string]priceFile
	missing string
	noIndex bool
}

// newSite builds n locations of type typ with rows instance types each, all priced and valid.
func newSite(n int, typ string, rows int) *site {
	s := &site{md: map[string]any{"manifest": manifest{CurrencyCode: currency, Source: plan}}, index: map[string]location{}, files: map[string]priceFile{}}
	var names []string

	for i := range n {
		name := fmt.Sprintf("Test (%03d)", i)
		names = append(names, name)
		s.index[name] = location{Name: name, Code: fmt.Sprintf("xx-test-%d", i), Type: typ}
		rs := map[string]row{}

		for j := range rows {
			r := sample(fmt.Sprintf("m5.x%d", j), "0.1")
			r.Location = name
			rs[fmt.Sprintf("key %d", j)] = r
		}

		s.files[name] = priceFile{Manifest: manifest{CurrencyCode: currency, Source: plan}, Regions: map[string]map[string]row{name: rs}}
	}

	s.md["regionAttributes"] = map[string][]string{"Location": names}

	return s
}

func write(t *testing.T, dir string, rawURL string, v any) {
	t.Helper()

	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	b, _ := json.Marshal(v)

	if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// client serves the site, then the recorded documentation. Unless capped, it reads every location, as a production run does.
func (s *site) client(t *testing.T, capped bool) *collector.HTTPClient {
	t.Helper()

	dir := t.TempDir()
	write(t, dir, metadataURL, s.md)

	if !s.noIndex {
		write(t, dir, locationsURL, s.index)
	}

	for name, f := range s.files {
		if name != s.missing {
			write(t, dir, locationURL(name), f)
		}
	}

	if capped {
		return collector.NewReplayClient(dir, fixtures)
	}

	return collector.NewHTTPClient(collector.WithTransport(&collector.ReplayTransport{Dirs: []string{dir, fixtures}}), collector.WithBackoff(time.Millisecond), collector.WithRateLimit(1000))
}

func collect(t *testing.T, s *site, capped bool) error {
	t.Helper()

	_, cErr := New(s.client(t, capped)).Collect(context.Background())

	return cErr
}

func TestLocationsFloor(t *testing.T) {
	few := newSite(minLocations-1, "AWS Local Zone", 1)
	// Wavelength Zones and names the index does not map are left out, so they do not count toward the floor.
	few.index["Test (wl)"] = location{Name: "Test (wl)", Code: "xx-test-wl1", Type: "AWS Wavelength Zone"}
	few.md["regionAttributes"] = map[string][]string{"Location": append(few.md["regionAttributes"].(map[string][]string)["Location"], "Test (wl)", "Test (unmapped)")}

	if _, lErr := New(few.client(t, false)).(*Collector).locations(context.Background()); lErr == nil || lErr.Error() != collector.ClassFormat {
		t.Fatalf("got %v", lErr)
	}

	enough := newSite(minLocations, "AWS Local Zone", 1)
	// A Wavelength Zone's index code is its Price List region code, which is no zone name or network border group.
	enough.index["Test (wl)"] = location{Name: "Test (wl)", Code: "ap-northeast-1-wl1-kix1", Type: "AWS Wavelength Zone"}
	enough.md["regionAttributes"] = map[string][]string{"Location": append(enough.md["regionAttributes"].(map[string][]string)["Location"], "Test (wl)")}
	locs, lErr := New(enough.client(t, false)).(*Collector).locations(context.Background())

	if lErr != nil || len(locs) != minLocations || locs[0].Code != "xx-test-0" || locs[1].Code != "xx-test-1" || slices.ContainsFunc(locs, func(l location) bool { return l.Type == "AWS Wavelength Zone" }) {
		t.Fatalf("got %v, %v", locs, lErr)
	}
}

func TestLocationsFormatChecks(t *testing.T) {
	edits := map[string]func(s *site){
		"currency":      func(s *site) { s.md["manifest"] = manifest{CurrencyCode: "EUR", Source: plan} },
		"plan":          func(s *site) { s.md["manifest"] = manifest{CurrencyCode: currency, Source: "ec2-other"} },
		"name mismatch": func(s *site) { s.index["Test (000)"] = location{Name: "Other", Code: "xx-test-0", Type: "AWS Region"} },
		"global code": func(s *site) {
			s.index["Test (000)"] = location{Name: "Test (000)", Code: "global", Type: "AWS Region"}
		},
		"location code": func(s *site) {
			s.index["Test (000)"] = location{Name: "Test (000)", Code: "Test (000)", Type: "AWS Region"}
		},
		"duplicate code": func(s *site) {
			s.index["Test (001)"] = location{Name: "Test (001)", Code: "xx-test-0", Type: "AWS Region"}
		},
	}

	for name, edit := range edits {
		s := newSite(minLocations, "AWS Region", 1)
		edit(s)

		if _, lErr := New(s.client(t, false)).(*Collector).locations(context.Background()); lErr == nil || lErr.Error() != collector.ClassFormat {
			t.Errorf("%s: got %v", name, lErr)
		}
	}

	// The manifest is checked before the locations index is fetched: a wrong plan fails without reading it.
	s := newSite(minLocations, "AWS Region", 1)
	s.md["manifest"], s.noIndex = manifest{CurrencyCode: currency, Source: "ec2-other"}, true

	if _, lErr := New(s.client(t, false)).(*Collector).locations(context.Background()); lErr == nil || lErr.Error() != collector.ClassFormat {
		t.Errorf("manifest before index: got %v", lErr)
	}
}

func TestLocationOffersChecks(t *testing.T) {
	cases := map[string]struct {
		typ  string
		rows int
		edit func(f *priceFile)
		ok   bool
		odd  int
	}{
		"region at floor":     {"AWS Region", minRegionOffers, nil, true, 0},
		"region below floor":  {"AWS Region", minRegionOffers - 1, nil, false, 0},
		"small local zone":    {"AWS Local Zone", 1, nil, true, 0},
		"currency":            {"AWS Local Zone", 1, func(f *priceFile) { f.Manifest.CurrencyCode = "EUR" }, false, 0},
		"plan":                {"AWS Local Zone", 1, func(f *priceFile) { f.Manifest.Source = "ec2-other" }, false, 0},
		"missing region rows": {"AWS Local Zone", 1, func(f *priceFile) { f.Regions = map[string]map[string]row{"Other": {}} }, false, 0},
		"row listed twice": {"AWS Local Zone", 2, func(f *priceFile) {
			f.Regions["Test (000)"]["RegionlessRateCode0"] = f.Regions["Test (000)"]["key 0"]
		}, true, 0},
		"odd storage counted": {"AWS Local Zone", 2, func(f *priceFile) {
			r := f.Regions["Test (000)"]["key 0"]
			r.Storage = "2 x 900 GB Optane"
			f.Regions["Test (000)"]["key 0"] = r
		}, true, 1},
	}

	for name, c := range cases {
		s := newSite(1, c.typ, c.rows)
		loc := s.index["Test (000)"]

		if c.edit != nil {
			f := s.files[loc.Name]
			c.edit(&f)
			s.files[loc.Name] = f
		}

		offers, n, oErr := New(s.client(t, false)).(*Collector).locationOffers(context.Background(), loc, nil)

		if (oErr == nil) != c.ok || (oErr != nil && oErr.Error() != collector.ClassFormat) || (c.ok && (len(offers) != c.rows || n != tally{rows: c.rows, oddStorage: c.odd})) {
			t.Errorf("%s: %d offers of %d rows, %v", name, len(offers), n, oErr)
		}
	}
}

func TestCollectRejectsDuplicateIDs(t *testing.T) {
	s := newSite(minLocations, "AWS Local Zone", 2)

	if err := collect(t, s, true); err != nil {
		t.Fatalf("valid site: %v", err)
	}

	// A row listed again under another key, as the files list each row under its RegionlessRateCode too, is read once.
	f := s.files["Test (000)"]
	f.Regions["Test (000)"]["RegionlessRateCode0"] = f.Regions["Test (000)"]["key 0"]

	if err := collect(t, s, true); err != nil {
		t.Fatalf("identical row under a second key: %v", err)
	}

	// Two rows of one location that differ but price the same instance type would publish one id twice.
	r := f.Regions["Test (000)"]["key 0"]
	r.RateCode = "OTHERRATECODE000.JRTCKXETXF.6YS6EN2CT7"
	f.Regions["Test (000)"]["key 1"] = r

	if err := collect(t, s, true); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("got %v", err)
	}
}

func TestCollectFailsOnMissingLocationFile(t *testing.T) {
	s := newSite(minLocations, "AWS Local Zone", 2)
	s.missing = "Test (000)"

	if err := collect(t, s, true); err == nil || err.Error() != "http_status 404" {
		t.Fatalf("got %v", err)
	}
}

// TestCollectRunFloors runs a full (uncapped) collection whose locations pass every per-file check but hold too few offers.
func TestCollectRunFloors(t *testing.T) {
	if err := collect(t, newSite(minLocations, "AWS Region", minRegionOffers), false); err == nil || err.Error() != collector.ClassFormat {
		t.Fatalf("got %v", err)
	}
}

func TestTrimFixtureKeepsReadFields(t *testing.T) {
	f := newSite(1, "AWS Region", 2).files["Test (000)"]
	raw, _ := json.Marshal(map[string]any{"manifest": f.Manifest, "regions": f.Regions, "sets": map[string][]string{"x": {"key 0"}}})
	req, _ := http.NewRequest(http.MethodGet, locationURL("Test (000)"), nil)
	trimmed, tErr := New(nil).(*Collector).TrimFixture(req, raw)

	if tErr != nil {
		t.Fatal(tErr)
	}

	var back map[string]any

	if err := json.Unmarshal(trimmed, &back); err != nil || back["sets"] != nil || len(back["regions"].(map[string]any)["Test (000)"].(map[string]any)) != 2 || back["regions"].(map[string]any)["Test (000)"].(map[string]any)["key 0"].(map[string]any)["Storage"] != ebsOnly {
		t.Fatalf("got %s (%v)", trimmed, err)
	}

	if _, dErr := New(nil).(*Collector).TrimFixture(req, []byte("{")); dErr == nil || dErr.Error() != collector.ClassDecode {
		t.Fatalf("bad body: %v", dErr)
	}

	other, _ := http.NewRequest(http.MethodGet, locationsURL, nil)

	if same, _ := New(nil).(*Collector).TrimFixture(other, raw); string(same) != string(raw) {
		t.Fatal("trimmed the locations index")
	}
}
