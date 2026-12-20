// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"fmt"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// KindDashboard is a question about a number a dashboard shows.
const KindDashboard = "dashboard"

// Skipped counts what a source read but couldn't turn into tests, for one
// reason: "3 widgets: parameter with no saved value".
type Skipped struct {
	Source string `json:"source"`
	What   string `json:"what"` // what was skipped, in the singular: "widget"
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
	s := append([]Skipped(nil), skips...)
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
	m := Spoken(model.Measure{Name: measure})
	fs := dashFilters(filters)
	if count {
		if thing := countedThing(m); thing != m || isPluralMeasure(m) {
			return fmt.Sprintf("How many %s were there%s?", thing, fs)
		}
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

// DashboardThings names the members of a grouping column in the plural:
// "category" is "categories", "sales_region" is "sales regions".
func DashboardThings(column string) string {
	return plural(model.Dimension{Column: spacedWords(column)})
}

func spacedWords(s string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("_", " ", "-", " ").Replace(s)), " ")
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
		col := spacedWords(x.Column)
		d := model.Dimension{Column: col, Noun: strings.ToLower(col)}
		b.WriteString(" ")
		switch {
		case isDateWord(col):
			b.WriteString("in " + strings.Join(x.Values, " or "))
		case len(x.Values) == 1:
			b.WriteString(filterFor(d, x.Values[0]))
		default:
			b.WriteString(prepFor(d) + " " + strings.Join(x.Values, " or "))
		}
	}
	return b.String()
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
