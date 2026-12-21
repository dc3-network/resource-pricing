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

package scaleway

import (
	"context"
	"math/big"
	"net/url"
	"strconv"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// The Product Catalog API (v2alpha1, unauthenticated) lists every product Scaleway sells, a page at a time:
// {"products":[product, ...], "total_count":n}, the page numbered from 1 (page 0 is a 400), product_types repeated to
// select types. The reference gives page_size no maximum; pages of 500 keep each response, and fixture, near 0.5 MB. The
// address products have no product type, so the components are read from the listing of every type (see components.go),
// fetched in pages of allPageSize: today's 5,833 products, 4.2 MB, in one response.
const (
	catalogURL  = "https://api.scaleway.com/product-catalog/v2alpha1/public-catalog/products"
	pageSize    = 500
	allPageSize = 10_000
	// maxPages is a safety limit far above today's 4 pages.
	maxPages = 50
	// nanosPerUnit is the scale of google.type.Money's nanos.
	nanosPerUnit = 1_000_000_000
	// byteUnit is the unit of every size the catalog and the Instance API state: bytes.
	byteUnit collector.Unit = 1
)

// productTypes are the catalog types fetched: Instances (CPU and GPU) and Elastic Metal servers.
var productTypes = []string{"instance", "elastic_metal"}

// perHour is the number of each unit_of_measure a price may be stated per that make an hour. Instances are priced per hour,
// GPU Instances per minute, Elastic Metal servers per hour (or per month, a commitment, left out).
var perHour = map[string]int64{"hour": 1, "minute": 60}

// catalogPage is a page of the listing. total_count is a pointer so that a page without it fails rather than ends the listing.
type catalogPage struct {
	Products   []product `json:"products"`
	TotalCount *int      `json:"total_count"`
}

// product is a catalog entry. Exactly one of the locality fields is set; Instance and Elastic Metal servers are in a zone.
type product struct {
	SKU           string        `json:"sku"`
	Product       string        `json:"product"`
	Locality      locality      `json:"locality"`
	Price         price         `json:"price"`
	Properties    properties    `json:"properties"`
	UnitOfMeasure unitOfMeasure `json:"unit_of_measure"`
	Status        string        `json:"status"`
}

type locality struct {
	Zone string `json:"zone"`
}

type price struct {
	RetailPrice money `json:"retail_price"`
}

// money is a google.type.Money: whole units and nanos (10^-9) of the unit, of the same sign.
type money struct {
	CurrencyCode string `json:"currency_code"`
	Units        int64  `json:"units"`
	Nanos        int64  `json:"nanos"`
}

// unitOfMeasure is what a price is for: size of unit (1 hour, 1 minute).
type unitOfMeasure struct {
	Unit string `json:"unit"`
	Size int64  `json:"size"`
}

type properties struct {
	Hardware     *hardware     `json:"hardware"`
	Instance     *instance     `json:"instance"`
	ElasticMetal *elasticMetal `json:"elastic_metal"`
	BlockStorage *blockStorage `json:"block_storage"`
}

// blockStorage holds a Block Storage product's properties: volume is set for a volume type, snapshot for snapshots.
type blockStorage struct {
	Volume *struct{} `json:"volume"`
}

type instance struct {
	Range   string `json:"range"`
	OfferID string `json:"offer_id"`
}

type elasticMetal struct {
	Range   string `json:"range"`
	OfferID string `json:"offer_id"`
}

// hardware holds a server's specs; sizes are in bytes.
type hardware struct {
	CPU struct {
		Arch    string `json:"arch"`
		Threads int64  `json:"threads"`
		Shared  bool   `json:"shared"`
		Virtual *struct {
			Count int64 `json:"count"`
		} `json:"virtual"`
	} `json:"cpu"`
	RAM struct {
		Size float64 `json:"size"`
	} `json:"ram"`
	Storage struct {
		Total float64 `json:"total"`
	} `json:"storage"`
	GPU *struct {
		Count int32  `json:"count"`
		Type  string `json:"type"`
	} `json:"gpu"`
}

// gpuCount is the number of GPUs, 0 for none (or no hardware).
func (h *hardware) gpuCount() int32 {
	if h == nil || h.GPU == nil {
		return 0
	}

	return max(h.GPU.Count, 0)
}

// fetchProducts returns every Instance and Elastic Metal product (see fetchCatalog).
func fetchProducts(ctx context.Context, client *collector.HTTPClient) ([]product, error) {
	return fetchCatalog(ctx, client, productTypes, pageSize)
}

// fetchAll returns every product of every type (see fetchCatalog).
func fetchAll(ctx context.Context, client *collector.HTTPClient) ([]product, error) {
	return fetchCatalog(ctx, client, nil, allPageSize)
}

// fetchCatalog returns every product of types, or of every type when types is empty, in pages of size, failing with
// format_changed when a page lacks total_count or the listing ends short of it, and with parse_error when it does not end
// within maxPages.
func fetchCatalog(ctx context.Context, client *collector.HTTPClient, types []string, size int) ([]product, error) {
	var out []product

	for n := 1; n <= maxPages; n++ {
		var p catalogPage

		q := url.Values{"page": {strconv.Itoa(n)}, "page_size": {strconv.Itoa(size)}}

		if len(types) > 0 {
			q["product_types"] = types
		}

		if err := client.GetJSON(ctx, catalogURL+"?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}

		if p.TotalCount == nil {
			return nil, collector.Fail(collector.ClassFormat)
		}

		out = append(out, p.Products...)

		if len(out) >= *p.TotalCount || client.PageCapReached(n) {
			return out, nil
		}

		if len(p.Products) == 0 {
			return nil, collector.Fail(collector.ClassFormat)
		}
	}

	return nil, collector.Fail(collector.ClassParse)
}

// hourlyPrice returns the price per hour of a retail price stated per unit_of_measure: per hour as stated, per minute times
// 60, exactly (a finite decimal times a whole number), so a GPU Instance's 0.013125 a minute is 0.7875 an hour where the
// pricing page rounds it to €0.79. It returns nil for a price that is not positive. A price per another unit, for a size
// other than a positive one or without a currency fails with format_changed; one whose nanos are out of range, or that has
// no finite hourly decimal, with parse_error.
func hourlyPrice(m money, u unitOfMeasure) (*model.Price, error) {
	factor, ok := perHour[u.Unit]

	if !ok || u.Size <= 0 || m.CurrencyCode == "" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	amount, vErr := value(m)

	if vErr != nil {
		return nil, vErr
	}

	amount.Mul(amount, big.NewRat(factor, u.Size))

	if amount.Sign() <= 0 {
		return nil, nil
	}

	hourly, fErr := decimal.Format(amount, "")

	if fErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	return collector.OnDemandPrice(hourly, "", m.CurrencyCode)
}

// value returns a money amount exactly, failing with parse_error when its nanos are out of range.
func value(m money) (*big.Rat, error) {
	if m.Nanos <= -nanosPerUnit || m.Nanos >= nanosPerUnit {
		return nil, collector.Fail(collector.ClassParse)
	}

	return new(big.Rat).SetFrac(new(big.Int).Add(new(big.Int).Mul(big.NewInt(m.Units), big.NewInt(nanosPerUnit)), big.NewInt(m.Nanos)), big.NewInt(nanosPerUnit)), nil
}
