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

package ovh

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

const (
	// bootstrapMarker starts the product catalog the pricing page embeds in a script, a JavaScript object literal that is
	// JSON: `const productCatalogBootstrapData = {"productCatalog": ...};`.
	bootstrapMarker = "const productCatalogBootstrapData = "
	computeCategory = "compute"
	linux           = "linux"
)

// instanceCategories are the compute categories that hold instance flavors, and whether they are metal. The others
// (private-image-catalog, instance-backup) price storage.
var instanceCategories = map[string]bool{"virtual-machine-instances": false, "cloud-gpu": false, "metal": true}

// partCategories are the categories whose products are components sold apart from an instance, by the top category they
// are under, with the component each prices: the block storage volume types (not the volume backups and snapshots the page
// lists beside them), the public and the floating IPv4 address, and the instances' public traffic, whose outgoing product
// (egressSuffix) is internet egress.
var partCategories = map[string]map[string]model.Component{
	"storage": {"block-storage": model.Component_COMPONENT_STORAGE_GIB},
	"network": {"public-ip": model.Component_COMPONENT_IPV4, "floating-ips-standard": model.Component_COMPONENT_IPV4, "instance-public-traffic": model.Component_COMPONENT_EGRESS_GIB},
}

// egressSuffix ends the planCode of outgoing public traffic, "bandwidth_instance_out"; incoming is "bandwidth_instance_in".
const egressSuffix = "_out"

// repricingSuffix ends the id of a price group announcing a future price ("default-repricing", "Tarifs applicables à compter
// du 1er février 2027"), listed beside the group of today's price ("default") with the same regions; the catalog has only
// today's price.
const repricingSuffix = "-repricing"

// bootstrap is the pricing page's product catalog: a tree of categories whose products are priced per region group.
type bootstrap struct {
	ProductCatalog struct {
		Categories []category `json:"categories"`
	} `json:"productCatalog"`
}

type category struct {
	ID         string     `json:"id"`
	Categories []category `json:"categories,omitempty"`
	Products   []product  `json:"products,omitempty"`
}

// product is a flavor as the page lists it: its planCode and, per OS, the hourly price of a group of regions. A flavor
// priced differently in some regions (Local Zones) has a group per price.
type product struct {
	PlanCode string      `json:"planCode"`
	Prices   []pagePrice `json:"prices"`
}

type pagePrice struct {
	ID     string `json:"id"`
	OS     string `json:"os"`
	Prices struct {
		Hour struct {
			Price float64 `json:"price"`
		} `json:"hour"`
	} `json:"prices"`
	Regions []string `json:"regions"`
}

// listing is a page product with the category that lists it and whether that is under metal.
type listing struct {
	product
	category string
	metal    bool
}

// part is a page product sold apart from an instance, with the category that lists it and the component it prices.
type part struct {
	product
	category  string
	component model.Component
}

// parsePage returns the instance flavors and the components of a pricing page, failing with format_changed when the page
// embeds no product catalog or lacks an instance or component category, and with decode_error when the catalog is not JSON.
func parsePage(body []byte) ([]listing, []part, error) {
	b, bErr := pageCatalog(body)

	if bErr != nil {
		return nil, nil, bErr
	}

	var out []listing
	var parts []part

	found, foundParts := map[string]bool{}, map[string]bool{}
	wantParts := 0

	for _, ids := range partCategories {
		wantParts += len(ids)
	}

	for _, top := range b.ProductCatalog.Categories {
		if ids, ok := partCategories[top.ID]; ok {
			parts = append(parts, top.parts(ids, foundParts)...)
		}

		if top.ID != computeCategory {
			continue
		}

		for _, c := range top.Categories {
			metal, ok := instanceCategories[c.ID]

			if !ok {
				continue
			}

			found[c.ID] = true
			out = append(out, c.listings(metal)...)
		}
	}

	if len(found) != len(instanceCategories) || len(foundParts) != wantParts {
		return nil, nil, collector.Fail(collector.ClassFormat)
	}

	return out, parts, nil
}

// parts returns the products of the categories under c (c included) that ids lists, each with its component, recording
// in found the ids it meets. Of the public traffic, only the outgoing product is kept.
func (c category) parts(ids map[string]model.Component, found map[string]bool) []part {
	var out []part

	if component, ok := ids[c.ID]; ok {
		found[c.ID] = true

		for _, p := range c.Products {
			if component != model.Component_COMPONENT_EGRESS_GIB || strings.HasSuffix(p.PlanCode, egressSuffix) {
				out = append(out, part{product: p.current(), category: c.ID, component: component})
			}
		}
	}

	for _, sub := range c.Categories {
		out = append(out, sub.parts(ids, found)...)
	}

	return out
}

// current returns p without its price groups of future prices.
func (p product) current() product {
	p.Prices = slices.DeleteFunc(slices.Clone(p.Prices), func(g pagePrice) bool { return strings.HasSuffix(g.ID, repricingSuffix) })

	return p
}

// pageCatalog decodes the product catalog the page embeds.
func pageCatalog(body []byte) (*bootstrap, error) {
	_, rest, ok := bytes.Cut(body, []byte(bootstrapMarker))

	if !ok {
		return nil, collector.Fail(collector.ClassFormat)
	}

	var b bootstrap

	// Decode reads the object and ignores the script that follows it.
	if err := json.NewDecoder(bytes.NewReader(rest)).Decode(&b); err != nil {
		return nil, collector.Fail(collector.ClassDecode)
	}

	return &b, nil
}

// listings returns the products of c and its subcategories in page order, each with the id of the category that lists it
// (general-purpose, cpu, cloud-gpu, metal, ...).
func (c category) listings(metal bool) []listing {
	out := make([]listing, 0, len(c.Products))

	for _, p := range c.Products {
		out = append(out, listing{product: p.current(), category: c.ID, metal: metal})
	}

	for _, sub := range c.Categories {
		out = append(out, sub.listings(metal)...)
	}

	return out
}

// microCents is the page's hourly price, a JSON number in currency units (0.0512), in the catalog's micro-cents, rounded
// to the nearest: the page's float carries binary noise (0.26380000000000003).
func (p pagePrice) microCents() int64 {
	return int64(math.Round(p.Prices.Hour.Price * 1e8))
}

// trimPage keeps what the collector reads: the compute category of the embedded product catalog, and the component
// categories with the categories above them.
func trimPage(body []byte) ([]byte, error) {
	b, bErr := pageCatalog(body)

	if bErr != nil {
		return nil, bErr
	}

	kept := &bootstrap{}

	for _, c := range b.ProductCatalog.Categories {
		if c.ID == computeCategory {
			kept.ProductCatalog.Categories = append(kept.ProductCatalog.Categories, c)
		}

		if ids, ok := partCategories[c.ID]; ok {
			kept.ProductCatalog.Categories = append(kept.ProductCatalog.Categories, c.prune(ids))
		}
	}

	j, mErr := json.Marshal(kept)

	if mErr != nil {
		return nil, mErr
	}

	return []byte("<script>" + bootstrapMarker + string(j) + ";</script>\n"), nil
}

// prune returns c with only the categories under it that ids lists, whole, and the categories leading to them.
func (c category) prune(ids map[string]model.Component) category {
	if _, ok := ids[c.ID]; ok {
		return c
	}

	kept := category{ID: c.ID}

	for _, sub := range c.Categories {
		if p := sub.prune(ids); p.Products != nil || p.Categories != nil {
			kept.Categories = append(kept.Categories, p)
		}
	}

	return kept
}
