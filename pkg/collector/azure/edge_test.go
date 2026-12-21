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

package azure

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

func row(sku string, price string) item {
	return item{CurrencyCode: "USD", RetailPrice: json.Number(price), ArmRegionName: "eastus", ArmSkuName: sku, ProductName: "Virtual Machines D Series", MeterName: "D2", UnitOfMeasure: hourly, Type: "Consumption", IsPrimaryMeterRegion: true, EffectiveStartDate: "2026-01-01T00:00:00Z"}
}

func TestOfferFiltersRows(t *testing.T) {
	edit := func(f func(*item)) item {
		it := row("Standard_D2_v5", "0.1")
		f(&it)

		return it
	}
	dropped := map[string]item{
		"windows":        edit(func(it *item) { it.ProductName = "Virtual Machines D Series Windows" }),
		"windows short":  edit(func(it *item) { it.ProductName = "Virtual Machines NCCadsv5 Srs Win" }),
		"cloud services": edit(func(it *item) { it.ProductName = "Basv2 Series Cloud Services" }),
		"dedicated host": edit(func(it *item) { it.ProductName = "Dsv5 Series DedicatedHost" }),
		"spot":           edit(func(it *item) { it.MeterName = "D2 Spot" }),
		"low priority":   edit(func(it *item) { it.MeterName = "D2 Low Priority" }),
		"reservation":    edit(func(it *item) { it.Type = "Reservation" }),
		"per month":      edit(func(it *item) { it.UnitOfMeasure = "1/Month" }),
		"no sku":         edit(func(it *item) { it.ArmSkuName = " " }),
		"no region":      edit(func(it *item) { it.ArmRegionName = "" }),
		"zero price":     edit(func(it *item) { it.RetailPrice = "0.0" }),
		"negative price": edit(func(it *item) { it.RetailPrice = "-1" }),
	}

	for name, it := range dropped {
		if o, oErr := offer(it); o != nil || oErr != nil {
			t.Errorf("%s: kept (%v, %v)", name, o, oErr)
		}
	}

	if _, oErr := offer(edit(func(it *item) { it.RetailPrice = "1/2" })); oErr == nil || oErr.Error() != collector.ClassParse {
		t.Errorf("bad amount: %v", oErr)
	}
}

func TestOfferNormalizes(t *testing.T) {
	it := row("Standard_NM16ads_MA35D  ", "1.5E-2")
	it.ArmRegionName = "Global"
	o, _ := offer(it)

	if o.GetId() != "azure:global:Standard_NM16ads_MA35D:on_demand" || o.GetPrice().GetAmount() != "0.015" || o.GetClass() != model.ResourceClass_RESOURCE_CLASS_VM {
		t.Fatalf("got %v", o)
	}

	for sku, class := range map[string]model.ResourceClass{"Standard_NC24ads_A100_v4": model.ResourceClass_RESOURCE_CLASS_GPU, "Standard_ND96isr_H100_v5": model.ResourceClass_RESOURCE_CLASS_GPU, "Standard_NG8ads_V620_v1": model.ResourceClass_RESOURCE_CLASS_GPU, "Standard_NV36ads_A10_v5": model.ResourceClass_RESOURCE_CLASS_GPU, "Standard_NP10s": model.ResourceClass_RESOURCE_CLASS_VM, "Basic_A1": model.ResourceClass_RESOURCE_CLASS_VM} {
		if o, _ := offer(row(sku, "1")); o.GetClass() != class {
			t.Errorf("%s: class %v", sku, o.GetClass())
		}
	}
}

func TestFilterMirrorsExclusions(t *testing.T) {
	f := filter()

	if !strings.HasPrefix(f, "serviceName eq 'Virtual Machines' and priceType eq 'Consumption' and ") || strings.Count(f, "eq false") != len(excluded) {
		t.Fatalf("filter: %s", f)
	}
}

func TestNextPage(t *testing.T) {
	for link, ok := range map[string]bool{"": true, "https://prices.azure.com:443/api/retail/prices?$skip=1000": true, "https://prices.azure.com/api/retail/prices?$skip=1000": true, "http://prices.azure.com/api/retail/prices": false, "https://evil.example/api/retail/prices": false, "https://prices.azure.com.evil.example/x": false, "%zz": false} {
		if _, err := nextPage(link); (err == nil) != ok {
			t.Errorf("%q: %v", link, err)
		}
	}
}

func TestPreferredIsATotalOrder(t *testing.T) {
	now := "2026-06-01T00:00:00Z"
	base := row("Standard_D2_v5", "0.2")
	cand := func(f func(*item)) candidate {
		it := base
		f(&it)
		o, _ := offer(it)

		return candidate{it: it, offer: o}
	}
	// Each candidate is preferred over every later one.
	ranked := []candidate{
		cand(func(it *item) { it.EffectiveStartDate = "2026-05-01T00:00:00Z" }),
		cand(func(it *item) {}),
		cand(func(it *item) { it.RetailPrice = "0.3" }),
		cand(func(it *item) { it.RetailPrice = "0.3"; it.ProductName = "Virtual Machines Z Series" }),
		cand(func(it *item) { it.EffectiveStartDate = "2026-07-01T00:00:00Z" }),
		cand(func(it *item) { it.EffectiveStartDate = "2026-08-01T00:00:00Z" }),
		cand(func(it *item) { it.IsPrimaryMeterRegion = false }),
	}

	for i, a := range ranked {
		for j, b := range ranked {
			if i != j && preferred(a.it, b.it, now) != (i < j) {
				t.Errorf("preferred(%d, %d) = %v", i, j, preferred(a.it, b.it, now))
			}
		}
	}
}

// replay writes pages as fixtures for the URLs the collector requests: the filtered endpoint, then each page's next link.
func replay(t *testing.T, pages ...page) *collector.HTTPClient {
	t.Helper()

	dir := t.TempDir()
	next := firstPage()

	for _, p := range pages {
		req, _ := http.NewRequest(http.MethodGet, next, nil)
		b, _ := json.Marshal(p)

		if err := os.WriteFile(filepath.Join(dir, collector.FixtureName(req)), b, 0o644); err != nil {
			t.Fatal(err)
		}

		next = p.NextPageLink
	}

	return collector.NewReplayClient(dir)
}

func TestCollectPagesAndDeduplicates(t *testing.T) {
	older, newer := row("Standard_D2_v5", "0.1"), row("Standard_D2_v5", "0.2")
	newer.EffectiveStartDate = "2026-02-01T00:00:00Z"
	client := replay(t, page{Items: []item{newer, row("Standard_D4_v5", "0.4")}, NextPageLink: "https://prices.azure.com:443/api/retail/prices?$skip=1000"}, page{Items: []item{older}})
	offers, cErr := New(client).(*Collector).prices(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	if len(offers) != 2 {
		t.Fatalf("got %d offers", len(offers))
	}

	for _, o := range offers {
		if o.GetSku() == "Standard_D2_v5" && o.GetPrice().GetAmount() != "0.2" {
			t.Fatalf("kept the older price: %v", o)
		}
	}
}

// TestCollectResolvesGlobalRows drops a global row for a sku priced regionally and expands a global-only sku into every region.
func TestCollectResolvesGlobalRows(t *testing.T) {
	regional, westus := row("Standard_D2_v5", "0.1"), row("Standard_D4_v5", "0.2")
	westus.ArmRegionName = "westus"
	dup, only := row("Standard_D2_v5", "0.5"), row("Standard_DS15_v2", "1.023")
	dup.ArmRegionName, only.ArmRegionName = "Global", "Global"
	offers, cErr := New(replay(t, page{Items: []item{regional, westus, dup, only}})).(*Collector).prices(context.Background())

	if cErr != nil {
		t.Fatal(cErr)
	}

	got := map[string]string{}

	for _, o := range offers {
		got[o.GetId()] = o.GetPrice().GetAmount()
	}

	want := map[string]string{"azure:eastus:Standard_D2_v5:on_demand": "0.1", "azure:westus:Standard_D4_v5:on_demand": "0.2", "azure:eastus:Standard_DS15_v2:on_demand": "1.023", "azure:westus:Standard_DS15_v2:on_demand": "1.023"}

	if !maps.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestCollectRejectsForeignNextLink(t *testing.T) {
	client := replay(t, page{Items: []item{row("Standard_D2_v5", "0.1")}, NextPageLink: "https://evil.example/steal"})

	if _, cErr := New(client).(*Collector).prices(context.Background()); cErr == nil || cErr.Error() != collector.ClassParse {
		t.Fatalf("got %v", cErr)
	}
}

// endlessPages answers every request with one row and a link to the next page, counting requests.
type endlessPages struct {
	requests atomic.Int32
}

func (e *endlessPages) RoundTrip(req *http.Request) (*http.Response, error) {
	e.requests.Add(1)
	skip, _ := strconv.Atoi(req.URL.Query().Get("$skip"))
	b, _ := json.Marshal(page{Items: []item{row("Standard_D2_v5", "0.1")}, NextPageLink: "https://prices.azure.com:443/api/retail/prices?$skip=" + strconv.Itoa(skip+1000)})

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
}

func TestCollectStopsAtMaxPages(t *testing.T) {
	pages := &endlessPages{}
	client := collector.NewHTTPClient(collector.WithTransport(pages), collector.WithRateLimit(1e6))

	if _, cErr := New(client).(*Collector).prices(context.Background()); cErr == nil || cErr.Error() != collector.ClassParse || pages.requests.Load() != maxPages {
		t.Fatalf("got %v after %d requests", cErr, pages.requests.Load())
	}
}

func TestPager(t *testing.T) {
	pageURL, pErr := pager("https://prices.azure.com:443/api/retail/prices?$filter=a%20eq%20%27b%27&$skip=1000")

	if pErr != nil || pageURL(0) != "https://prices.azure.com:443/api/retail/prices?$filter=a%20eq%20%27b%27&$skip=0" || pageURL(85) != "https://prices.azure.com:443/api/retail/prices?$filter=a%20eq%20%27b%27&$skip=85000" {
		t.Fatalf("pager: %v", pErr)
	}

	for _, link := range []string{"https://prices.azure.com/api/retail/prices?$top=1000", "https://prices.azure.com/api/retail/prices?$skip=0", "https://prices.azure.com/api/retail/prices?$skip=1000&$skip=2000"} {
		if _, err := pager(link); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%q: %v", link, err)
		}
	}
}

// TestCollectRejectsUnpredictedNextLink fails a listing whose next links stop following the $skip offsets the pages are
// fetched ahead by.
func TestCollectRejectsUnpredictedNextLink(t *testing.T) {
	link := "https://prices.azure.com:443/api/retail/prices?$skip="
	client := replay(t, page{Items: []item{row("Standard_D2_v5", "0.1")}, NextPageLink: link + "1000"}, page{Items: []item{row("Standard_D4_v5", "0.2")}, NextPageLink: link + "1500"}, page{})

	if _, cErr := New(client).(*Collector).prices(context.Background()); cErr == nil || cErr.Error() != collector.ClassFormat {
		t.Fatalf("got %v", cErr)
	}
}
