// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package kql

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

// RetailCalendar is the CalendarHook an Engine uses when it has none set:
// for a measure with calendar: in countermark.yaml, it keeps the rows whose
// day is in the fiscal year, quarter, period or week the filters name, from
// the calendar table:
//
//	| where startofday(OrderDate) in ((RetailCalendar | where FiscalYear == 2025 and FiscalPeriod == 3 | project startofday(Day)))
//
// The conditions come from sqlm.CalendarFilter, as they do for SQL. A
// calendar has one row per day, and in() keeps each row of the measure's
// table once. A measure with no calendar, or filters that name no fiscal
// field, give no step.
func RetailCalendar(m sqlm.Measure, f map[string]string) (string, func(col string) bool, error) {
	cal, err := sqlm.CalendarFilter(m, f)
	if err != nil || cal == nil {
		return "", nil, err
	}
	key := sqlm.KeyDate(m)
	handled := func(col string) bool {
		for _, s := range []string{".fiscal_year", ".fiscal_quarter", ".fiscal_period", ".fiscal_week"} {
			if col == key+s {
				return true
			}
		}
		return false
	}
	return CalendarStep(cal), handled, nil
}

// CalendarStep writes a calendar filter as one pipeline step.
func CalendarStep(f *retailcal.Filter) string {
	var conds []string
	for _, c := range f.Conds {
		if c.From == c.To {
			conds = append(conds, fmt.Sprintf("%s == %d", Ident(c.Column), c.From))
		} else {
			conds = append(conds, fmt.Sprintf("%s between (%d .. %d)", Ident(c.Column), c.From, c.To))
		}
	}
	return "| where startofday(" + col(f.On) + ") in ((" + Table(f.Calendar.Table) + " | where " + strings.Join(conds, " and ") +
		" | project startofday(" + Ident(f.Calendar.Date) + ")))"
}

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

// RetailCalendar reads a group's calendar table and checks it, as the SQL
// engines do: a clean 4-4-5, 4-5-4 or 5-4-4 calendar of 52 and 53-week
// years, with a row for every day in the group's table. Each read is one
// query, checked by the guard first.
func (e *Engine) RetailCalendar(ctx context.Context, g *sqlm.Group) (*model.RetailCalendar, error) {
	c := g.Calendar
	if c == nil {
		return nil, errors.New("no calendar table")
	}
	t, err := e.Execute(ctx, CalendarQuery(*c))
	if err != nil {
		return nil, err
	}
	rows, err := retailcal.ParseRows(*c, t)
	if err != nil {
		return nil, err
	}
	rc, err := retailcal.Check(*c, rows)
	if err != nil {
		return nil, err
	}
	t, err = e.Execute(ctx, MissingCountQuery(g.Table, g.Date, *c))
	if err != nil {
		return nil, err
	}
	var n int64
	if len(t.Rows) == 1 && len(t.Rows[0]) == 1 {
		if v := t.Rows[0][0]; v.Num != nil {
			n = int64(*v.Num)
		} else if v.Text != "" {
			n, _ = strconv.ParseInt(strings.TrimSpace(v.Text), 10, 64)
		}
	}
	if n > 0 {
		t, err = e.Execute(ctx, MissingListQuery(g.Table, g.Date, *c, 5))
		if err != nil {
			return nil, err
		}
		first, err := retailcal.ParseList(t)
		if err != nil {
			return nil, err
		}
		return nil, &retailcal.Error{Reason: retailcal.MissingReason(g.Table, g.Date, *c, n, first) +
			" Countermark uses a calendar table only when it has every date."}
	}
	return rc, nil
}
