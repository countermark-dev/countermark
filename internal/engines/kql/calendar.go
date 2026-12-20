// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package kql

import (
	"strconv"
	"strings"

	"github.com/countermark-dev/countermark/internal/retailcal"
)

// CalendarQuery reads the calendar's shape in KQL, with the columns in the
// order retailcal.ParseRows reads: the fiscal fields, then the first and
// last day, the rows and the different days in each group. count_distinct
// is exact, where dcount is an estimate.
func CalendarQuery(s retailcal.Spec) string {
	var by []string
	names := []string{"countermark_y", "countermark_q", "countermark_p", "countermark_w"}
	var order []string
	for i, c := range []string{s.Year, s.Quarter, s.Period, s.Week} {
		if c == "" {
			continue
		}
		by = append(by, names[i]+" = "+Ident(c))
		order = append(order, names[i]+" asc")
	}
	day := "startofday(" + Ident(s.Date) + ")"
	return Table(s.Table) + " | summarize countermark_first = min(" + day + "), countermark_last = max(" + day +
		"), countermark_n = count(), countermark_d = count_distinct(" + day + ") by " + strings.Join(by, ", ") +
		" | sort by " + strings.Join(order, ", ") + " | take " + strconv.Itoa(retailcal.Limit+1)
}

// missingDays is the days of date in table with no row in the calendar.
func missingDays(table, date string, s retailcal.Spec) string {
	return Table(table) + " | where isnotnull(" + Ident(date) + ") | summarize by countermark_day = startofday(" + Ident(date) +
		") | where countermark_day !in ((" + Table(s.Table) + " | project startofday(" + Ident(s.Date) + ")))"
}

// MissingCountQuery counts the days of date in table with no row in the
// calendar.
func MissingCountQuery(table, date string, s retailcal.Spec) string {
	return missingDays(table, date, s) + " | summarize countermark_n = count()"
}

// MissingListQuery lists the first n of those days.
func MissingListQuery(table, date string, s retailcal.Spec, n int) string {
	return missingDays(table, date, s) + " | sort by countermark_day asc | take " + strconv.Itoa(n)
}
