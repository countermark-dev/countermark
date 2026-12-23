// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/countermark-dev/countermark/internal/model"
)

// KindDashboard is a question about a number a dashboard shows.
const KindDashboard = "dashboard"

// Skipped counts what a source read but couldn't turn into tests, for one
// reason: "3 widgets: parameter with no saved value". A source that names
// each thing it skipped, like a report visual, sets Item and a Count of 1.
type Skipped struct {
	Source string `json:"source"`
	What   string `json:"what"` // what was skipped, in the singular: "widget"
	// Item names the one thing skipped: "page Overview, visual Sales by month".
	Item   string `json:"item,omitempty"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Skipper is a source that leaves some of what it reads out, and says why.
// gen and doctor show the counts.
type Skipper interface {
	Skips() []Skipped
}

// SkipSummary writes skip counts in one line, most common reason first:
// "3 widgets skipped: no number to ask about (2), parameter with no saved value (1)".
func SkipSummary(skips []Skipped) string {
	if len(skips) == 0 {
		return ""
	}
	// One entry per reason: a source that names each item has one entry
	// for each, each with a count of 1.
	var s []Skipped
	at := map[string]int{}
	for _, k := range skips {
		if i, ok := at[k.Reason]; ok {
			s[i].Count += k.Count
			continue
		}
		at[k.Reason] = len(s)
		k.Item = ""
		s = append(s, k)
	}
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].Count != s[j].Count {
			return s[i].Count > s[j].Count
		}
		return s[i].Reason < s[j].Reason
	})
	total := 0
	var parts []string
	for _, k := range s {
		total += k.Count
		parts = append(parts, fmt.Sprintf("%s (%d)", k.Reason, k.Count))
	}
	what := s[0].What
	if what == "" {
		what = "item"
	}
	if total != 1 {
		what = pluralNoun(what)
	}
	return fmt.Sprintf("%d %s skipped: %s", total, what, strings.Join(parts, ", "))
}

// DashFilter is a filter on a dashboard number: a column, or a parameter,
// and the values it keeps.
type DashFilter struct {
	Column string
	Values []string
}

// DashboardNumber words a question about one number on a dashboard, from
// the dashboard's own names: "What was the total amount in West in 2025?",
// "How many orders were there in West?".
func DashboardNumber(measure string, count bool, filters []DashFilter) string {
	unit := model.Unit("")
	if count {
		unit = model.UnitCount
	}
	w := wordsFor(model.Measure{Name: measure, Unit: unit})
	m := w.name
	fs := dashFilters(filters)
	if w.count && w.thing != "" && (w.thing != lowerWords(Spoken(model.Measure{Name: measure})) || isPluralMeasure(w.thing)) {
		return fmt.Sprintf("How many %s were there%s?", w.thing, fs)
	}
	if w.count && w.thing == "" {
		return fmt.Sprintf("What was the count%s?", fs)
	}
	verb := "was"
	if isPluralMeasure(m) {
		verb = "were"
	}
	return fmt.Sprintf("What %s %s%s?", verb, the(m), fs)
}

// DashboardTop words a ranked list from a chart or table: "Which 3
// categories had the highest total amount in West?".
func DashboardTop(n int, things, measure string, filters []DashFilter) string {
	return fmt.Sprintf("Which %d %s had the highest %s%s?", n, things, Spoken(model.Measure{Name: measure}), dashFilters(filters))
}

// DashboardThings names the members of a grouping field in the plural,
// from its display name or its column: "category" is "categories",
// "o_orderpriority" is "order priorities".
func DashboardThings(label string) string {
	return plural(model.Dimension{Column: HumanLabel(label)})
}

// HumanLabel writes a column name the way people say it. A name with a
// space in it is a display name someone wrote, and is kept. Otherwise a
// short table prefix is dropped (o_orderpriority, c_name), the words are
// split at underscores, dashes and capitals, run-together words are split
// where every part is a known word (orderpriority is order priority), and
// a few short forms are spelled out (cust is customer). It is the same for
// the same name every time.
func HumanLabel(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, " \t") {
		return name
	}
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '-' || r == '.' })
	if len(parts) > 1 && len(parts[0]) <= 2 && !keepPrefix[strings.ToLower(parts[0])] && isLetters(parts[0]) {
		parts = parts[1:]
	}
	var words []string
	for _, p := range parts {
		for _, w := range camelWords(p) {
			lw := strings.ToLower(w)
			if isAcronym(w) && !knownWords[lw] {
				words = append(words, w)
				continue
			}
			for _, x := range splitKnown(lw) {
				if long, ok := shortForms[x]; ok {
					x = long
				}
				words = append(words, x)
			}
		}
	}
	if len(words) == 0 {
		return name
	}
	return strings.Join(words, " ")
}

// keepPrefix are short first words that are words, not table prefixes.
var keepPrefix = map[string]bool{"is": true, "id": true, "no": true, "to": true, "at": true, "on": true, "in": true,
	"by": true, "of": true, "up": true, "fy": true, "us": true, "uk": true, "eu": true, "tv": true, "pc": true}

// shortForms are spelled out in questions.
var shortForms = map[string]string{"cust": "customer", "qty": "quantity", "amt": "amount", "avg": "average",
	"num": "number", "desc": "description", "addr": "address", "dept": "department", "acct": "account",
	"acctbal": "account balance", "mfgr": "manufacturer", "supp": "supplier", "nbr": "number", "pct": "percent"}

// knownWords are the words a run-together column name is split into. Only
// names that split wholly into these are split.
var knownWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`account address amount avail available average balance brand category channel city
		clerk code comment commit container cost count country created customer cust date day delivery department
		description discount distance dropoff end extended fare first flag id item key last line market method mode
		month name nation number order part payment phone pickup price priority product profit qty quantity quarter
		rate receipt region retail return revenue sales segment ship size source start state status store supplier
		supply supp tax time total trip type unit updated user value week year zip`) {
		m[w] = true
	}
	return m
}()

func isLetters(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return s != ""
}

// camelWords splits orderPriority into order and Priority, and keeps
// runs of capitals together: customerID is customer and ID.
func camelWords(s string) []string {
	r := []rune(s)
	var out []string
	start := 0
	for i := 1; i < len(r); i++ {
		lowerToUpper := unicode.IsLower(r[i-1]) && unicode.IsUpper(r[i])
		acronymEnd := i+1 < len(r) && unicode.IsUpper(r[i-1]) && unicode.IsUpper(r[i]) && unicode.IsLower(r[i+1])
		if lowerToUpper || acronymEnd {
			out = append(out, string(r[start:i]))
			start = i
		}
	}
	return append(out, string(r[start:]))
}

// splitKnown splits a run-together lower-case word into known words, in
// the fewest parts, or returns it whole when it doesn't split wholly.
func splitKnown(w string) []string {
	if knownWords[w] || !isLetters(w) || len(w) > 40 {
		return []string{w}
	}
	n := len(w)
	// best[i] is the fewest words for w[i:]; next[i] where the first ends.
	best, next := make([]int, n+1), make([]int, n+1)
	for i := n - 1; i >= 0; i-- {
		best[i] = -1
		for j := n; j >= i+2; j-- { // longer first word wins a tie
			if knownWords[w[i:j]] && best[j] >= 0 && (best[i] < 0 || best[j]+1 < best[i]) {
				best[i], next[i] = best[j]+1, j
			}
		}
	}
	if best[0] < 2 {
		return []string{w}
	}
	var out []string
	for i := 0; i < n; i = next[i] {
		out = append(out, w[i:next[i]])
	}
	return out
}

// isCode reports whether a filter value is a short code, like F or P1, that
// reads as nothing on its own: the question names its field instead.
func isCode(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || len([]rune(v)) > 3 || strings.ContainsAny(v, " \t") {
		return false
	}
	for _, r := range v {
		if unicode.IsLower(r) {
			return false
		}
	}
	return true
}

// dashFilters words filters, with a space in front: " in West in 2025".
// Dates and years come last, the way people say them.
func dashFilters(filters []DashFilter) string {
	f := append([]DashFilter(nil), filters...)
	sort.SliceStable(f, func(i, j int) bool { return !isDateWord(f[i].Column) && isDateWord(f[j].Column) })
	var b strings.Builder
	for _, x := range f {
		if len(x.Values) == 0 {
			continue
		}
		col := HumanLabel(x.Column)
		d := model.Dimension{Column: col, Noun: strings.ToLower(col)}
		b.WriteString(" ")
		switch {
		case isDateWord(col):
			b.WriteString("in " + strings.Join(x.Values, " or "))
		case !isPlace(d) && allCodes(x.Values):
			// "with order status F": a code alone says nothing.
			b.WriteString("with " + Spoken(model.Measure{Name: col}) + " " + strings.Join(x.Values, " or "))
		case len(x.Values) == 1:
			b.WriteString(filterFor(d, x.Values[0]))
		default:
			b.WriteString(prepFor(d) + " " + strings.Join(x.Values, " or "))
		}
	}
	return b.String()
}

func allCodes(vs []string) bool {
	for _, v := range vs {
		if !isCode(v) {
			return false
		}
	}
	return len(vs) > 0
}

func isDateWord(col string) bool {
	l := strings.ToLower(col)
	for _, w := range []string{"year", "quarter", "month", "date", "day", "week", "period"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}
