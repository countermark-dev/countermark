// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"fmt"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// KindReport marks a question written from a Power BI report visual.
const KindReport = "report"

// FilterWords words one value of a column the way a question says it:
// "in Lagos", "for Bikes", "for the Online channel", "in 2025".
func FilterWords(d model.Dimension, v string) string {
	col := strings.ToLower(d.Column)
	for _, w := range []string{"year", "quarter", "month", "date", "period"} {
		if strings.Contains(col, w) {
			return "in " + v
		}
	}
	return filterFor(d, v)
}

// MeasureQuestion writes a question about one measure with the filters
// already worded: "What was net sales in Lagos in 2025?". The second
// phrasing is the short form: "Net sales in Lagos in 2025?". With no
// filters the question asks for the overall value.
func MeasureQuestion(m model.Measure, filters []string) []string {
	s := Spoken(m)
	f := strings.TrimSpace(strings.Join(filters, " "))
	if f == "" {
		f = "overall"
	}
	if m.Unit == model.UnitCount {
		n := countedThing(s)
		return []string{fmt.Sprintf("How many %s were there %s?", n, f), fmt.Sprintf("%s %s?", capFirst(s), f)}
	}
	if isPluralMeasure(s) {
		return []string{fmt.Sprintf("What were %s %s?", s, f), fmt.Sprintf("%s %s?", capFirst(s), f)}
	}
	return []string{fmt.Sprintf("What was %s %s?", the(s), f), fmt.Sprintf("%s %s?", capFirst(s), f)}
}
