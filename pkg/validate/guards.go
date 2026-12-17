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
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Guard error classes. They are published in status.json, so they carry no upstream data.
const (
	ClassSchema    = "schema_invalid"
	ClassNoRecords = "no_records"
	ClassRecord    = "invalid_record"
	ClassCountDrop = "record_count_drop"
	ClassTooLarge  = "file_too_large"
	ClassUnowned   = "unowned_file"
)

const (
	// maxDropPercent is the largest accepted record-count drop against the previous file.
	maxDropPercent = 30
	// MinFileRecords is the smallest previous file FileDrops checks: a smaller file swings by more than maxDropPercent when a
	// few offers come and go.
	MinFileRecords = 10
	// MaxFileBytes is the size budget of one data file.
	MaxFileBytes = 20 << 20
)

var (
	idPattern       = regexp.MustCompile(`^([a-z0-9-]+):([a-z0-9-]+):([^:\s]+):(on_demand|spot|reserved|market)(:[a-z0-9_.-]+)?$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

// GuardError is a rejected data file. Class and Note are safe to publish; Detail is for logs only.
type GuardError struct {
	Class  string
	Note   string
	Detail string
}

func (e *GuardError) Error() string {
	return e.Class + ": " + e.Detail
}

func guard(class string, detail string) *GuardError {
	return &GuardError{Class: class, Detail: detail}
}

// CloudFile checks the structural rules of a cloud file that the JSON Schema cannot express.
func CloudFile(f *model.CloudOfferFile) error {
	if len(f.GetOffers()) == 0 {
		return guard(ClassNoRecords, f.GetProvider())
	}

	seen := make(map[string]bool, len(f.GetOffers()))

	for i, o := range f.GetOffers() {
		if seen[o.GetId()] {
			return guard(ClassRecord, "duplicate id "+o.GetId())
		}

		seen[o.GetId()] = true

		if i > 0 && f.GetOffers()[i-1].GetId() > o.GetId() {
			return guard(ClassRecord, "offers not sorted by id at "+o.GetId())
		}

		if o.GetProvider() != f.GetProvider() {
			return guard(ClassRecord, o.GetId()+": provider differs from file provider")
		}

		if detail := cloudOffer(o); detail != "" {
			return guard(ClassRecord, o.GetId()+": "+detail)
		}
	}

	return nil
}

func cloudOffer(o *model.CloudOffer) string {
	m := idPattern.FindStringSubmatch(o.GetId())

	switch {
	case m == nil:
		return "id does not match <provider>:<region>:<sku>:<model>[:<qualifier>]"
	case m[1] != o.GetProvider() || m[2] != o.GetRegion() || m[3] != o.GetSku():
		return "id segments differ from provider, region or sku"
	case o.GetRegion() == "global":
		return "region is global; publish one record per region the provider sells in"
	case o.GetSource() == "":
		return "source is empty"
	case o.GetKind() == model.OfferKind_OFFER_KIND_UNSPECIFIED:
		return "kind is unspecified"
	case o.GetClass() == model.ResourceClass_RESOURCE_CLASS_UNSPECIFIED:
		return "class is unspecified"
	case (o.GetKind() == model.OfferKind_OFFER_KIND_COMPONENT) != (o.GetComponent() != model.Component_COMPONENT_UNSPECIFIED):
		return "component must be set exactly when kind is OFFER_KIND_COMPONENT"
	case o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE && (o.GetResources().GetVcpu() <= 0 || o.GetResources().GetMemoryGib() <= 0):
		return "an instance offer needs resources.vcpu and resources.memory_gib"
	case o.GetKind() == model.OfferKind_OFFER_KIND_INSTANCE && o.GetClass() == model.ResourceClass_RESOURCE_CLASS_GPU && !gpuSet(o.GetResources().GetGpu()):
		return "a GPU instance offer needs resources.gpu.count, or resources.gpu.fraction in (0, 1)"
	}

	if p := o.GetPrice(); p != nil {
		return price(p, m[4])
	}

	if a := o.GetMarket(); a != nil {
		return market(a, m[4])
	}

	return "neither price nor market is set"
}

func gpuSet(g *model.Gpu) bool {
	if g.GetFraction() != 0 {
		return g.GetCount() == 0 && g.GetFraction() > 0 && g.GetFraction() < 1
	}

	return g.GetCount() > 0
}

func price(p *model.Price, idModel string) string {
	switch {
	case p.GetModel() == model.PricingModel_PRICING_MODEL_UNSPECIFIED:
		return "price.model is unspecified"
	case idModel != strings.ToLower(strings.TrimPrefix(p.GetModel().String(), "PRICING_MODEL_")):
		return "id model segment differs from price.model"
	case p.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR:
		return "price.unit is not PRICE_UNIT_HOUR; every cloud price is per hour"
	case !currencyPattern.MatchString(p.GetCurrency()):
		return "price.currency is not an ISO 4217 code"
	case !amount(p.GetAmount()):
		return "price.amount is not a positive canonical decimal"
	case p.GetMonthlyCap() != "" && !amount(p.GetMonthlyCap()):
		return "price.monthly_cap is not a positive canonical decimal"
	}

	return ""
}

func market(a *model.MarketAggregate, idModel string) string {
	switch {
	case idModel != "market":
		return "id model segment of a market aggregate must be market"
	case a.GetUnit() != model.PriceUnit_PRICE_UNIT_HOUR:
		return "market.unit is not PRICE_UNIT_HOUR; every cloud price is per hour"
	case !currencyPattern.MatchString(a.GetCurrency()):
		return "market.currency is not an ISO 4217 code"
	case !amount(a.GetMin()) || !amount(a.GetP25()) || !amount(a.GetMedian()):
		return "market amounts are not positive canonical decimals"
	case a.GetOffers() <= 0:
		return "market.offers is not positive"
	}

	return ""
}

// HardwareFile checks the structural rules of a hardware file that the JSON Schema cannot express.
// amount reports whether s is a publishable amount: a positive decimal in the canonical form decimal.Normalize returns
// (no exponent, no leading '+', no leading or trailing zeros), so equal prices are always published as equal strings.
func amount(s string) bool {
	return decimal.Positive(s) && decimal.Canonical(s)
}

func HardwareFile(f *model.HardwarePriceFile) error {
	if len(f.GetPrices()) == 0 {
		return guard(ClassNoRecords, f.GetVendor())
	}

	seen := make(map[string]bool, len(f.GetPrices()))

	for i, p := range f.GetPrices() {
		lp := p.GetPrice()

		switch {
		case seen[p.GetId()]:
			return guard(ClassRecord, "duplicate id "+p.GetId())
		case i > 0 && f.GetPrices()[i-1].GetId() > p.GetId():
			return guard(ClassRecord, "prices not sorted by id at "+p.GetId())
		case p.GetVendor() != f.GetVendor() || !strings.HasPrefix(p.GetId(), f.GetVendor()+":"):
			return guard(ClassRecord, p.GetId()+": vendor differs from file vendor")
		case p.GetCategory() == model.HardwareCategory_HARDWARE_CATEGORY_UNSPECIFIED:
			return guard(ClassRecord, p.GetId()+": category is unspecified")
		case lp.GetType() == model.ListPriceType_LIST_PRICE_TYPE_UNSPECIFIED:
			return guard(ClassRecord, p.GetId()+": price.type is unspecified")
		case !currencyPattern.MatchString(lp.GetCurrency()):
			return guard(ClassRecord, p.GetId()+": price.currency is not an ISO 4217 code")
		case !amount(lp.GetAmount()):
			return guard(ClassRecord, p.GetId()+": price.amount is not a positive canonical decimal")
		case lp.GetAmountMax() != "" && !amount(lp.GetAmountMax()):
			return guard(ClassRecord, p.GetId()+": price.amount_max is not a positive canonical decimal")
		}

		seen[p.GetId()] = true
	}

	return nil
}

// FileSize rejects a data file over MaxFileBytes.
func FileSize(rel string, n int) error {
	return FileSizeWithin(rel, n, MaxFileBytes)
}

// FileSizeWithin rejects a data file over limit bytes.
func FileSizeWithin(rel string, n int, limit int) error {
	if n > limit {
		return guard(ClassTooLarge, rel+" is "+strconv.Itoa(n)+" bytes")
	}

	return nil
}

// CountDrop rejects a new file whose record count fell by more than 30% against the previous file.
func CountDrop(prev int, next int) error {
	if prev > 0 && next*100 < prev*(100-maxDropPercent) {
		return guard(ClassCountDrop, "records fell by more than 30%")
	}

	return nil
}

// FileDrops rejects new files that lose coverage: a previous file of at least MinFileRecords records that is gone or whose
// record count fell by more than 30%. prev and next map each file's path to its record count; the note counts the files.
func FileDrops(prev map[string]int, next map[string]int) error {
	var dropped []string

	for _, rel := range slices.Sorted(maps.Keys(prev)) {
		if prev[rel] >= MinFileRecords && CountDrop(prev[rel], next[rel]) != nil {
			dropped = append(dropped, rel+" "+strconv.Itoa(prev[rel])+" -> "+strconv.Itoa(next[rel]))
		}
	}

	if len(dropped) == 0 {
		return nil
	}

	g := guard(ClassCountDrop, "files lost more than 30% of their records: "+strings.Join(dropped, ", "))
	g.Note = strconv.Itoa(len(dropped)) + " files"

	if len(dropped) == 1 {
		g.Note = "1 file"
	}

	return g
}
