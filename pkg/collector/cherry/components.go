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

package cherry

import (
	"bytes"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The plans API prices no storage, traffic or IP address, so those come from Cherry Servers' web pages and product docs.
// The web pages render prices in a currency the visitor picks: each amount is an element carrying both, as
// data-currency-EUR and data-currency-USD attributes, and the EUR one is read. The product docs (the Markdown each docs page
// serves at its .md URL) state prices in EUR.
//
//   - Elastic Block Storage: the pricing page's "From €0.066 / GB / mo", and the region its docs say it is "currently
//     available only for bare-metal dedicated servers located in" (the Lithuania - Siauliai data center region). Cherry
//     Servers sells one volume type, on HDD.
//   - Internet egress: traffic beyond each plan's included allowance is bought as additional traffic, "€0.50 / TB" on the
//     bandwidth plans page; the bandwidth docs price it "for servers in the Asia-Pacific region" (servers "located in
//     Singapore and Tokyo") at "€1.69/TB".
//   - IPv4: a Floating IP, "Price €0.003 / hr" on its page, which its docs say is "available for all server types in every
//     region". Public IP subnets are priced per subnet, not per address, and are left out.
const (
	pricingPageURL = "https://www.cherryservers.com/pricing"
	ebsDocsURL     = "https://www.cherryservers.com/knowledge/docs/storage/elastic-block-storage.md"
	bandwidthURL   = "https://www.cherryservers.com/network/bandwidth-plans"
	trafficDocsURL = "https://www.cherryservers.com/knowledge/docs/usage-billing/bandwidth-plans.md"
	floatingURL    = "https://www.cherryservers.com/network/floating-ip"
	floatingDocURL = "https://www.cherryservers.com/knowledge/docs/networking/ip-addressing/floating-ip.md"
	maxPageBytes   = 4 << 20
	// eurAttr is the attribute of a rendered amount that holds it in EUR.
	eurAttr = "data-currency-EUR"
	// everyRegion is the floating IP docs' statement that every region sells floating IPs.
	everyRegion = "available for all server types in every region"
	// trafficAllowance is the free egress of every plan: each "includes a bandwidth and traffic plan", per the bandwidth docs.
	trafficAllowance = "included with each plan"
	ebsSku           = "elastic-block-storage"
	egressSku        = "internet"
	floatingSku      = "floating-ip"
)

// componentURLs are the pages the components are read from, in request order.
var componentURLs = []string{pricingPageURL, ebsDocsURL, bandwidthURL, trafficDocsURL, floatingURL, floatingDocURL}

var (
	// ebsPrice is the pricing page's Elastic Block Storage price per GB-month, after the card's tagline.
	ebsPrice = regexp.MustCompile(`Elastic Block Storage [^€]{0,80}?€ ?([0-9]+(?:\.[0-9]+)?) / GB / mo\b`)
	// ebsRegion is the EBS docs' statement of where EBS is sold: "located in the Lithuania - Siauliai data center region".
	ebsRegion = regexp.MustCompile(`available only for [^.]*? located in the ([^.]+?) data center region`)
	// trafficPrice is the bandwidth plans page's price of additional traffic.
	trafficPrice = regexp.MustCompile(`add extra traffic for only € ?([0-9]+(?:\.[0-9]+)?) / TB\b`)
	// apacPrice and apacCities are the bandwidth docs' price of additional traffic in Asia-Pacific and the cities it applies to.
	apacPrice  = regexp.MustCompile(`Additional traffic for servers in the Asia-Pacific region can be ordered for € ?([0-9]+(?:\.[0-9]+)?) ?/ ?TB\b`)
	apacCities = regexp.MustCompile(`servers located in ([^.]+?) have separate traffic limits`)
	// citySeparator splits a list of cities: "Singapore and Tokyo", "Singapore, Tokyo and Osaka".
	citySeparator = regexp.MustCompile(`\s*,\s*(?:and\s+)?|\s+and\s+`)
	// floatingPrice is the floating IP page's price per hour.
	floatingPrice = regexp.MustCompile(`\bPrice € ?([0-9]+(?:\.[0-9]+)?) / hr\b`)
)

// gibPerGB and gibPerTB convert a price per GB or per TB to one per GiB: a GiB is 1.073741824 GB.
var (
	gibPerGB = big.NewRat(int64(collector.GiB), int64(collector.GB))
	gibPerTB = big.NewRat(int64(collector.GiB), int64(collector.TB))
)

// location is a region a plan is sold in, with its location as the API names it ("Japan, Tokyo").
type location struct {
	code     string
	location string
}

// components returns the Elastic Block Storage records of the regions its docs name, and the egress and floating IP records
// of every region in regions. pages holds the body of each of componentURLs.
func components(pages map[string][]byte, regions []location) ([]*model.CloudOffer, error) {
	text := map[string]string{}

	for _, u := range componentURLs {
		t, tErr := pageText(pages[u], strings.HasSuffix(u, ".md"))

		if tErr != nil {
			return nil, tErr
		}

		text[u] = t
	}

	out, sErr := ebsOffers(text[pricingPageURL], text[ebsDocsURL], regions)

	if sErr != nil {
		return nil, sErr
	}

	egress, eErr := egressOffers(text[bandwidthURL], text[trafficDocsURL], regions)

	if eErr != nil {
		return nil, eErr
	}

	ips, iErr := floatingOffers(text[floatingURL], text[floatingDocURL], regions)

	if iErr != nil {
		return nil, iErr
	}

	return append(append(out, egress...), ips...), nil
}

// ebsOffers returns an Elastic Block Storage record per region the docs say sell it: the price per GB-month, per GiB, over
// collector.MonthHours. It fails with format_changed when the price or the region statement is missing, or the statement
// names no region the plans list.
func ebsOffers(pricingPage string, docs string, regions []location) ([]*model.CloudOffer, error) {
	stated := collector.FirstSubmatch(ebsPrice, pricingPage)
	price, pErr := positive(stated)
	where := strings.ToLower(collector.FirstSubmatch(ebsRegion, docs))

	if pErr != nil || where == "" {
		return nil, collector.Fail(collector.ClassFormat)
	}

	amount := collector.MonthlyToHourly(new(big.Rat).Mul(price, gibPerGB))
	attrs := map[string]string{"storage_type": "block", "stated_price": stated, "stated_unit": "GB-month"}
	var out []*model.CloudOffer

	for _, r := range regions {
		// A region's code is its country and city, lt-siauliai; the docs name the city.
		_, city, _ := strings.Cut(r.code, "-")

		if city != "" && strings.Contains(where, city) {
			out = append(out, component(r.code, ebsSku, "storage_gib", model.Component_COMPONENT_STORAGE_GIB, model.ResourceClass_RESOURCE_CLASS_BAREMETAL, amount, attrs))
		}
	}

	if len(out) == 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return out, nil
}

// egressOffers returns an internet egress record per region: the Asia-Pacific price of additional traffic in the regions
// located in the cities the bandwidth docs name, the bandwidth plans page's elsewhere, per TB, per GiB. It fails with
// format_changed when a price or the Asia-Pacific cities are missing, or a city matches no region.
func egressOffers(bandwidthPage string, docs string, regions []location) ([]*model.CloudOffer, error) {
	standard, apac := collector.FirstSubmatch(trafficPrice, bandwidthPage), collector.FirstSubmatch(apacPrice, docs)
	cities := citySeparator.Split(collector.FirstSubmatch(apacCities, docs), -1)
	inAPAC := map[string]bool{}

	for _, city := range cities {
		matched := false

		for _, r := range regions {
			if city != "" && (r.location == city || strings.HasSuffix(r.location, ", "+city)) {
				inAPAC[r.code], matched = true, true
			}
		}

		if !matched {
			return nil, collector.Fail(collector.ClassFormat)
		}
	}

	var out []*model.CloudOffer

	for _, r := range regions {
		stated := standard

		if inAPAC[r.code] {
			stated = apac
		}

		price, pErr := positive(stated)

		if pErr != nil {
			return nil, pErr
		}

		amount, fErr := decimal.Format(price.Mul(price, gibPerTB), stated)

		if fErr != nil {
			return nil, collector.Fail(collector.ClassParse)
		}

		attrs := map[string]string{"stated_price": stated, "stated_unit": "TB", "free_allowance": trafficAllowance}
		o := component(r.code, egressSku, "egress_gib", model.Component_COMPONENT_EGRESS_GIB, model.ResourceClass_RESOURCE_CLASS_VM, amount, attrs)
		o.GetPrice().Unit = model.PriceUnit_PRICE_UNIT_GIB
		out = append(out, o)
	}

	return out, nil
}

// floatingOffers returns a floating IP record per region, at its hourly price as stated. It fails with format_changed when
// the price is missing or the docs no longer say every region sells floating IPs.
func floatingOffers(page string, docs string, regions []location) ([]*model.CloudOffer, error) {
	stated := collector.FirstSubmatch(floatingPrice, page)

	if _, pErr := positive(stated); pErr != nil || !strings.Contains(docs, everyRegion) {
		return nil, collector.Fail(collector.ClassFormat)
	}

	amount, nErr := decimal.Normalize(stated)

	if nErr != nil {
		return nil, collector.Fail(collector.ClassParse)
	}

	out := make([]*model.CloudOffer, 0, len(regions))

	for _, r := range regions {
		out = append(out, component(r.code, floatingSku, "ipv4", model.Component_COMPONENT_IPV4, model.ResourceClass_RESOURCE_CLASS_VM, amount, nil))
	}

	return out, nil
}

// regionsOf returns the regions the plans list, by code, sorted.
func regionsOf(plans []plan) []location {
	var out []location

	for _, p := range plans {
		for _, r := range p.Regions {
			code := strings.ToLower(r.Slug)

			if code != "" && !slices.ContainsFunc(out, func(l location) bool { return l.code == code }) {
				out = append(out, location{code: code, location: r.Location})
			}
		}
	}

	slices.SortFunc(out, func(a, b location) int { return strings.Compare(a.code, b.code) })

	return out
}

// component builds a component record of an amount per hour (egressOffers sets its own unit, per GiB).
func component(region string, sku string, qualifier string, part model.Component, class model.ResourceClass, amount string, attrs map[string]string) *model.CloudOffer {
	o := &model.CloudOffer{
		Id:        provider + ":" + region + ":" + sku + ":on_demand:" + qualifier,
		Provider:  provider,
		Region:    region,
		Sku:       sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     class,
		Component: part,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: model.PriceUnit_PRICE_UNIT_HOUR, Currency: currency, Amount: amount}},
		Attrs:     map[string]string{},
		Source:    ID,
	}

	for k, v := range attrs {
		o.Attrs[k] = v
	}

	return o
}

// positive parses a positive stated price, failing with format_changed when it is missing or not positive.
func positive(s string) (*big.Rat, error) {
	r, pErr := decimal.Parse(s)

	if pErr != nil || r.Sign() <= 0 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	return r, nil
}

// pageText returns a page's text with its white space collapsed: a Markdown page as it is, an HTML page's text outside
// scripts and styles, with each rendered amount in EUR.
func pageText(page []byte, markdown bool) (string, error) {
	if markdown {
		return strings.Join(strings.Fields(string(page)), " "), nil
	}

	doc, pErr := html.Parse(bytes.NewReader(page))

	if pErr != nil {
		return "", collector.Fail(collector.ClassDecode)
	}

	var b strings.Builder

	var walk func(*html.Node)

	walk = func(n *html.Node) {
		for c := range n.ChildNodes() {
			switch {
			case c.Type == html.TextNode:
				b.WriteString(c.Data + " ")
			case c.Type != html.ElementNode || c.DataAtom == atom.Script || c.DataAtom == atom.Style:
			case hasAttr(c, eurAttr):
				b.WriteString(attr(c, eurAttr) + " ")
			default:
				walk(c)
			}
		}
	}

	walk(doc)

	return strings.Join(strings.Fields(b.String()), " "), nil
}

// hasAttr reports whether n has the attribute key; attr returns its value.
func hasAttr(n *html.Node, key string) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == strings.ToLower(key) })
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == strings.ToLower(key) {
			return a.Val
		}
	}

	return ""
}
