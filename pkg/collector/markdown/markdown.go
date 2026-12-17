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

// Package markdown reads the tables of the Markdown pages collectors scrape.
package markdown

import (
	"regexp"
	"strings"
)

var (
	sup      = regexp.MustCompile(`(?s)<sup>.*?</sup>`)
	caret    = regexp.MustCompile(`\^[^^]+\^`)
	tag      = regexp.MustCompile(`<[^>]*>`)
	link     = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	emphasis = strings.NewReplacer("*", "", "`", "", `\`, "")
)

// separator is what a separator row is made of besides its pipes.
const separator = "-: "

// Table is one Markdown table: a lowercase header and its body rows, with cells trimmed and cleaned as the Options of
// Tables say.
type Table struct {
	Header []string
	Rows   [][]string
	prefix bool
}

// options are what the Options given to Tables select.
type options struct {
	html        bool
	superscript bool
	markup      bool
	prefix      bool
}

// Option selects how Tables cleans cells and how Table.Column matches a header.
type Option func(*options)

// StripMarkup removes emphasis, code spans and escapes from cells: every '*', '`' and '\'.
func StripMarkup() Option {
	return func(o *options) { o.markup = true }
}

// StripHTML removes footnotes (<sup> elements) and other HTML tags from cells and replaces each link with its text. It
// applies before StripMarkup.
func StripHTML() Option {
	return func(o *options) { o.html = true }
}

// StripSuperscript removes superscripts written between carets, as Microsoft Learn's Markdown renders <sup> elements: the
// footnote mark of "Standard_D15_v2 ^1^" and the "^Count Units^" of a header. It applies before StripMarkup.
func StripSuperscript() Option {
	return func(o *options) { o.superscript = true }
}

// MatchPrefix makes Table.Column match a header that starts with a name, rather than one equal to it.
func MatchPrefix() Option {
	return func(o *options) { o.prefix = true }
}

// Tables splits Markdown into its tables. A table is a run of lines starting with '|': a header, a separator, then rows.
func Tables(md string, opts ...Option) []Table {
	var o options

	for _, opt := range opts {
		opt(&o)
	}

	var out []Table
	var cur *Table

	for _, line := range strings.Split(md, "\n") {
		line = strings.TrimSpace(line)

		if !strings.HasPrefix(line, "|") {
			cur = nil

			continue
		}

		cells := o.split(line)

		switch {
		case cur == nil:
			out = append(out, Table{Header: lower(cells), prefix: o.prefix})
			cur = &out[len(out)-1]
		case strings.Trim(strings.Join(cells, ""), separator) == "":
		default:
			cur.Rows = append(cur.Rows, cells)
		}
	}

	return out
}

// Column returns the index of the first header equal to one of names (or, with MatchPrefix, starting with one), ignoring
// case, or -1.
func (t Table) Column(names ...string) int {
	for i, h := range t.Header {
		for _, n := range names {
			n = strings.ToLower(n)

			if h == n || (t.prefix && strings.HasPrefix(h, n)) {
				return i
			}
		}
	}

	return -1
}

func (o options) split(line string) []string {
	parts := strings.Split(strings.Trim(line, "|"), "|")

	for i, p := range parts {
		if o.html {
			p = tag.ReplaceAllString(link.ReplaceAllString(sup.ReplaceAllString(p, ""), "$1"), " ")
		}

		if o.superscript {
			p = caret.ReplaceAllString(p, "")
		}

		if o.markup {
			p = emphasis.Replace(p)
		}

		parts[i] = strings.TrimSpace(p)
	}

	return parts
}

func lower(cells []string) []string {
	out := make([]string, len(cells))

	for i, c := range cells {
		out[i] = strings.ToLower(c)
	}

	return out
}
