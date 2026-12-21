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

package gcp

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/dc3-network/resource-pricing/pkg/collector"
	"github.com/dc3-network/resource-pricing/pkg/decimal"
	"github.com/dc3-network/resource-pricing/pkg/model"
)

// Block storage, internet egress and IPv4 prices come from the disk and network pricing pages, which embed their tables as
// the category pages do (see page.go). A price cell is either one price or, when the price is tiered, a list of tiers, each
// its bounds and its price ("1 gibibyte to 1,024 gibibyte", "$0.12 / 1 gibibyte, per 1 month / account"):
//
//	cell: [1, 1, null, [null, [null, "$0.000136986 / 1 gibibyte hour"]], 1]
//	cell: [1, 1, null, null, 1, null, [[tier, ...]]]
//	tier: [[null, [null, "0 gibibyte to 1 gibibyte"]], [null, [null, "$0.00 (Free) / 1 gibibyte, per 1 month / account"]]]
//
// A table's notes (its third element) can hold a "Free Tier" list, which states an allowance its tiers do not show.
//
//   - Disks: the "Persistent Disk and Hyperdisk pricing" table, per region, hourly ([3]) and monthly ([2]) views: each disk
//     type's "<type> provisioned space" per GiB per hour, as stated (Google's hourly figure is its monthly price over 730
//     hours, rounded, and is the one read, as for machine types). Standard PD is tiered in some regions, its first 30 GiB-months
//     free. IOPS and throughput charges, storage pools, snapshots and images are left out.
//   - Egress: the Premium Tier "internet-egress" table, per region and destination ("Network (data transfer out) TO Europe (per
//     GiB in USD)"), and the Standard Tier table ("Standard Tier Price", priced by source region only), both tiered per GiB
//     per month. The Standard Tier's free 200 GiB is stated in its note alone.
//   - IPv4: "Static and ephemeral IP addresses in use on standard VM instances", one global hourly price; an address on a Spot
//     VM, an unused static address and Cloud NAT addresses are left out.
const (
	diskPath    = "/compute/disks-image-pricing"
	diskURL     = site + diskPath
	networkPath = "/vpc/network-pricing"
	networkURL  = site + networkPath
	// maxComponentPageBytes bounds the disk and network pages with headroom; each is about 2.2 MB.
	maxComponentPageBytes = 32 << 20
	diskTable             = "persistent-disk-and-hyperdisk-pricing"
	standardEgressItem    = "Standard Tier Price"
	ipv4Item              = "Static and ephemeral IP addresses in use on standard VM instances"
	ipv4SKU               = "external-ip"
	unitGiBHour           = "gibibyte hour"
	unitGiB               = "gibibyte"
	unitHour              = "hour"
)

var (
	diskSpace = regexp.MustCompile(`^(.+) provisioned space$`)
	egressTo  = regexp.MustCompile(`^Network \(data transfer out\) TO (.+) \(per GiB in USD\)$`)
	// componentPrice is a price cell or tier: "$0.000136986 / 1 gibibyte hour", "$0.00 (Free) / 1 gibibyte, per 1 month /
	// account", "$0.005 / 1 hour, per 1 month / account"; its groups are the amount, the unit and the period.
	componentPrice = regexp.MustCompile(`^\$\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(?:\(Free\)\s*)?/\s*1 (gibibyte hour|gibibyte|hour)(?:,\s*(per 1 month / account))?$`)
	// tierBounds is a tier's bounds, "1 gibibyte to 1,024 gibibyte" or "10,240 gibibyte and above" (egress), "0 gibibyte month
	// to 30 gibibyte month" (disks); its groups are the start, its unit and the end.
	tierBounds   = regexp.MustCompile(`^([0-9][0-9,]*) (gibibyte(?: month)?)(?: to ([0-9][0-9,]*) gibibyte(?: month)?| and above)$`)
	freeTierNote = regexp.MustCompile(`(?s)<p>\s*Free Tier\s*</p>\s*<ul>\s*<li>(.*?)</li>`)
	slugNoise    = regexp.MustCompile(`[^a-z0-9]+`)
)

// knownDiskTypes are the disk types the disk table prices today, as of December 2026; each must be read.
var knownDiskTypes = []string{"hyperdisk-balanced", "hyperdisk-balanced-high-availability", "hyperdisk-extreme", "hyperdisk-ml", "hyperdisk-throughput", "pd-balanced", "pd-extreme", "pd-ssd", "pd-standard", "regional-pd-balanced", "regional-pd-ssd", "regional-pd-standard"}

// part is one component price of a region, or of collector.Global, as read from a page.
type part struct {
	region    string
	component model.Component
	sku       string
	qualifier string
	amount    string
	attrs     map[string]string
}

// tier is one tier of a price cell, or the whole of an untiered one (without bounds).
type tier struct {
	bounds    string
	from      string
	to        string
	boundUnit string
	amount    string
	unit      string
	period    string
}

// parseComponents reads the component prices of a disk or network pricing page. A page without embedded data has none; a
// price that is no longer read as intended fails with format_changed.
func parseComponents(b []byte) ([]part, error) {
	var parts []part

	for _, s := range dataStart.FindAllIndex(b, -1) {
		sErr := scanTables(b[s[1]:], func(t table) error {
			found, rErr := readComponentTable(t, nil)

			if rErr != nil {
				return rErr
			}

			parts = append(parts, found...)

			return nil
		})

		if sErr != nil {
			return nil, sErr
		}
	}

	return parts, nil
}

// readComponentTable reads the parts of every entry of a table; keep, when set, is passed each entry with its parts.
func readComponentTable(t table, keep func(raw json.RawMessage, parts []part)) ([]part, error) {
	note := ""

	if len(t.fields) > 2 {
		note = tableNote(t.fields[2])
	}

	var parts []part

	for _, raw := range t.entries {
		found, rErr := readComponentEntry(t.title, note, raw)

		if rErr != nil {
			return nil, rErr
		}

		if keep != nil {
			keep(raw, found)
		}

		parts = append(parts, found...)
	}

	return parts, nil
}

// tableNote returns the first item of the "Free Tier" list in a table's notes, as text, or "".
func tableNote(raw json.RawMessage) string {
	var notes any

	if err := json.Unmarshal(raw, &notes); err != nil {
		return ""
	}

	for _, s := range texts(notes) {
		if m := freeTierNote.FindStringSubmatch(s); m != nil {
			return plain(m[1])
		}
	}

	return ""
}

// texts returns every string within v, a decoded JSON value, in order.
func texts(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string

		for _, e := range x {
			out = append(out, texts(e)...)
		}

		return out
	}

	return nil
}

// readComponentEntry reads one region and view of a table: the parts its rows price, in its region (collector.Global for
// "global"). Monthly views and entries of no region are not read.
func readComponentEntry(title string, note string, raw json.RawMessage) ([]part, error) {
	fields := items(raw)

	if len(fields) < 3 || monthly(fields) {
		return nil, nil
	}

	label := unquote(fields[2])
	region := regionCode(label)

	if label == collector.Global {
		region = collector.Global
	}

	if region == "" {
		return nil, nil
	}

	var parts []part

	for _, row := range items(fields[1]) {
		cells := items(nth(row, 0))

		if len(cells) < 2 {
			continue
		}

		found, rErr := readComponentRow(region, title, note, plain(textAt(cells[0], 3, 1, 1)), cells[1])

		if rErr != nil {
			return nil, rErr
		}

		parts = append(parts, found...)
	}

	return parts, nil
}

// readComponentRow returns the parts of a row by its item; a row of another item has none.
func readComponentRow(region string, title string, note string, item string, cell json.RawMessage) ([]part, error) {
	sku := ""
	attrs := map[string]string{}

	switch dest := collector.FirstSubmatch(egressTo, item); {
	case title == diskTable && diskSpace.MatchString(item):
		return storageParts(region, diskType(collector.FirstSubmatch(diskSpace, item)), cell)
	case dest != "":
		sku = "internet-premium-" + slug(dest)
		attrs["network_tier"] = "premium"
		attrs["destination"] = dest
	case item == standardEgressItem:
		sku = "internet-standard"
		attrs["network_tier"] = "standard"
	case item == ipv4Item:
		return ipv4Parts(region, note, cell)
	default:
		return nil, nil
	}

	return egressParts(region, sku, attrs, note, cell)
}

// storageParts returns the price per GiB per hour of a disk type: its one paid tier, with any free tier as its allowance.
func storageParts(region string, sku string, cell json.RawMessage) ([]part, error) {
	free, paid, pErr := pricedTiers(cell, unitGiBHour, "")

	if pErr != nil || len(paid) > 1 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	if len(paid) == 0 {
		return nil, nil
	}

	attrs := map[string]string{"storage_type": "block"}

	if free != "" {
		attrs["free_allowance"] = free
	}

	return []part{{region: region, component: model.Component_COMPONENT_STORAGE_GIB, sku: sku, qualifier: "storage_gib", amount: paid[0].amount, attrs: attrs}}, nil
}

// egressParts returns one part per paid tier, per GiB as stated: qualifier egress_gib.from-<start>gib, with the tier's bounds
// in GiB per month, as stated; an untiered price is egress_gib.
func egressParts(region string, sku string, attrs map[string]string, note string, cell json.RawMessage) ([]part, error) {
	free, paid, pErr := pricedTiers(cell, unitGiB, note)

	if pErr != nil {
		return nil, pErr
	}

	if free != "" {
		attrs["free_allowance"] = free
	}

	parts := make([]part, 0, len(paid))

	for _, t := range paid {
		p := part{region: region, component: model.Component_COMPONENT_EGRESS_GIB, sku: sku, qualifier: "egress_gib", amount: t.amount, attrs: maps.Clone(attrs)}

		// Tiers are bounded in GiB transferred per month.
		if t.bounds != "" {
			if t.boundUnit != unitGiB {
				return nil, collector.Fail(collector.ClassFormat)
			}

			p.qualifier += ".from-" + t.from + "gib"
			p.attrs["tier_from_gib"] = t.from

			if t.to != "" {
				p.attrs["tier_to_gib"] = t.to
			}
		}

		parts = append(parts, p)
	}

	return parts, nil
}

// ipv4Parts returns the price of one address per hour, as stated.
func ipv4Parts(region string, note string, cell json.RawMessage) ([]part, error) {
	free, paid, pErr := pricedTiers(cell, unitHour, note)

	if pErr != nil || len(paid) != 1 {
		return nil, collector.Fail(collector.ClassFormat)
	}

	attrs := map[string]string{}

	if free != "" {
		attrs["free_allowance"] = free
	}

	return []part{{region: region, component: model.Component_COMPONENT_IPV4, sku: ipv4SKU, qualifier: "ipv4", amount: paid[0].amount, attrs: attrs}}, nil
}

// pricedTiers reads a price cell whose prices are in unit: the free allowance, as its free tier states it (bounds and period,
// "0 gibibyte to 1 gibibyte, per 1 month / account"), else note; and the paid tiers. A cell without a price ("N/A") has
// neither; a price or bounds not read as intended, or in another unit, fails with format_changed.
func pricedTiers(cell json.RawMessage, unit string, note string) (string, []tier, error) {
	tiers, tErr := cellTiers(cell)

	if tErr != nil {
		return "", nil, tErr
	}

	free := ""
	var paid []tier

	for _, t := range tiers {
		if t.unit != unit {
			return "", nil, collector.Fail(collector.ClassFormat)
		}

		if decimal.Positive(t.amount) {
			paid = append(paid, t)

			continue
		}

		free = strings.Join(slices.DeleteFunc([]string{t.bounds, t.period}, func(s string) bool { return s == "" }), ", ")
	}

	if free == "" && len(paid) > 0 {
		free = note
	}

	return free, paid, nil
}

// cellTiers returns the tiers of a price cell, or the cell's one price as a tier without bounds. A cell that states no price
// has none.
func cellTiers(cell json.RawMessage) ([]tier, error) {
	listed := items(nth(nth(cell, 6), 0))

	if len(listed) == 0 {
		text := plain(textAt(cell, 3, 1, 1))

		if !strings.Contains(text, "$") {
			return nil, nil
		}

		t, ok := parseTier("", text)

		if !ok {
			return nil, collector.Fail(collector.ClassFormat)
		}

		return []tier{t}, nil
	}

	tiers := make([]tier, 0, len(listed))

	for _, raw := range listed {
		t, ok := parseTier(plain(textAt(raw, 0, 1, 1)), plain(textAt(raw, 1, 1, 1)))

		if !ok || t.bounds == "" {
			return nil, collector.Fail(collector.ClassFormat)
		}

		tiers = append(tiers, t)
	}

	return tiers, nil
}

// parseTier reads a tier's bounds ("" for none) and price.
func parseTier(bounds string, text string) (tier, bool) {
	m := componentPrice.FindStringSubmatch(text)

	if m == nil {
		return tier{}, false
	}

	amount, nErr := decimal.Normalize(strings.ReplaceAll(m[1], ",", ""))

	if nErr != nil {
		return tier{}, false
	}

	t := tier{bounds: bounds, amount: amount, unit: m[2], period: m[3]}

	if bounds == "" {
		return t, true
	}

	b := tierBounds.FindStringSubmatch(bounds)

	if b == nil {
		return tier{}, false
	}

	t.from, t.boundUnit, t.to = strings.ReplaceAll(b[1], ",", ""), b[2], strings.ReplaceAll(b[3], ",", "")

	return t, true
}

// diskType returns the disk type of a disk table row as Compute Engine names it: "Balanced" is pd-balanced, "Regional SSD"
// regional-pd-ssd, "Hyperdisk Balanced High Availability" hyperdisk-balanced-high-availability.
func diskType(name string) string {
	s := slug(name)

	switch {
	case strings.HasPrefix(s, "hyperdisk-"):
		return s
	case strings.HasPrefix(s, "regional-"):
		return "regional-pd-" + strings.TrimPrefix(s, "regional-")
	}

	return "pd-" + s
}

// slug returns s lowercase, with each run of other characters than letters and digits a hyphen.
func slug(s string) string {
	return strings.Trim(slugNoise.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// componentOfferOf returns the record of a part: per hour, but egress per GiB.
func componentOfferOf(p part) *model.CloudOffer {
	unit := model.PriceUnit_PRICE_UNIT_HOUR

	if p.component == model.Component_COMPONENT_EGRESS_GIB {
		unit = model.PriceUnit_PRICE_UNIT_GIB
	}

	return &model.CloudOffer{
		Id:        provider + ":" + p.region + ":" + p.sku + ":on_demand:" + p.qualifier,
		Provider:  provider,
		Region:    p.region,
		Sku:       p.sku,
		Kind:      model.OfferKind_OFFER_KIND_COMPONENT,
		Class:     model.ResourceClass_RESOURCE_CLASS_VM,
		Component: p.component,
		Pricing:   &model.CloudOffer_Price{Price: &model.Price{Model: model.PricingModel_PRICING_MODEL_ON_DEMAND, Unit: unit, Currency: currency, Amount: p.amount}},
		Attrs:     p.attrs,
		Source:    ID,
	}
}

// trimComponents keeps of a disk or network pricing page only the tables with component prices, reduced to the entries that
// have any (one view per region, about 200 KB a page), so the fixtures pass the sanity floors.
func trimComponents(body []byte) ([]byte, error) {
	var kept []json.RawMessage

	for _, s := range dataStart.FindAllIndex(body, -1) {
		sErr := scanTables(body[s[1]:], func(t table) error {
			var entries []json.RawMessage
			var labels []string

			_, rErr := readComponentTable(t, func(raw json.RawMessage, parts []part) {
				if len(parts) > 0 {
					entries = append(entries, raw)
					labels = append(labels, unquote(nth(raw, 2)))
				}
			})

			if rErr != nil || len(entries) == 0 {
				return rErr
			}

			// Re-encoding strings and values that were just decoded cannot fail.
			fields := slices.Clone(t.fields)
			fields[1], _ = json.Marshal(labels)
			fields[3], _ = json.Marshal(entries)
			trimmed, _ := json.Marshal(fields)
			kept = append(kept, trimmed)

			return nil
		})

		if sErr != nil {
			return nil, sErr
		}
	}

	data, mErr := json.Marshal(kept)

	if mErr != nil {
		return nil, mErr
	}

	return []byte("<!doctype html>\n<html><body>\n<script>AF_initDataCallback({key: 'ds:0', hash: '1', data:" + string(data) + ", sideChannel: {}});</script>\n</body></html>\n"), nil
}
