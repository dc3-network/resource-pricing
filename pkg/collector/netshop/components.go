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

package netshop

import (
	"encoding/json"
	"regexp"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// The Cyprus VPS page prices one component, in the answer to its FAQ "How many dedicated IP addresses come with a VPS?",
// which it also embeds as schema.org FAQPage JSON-LD (a script of type application/ld+json): "Every NetShop ISP VPS includes
// one dedicated public IPv4 address. Additional IPv4 addresses cost €5 per IP per month and are assigned on request with
// justification, in line with RIPE NCC policy." Neither page prices storage or traffic beyond a plan's allowance ("we'll
// notify you by email with an invoice for the excess usage", at a rate the pages do not state).
const (
	ipv4SKU       = "additional-ipv4"
	faqPage       = "FAQPage"
	ipv4Qualifier = "ipv4"
)

var (
	ldJSON = regexp.MustCompile(`(?s)<script type="application/ld\+json"[^>]*>(.*?)</script>`)
	// ipv4Text is the FAQ answer's price of an additional IPv4 address, in EUR per month.
	ipv4Text = regexp.MustCompile(`Additional IPv4 addresses cost €\s*([0-9]+(?:\.[0-9]+)?) per IP per month`)
)

// faq is a schema.org FAQPage; other JSON-LD types decode with no questions.
type faq struct {
	Type       string `json:"@type"`
	MainEntity []struct {
		Name           string `json:"name"`
		AcceptedAnswer struct {
			Text string `json:"text"`
		} `json:"acceptedAnswer"`
	} `json:"mainEntity"`
}

// faqScript returns the page's FAQPage JSON-LD script, or nil when it has none. Scripts that are not a JSON object, such as
// the page's Product array, are skipped.
func faqScript(page []byte) []byte {
	for _, m := range ldJSON.FindAllSubmatch(page, -1) {
		var f faq

		if err := json.Unmarshal(m[1], &f); err == nil && f.Type == faqPage {
			return m[0]
		}
	}

	return nil
}

// ipv4Price returns the monthly price in EUR of an additional IPv4 address as the VPS page's FAQ states it, failing with
// format_changed when the page has no FAQ or no answer states it.
func ipv4Price(page []byte) (string, error) {
	script := faqScript(page)

	if script == nil {
		return "", collector.Fail(collector.ClassFormat)
	}

	var f faq

	if err := json.Unmarshal(ldJSON.FindSubmatch(script)[1], &f); err != nil {
		return "", collector.Fail(collector.ClassFormat)
	}

	for _, q := range f.MainEntity {
		if amount := collector.FirstSubmatch(ipv4Text, q.AcceptedAnswer.Text); amount != "" {
			return amount, nil
		}
	}

	return "", collector.Fail(collector.ClassFormat)
}

// components returns the additional IPv4 address at its stated monthly price over collector.MonthHours, in every Cyprus data
// centre, as the VPS plans are sold in each.
func components(monthly string) ([]*model.CloudOffer, error) {
	pr, stated, pErr := monthlyPrice(monthly)

	if pErr != nil {
		return nil, pErr
	}

	o := &model.CloudOffer{
		Id:        provider + ":" + collector.Global + ":" + ipv4SKU + ":on_demand:" + ipv4Qualifier,
		Provider:  provider,
		Region:    collector.Global,
		Sku:       ipv4SKU,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: model.Component_COMPONENT_IPV4,
		Pricing:   &model.CloudOffer_Price{Price: pr},
		Attrs:     map[string]string{"stated_price": stated, "stated_unit": "month"},
		Source:    ID,
	}

	return collector.ExpandGlobal([]*model.CloudOffer{o}, regions()), nil
}
