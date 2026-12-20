// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"fmt"
	"strconv"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// Relative period units.
const (
	PeriodMonth   = "month"
	PeriodQuarter = "quarter"
)

// PeriodStart is the first day of the period offset periods from the one
// that holds now: offset -1 with PeriodMonth is last month.
func PeriodStart(unit string, now time.Time, offset int) time.Time {
	m := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if unit == PeriodQuarter {
		m = m.AddDate(0, -((int(m.Month()) - 1) % 3), 0)
		return m.AddDate(0, 3*offset, 0)
	}
	return m.AddDate(0, offset, 0)
}

// PeriodKey names a period for storing: "2027-01", "2026-Q4".
func PeriodKey(unit string, start time.Time) string {
	if unit == PeriodQuarter {
		return fmt.Sprintf("%d-Q%d", start.Year(), (int(start.Month())-1)/3+1)
	}
	return start.Format("2006-01")
}

// PeriodLabel names a period for people: "January 2027", "Q4 2026".
func PeriodLabel(unit string, start time.Time) string {
	if unit == PeriodQuarter {
		return fmt.Sprintf("Q%d %d", (int(start.Month())-1)/3+1, start.Year())
	}
	return start.Format("January 2006")
}

// periodFilters filters a measure to one month or quarter. ok is false when
// the calendar has no column for that unit.
func periodFilters(cal *model.Calendar, unit string, start time.Time) (map[string]string, bool) {
	yearRef := cal.Table + "[" + cal.Year + "]"
	switch unit {
	case PeriodQuarter:
		if cal.Quarter == "" {
			return nil, false
		}
		q := (int(start.Month())-1)/3 + 1
		return map[string]string{yearRef: strconv.Itoa(start.Year()), cal.Table + "[" + cal.Quarter + "]": cal.QuarterValue(q)}, true
	case PeriodMonth:
		if cal.Month == "" {
			return nil, false
		}
		f := map[string]string{cal.Table + "[" + cal.Month + "]": cal.MonthValue(start)}
		if !cal.MonthHasYear() {
			f[yearRef] = strconv.Itoa(start.Year())
		}
		return f, true
	}
	return nil, false
}

// inData reports whether a period starts inside the calendar's data.
func inData(cal *model.Calendar, start time.Time) bool {
	return !start.Before(monthStart(cal.First)) && !start.After(monthStart(cal.Last))
}

// relativeAlternates are the periods either side of the asked one: the
// mistakes an agent makes when it counts "last month" from another date.
func relativeAlternates(cal *model.Calendar, measure, unit string, start time.Time) []model.Alternate {
	right := PeriodLabel(unit, start)
	var out []model.Alternate
	for _, d := range []int{-1, 1} {
		other := PeriodStart(unit, start, d)
		if !inData(cal, other) {
			continue
		}
		f, ok := periodFilters(cal, unit, other)
		if !ok {
			continue
		}
		out = append(out, model.Alternate{Cause: score.CausePeriod, Agent: PeriodLabel(unit, other), Right: right,
			Query: &model.Query{Measure: measure, Filters: f}})
	}
	return out
}

// yearAlternate is the same question for the fiscal year with the same
// number: what an agent gives when it reads "2026" as fiscal 2026.
func yearAlternate(cal *model.Calendar, q model.Query, year string) []model.Alternate {
	y, err := strconv.Atoi(year)
	if err != nil {
		return nil
	}
	fy, ok := fiscalYearValue(cal, y)
	if !ok {
		return nil
	}
	yearRef := cal.Table + "[" + cal.Year + "]"
	f := map[string]string{}
	for k, v := range q.Filters {
		if k != yearRef {
			f[k] = v
		}
	}
	f[cal.Table+"["+cal.FiscalYear+"]"] = fy
	return []model.Alternate{{Cause: score.CauseFiscal, Agent: "fiscal " + year, Right: "calendar " + year,
		Query: &model.Query{Measure: q.Measure, Filters: f}}}
}

// fiscalAlternate is a fiscal quarter's question answered for the calendar
// quarter with the same number and year.
func fiscalAlternate(cal *model.Calendar, measure string, fy, q int) []model.Alternate {
	if cal.Quarter == "" {
		return nil
	}
	yearRef := cal.Table + "[" + cal.Year + "]"
	return []model.Alternate{{Cause: score.CauseFiscal, Agent: fmt.Sprintf("calendar Q%d %d", q, fy), Right: fmt.Sprintf("fiscal Q%d %d", q, fy),
		Query: &model.Query{Measure: measure, Filters: map[string]string{yearRef: strconv.Itoa(fy), cal.Table + "[" + cal.Quarter + "]": cal.QuarterValue(q)}}}}
}

// changeAlternate is a percent change answered as a count: the measure in
// the later year minus the earlier one.
func changeAlternate(m model.Measure, yearRef, from, to string) []model.Alternate {
	return []model.Alternate{{Cause: score.CauseChangeCount, Agent: "a count", Right: "a percent", Unit: m.Unit,
		Query: &model.Query{Measure: m.Name, Filters: map[string]string{yearRef: to}},
		Less:  &model.Query{Measure: m.Name, Filters: map[string]string{yearRef: from}}}}
}

// fiscalChangeAlternate is a change between calendar years answered for the
// fiscal years with the same numbers.
func fiscalChangeAlternate(cal *model.Calendar, measure, from, to string) []model.Alternate {
	f, err1 := strconv.Atoi(from)
	t, err2 := strconv.Atoi(to)
	if err1 != nil || err2 != nil {
		return nil
	}
	fv, ok1 := fiscalYearValue(cal, f)
	tv, ok2 := fiscalYearValue(cal, t)
	if !ok1 || !ok2 {
		return nil
	}
	fyRef := cal.Table + "[" + cal.FiscalYear + "]"
	return []model.Alternate{{Cause: score.CauseFiscal, Agent: "fiscal " + from + " to " + to, Right: "calendar " + from + " to " + to,
		Query: &model.Query{Measure: measure, Change: &model.Change{On: fyRef, From: fv, To: tv}}}}
}

// fiscalYearValue is how a filter names the fiscal year with the number
// y: from a start month, the year it ends in; in a retail calendar, the
// calendar table's own number, when the table has that year.
func fiscalYearValue(cal *model.Calendar, y int) (string, bool) {
	switch {
	case cal.HasRetail():
		for _, ry := range cal.Retail.Years {
			if ry.Year == y {
				return strconv.Itoa(y), true
			}
		}
	case cal.HasFiscal():
		return cal.FiscalYearValue(y), true
	}
	return "", false
}

// monthsAlternate is a retail quarter or period answered for the calendar
// months it mostly falls in: the month of each period's middle day. One
// month is a month; three that make a calendar quarter are that quarter.
// Months that don't make one of those, or that run past the data, give
// no alternate.
func monthsAlternate(cal *model.Calendar, measure string, ps []model.RetailPeriod, right string) []model.Alternate {
	if len(ps) == 0 {
		return nil
	}
	mid := func(p model.RetailPeriod) time.Time {
		m := p.Start.AddDate(0, 0, int(p.End.Sub(p.Start).Hours()/24)/2)
		return monthStart(m)
	}
	from, to := mid(ps[0]), mid(ps[len(ps)-1])
	if from.Before(dayOf(cal.First)) || to.AddDate(0, 1, -1).After(dayOf(cal.Last)) {
		return nil
	}
	var unit, agent string
	switch {
	case from.Equal(to):
		unit, agent = PeriodMonth, "calendar "+PeriodLabel(PeriodMonth, from)
	case to.Equal(from.AddDate(0, 2, 0)) && (int(from.Month())-1)%3 == 0:
		unit, agent = PeriodQuarter, "calendar "+PeriodLabel(PeriodQuarter, from)
	default:
		return nil
	}
	f, ok := periodFilters(cal, unit, from)
	if !ok {
		return nil
	}
	return []model.Alternate{{Cause: score.CauseFiscal, Agent: agent, Right: right, Query: &model.Query{Measure: measure, Filters: f}}}
}

// Rebase rebuilds a relative test for the period that holds now: its query,
// its alternates and its Relative record. The right answer and the
// alternates' values are cleared, to be worked out again. ok is false when
// the test isn't relative or the period hasn't changed.
func Rebase(t model.Test, now time.Time) (model.Test, bool) {
	r := t.Relative
	if r == nil || r.Calendar == nil || t.Query == nil {
		return t, false
	}
	start := PeriodStart(r.Unit, now, r.Offset)
	key := PeriodKey(r.Unit, start)
	if key == r.Period {
		return t, false
	}
	f, ok := periodFilters(r.Calendar, r.Unit, start)
	if !ok {
		return t, false
	}
	q := model.Query{Measure: t.Query.Measure, Filters: f}
	rel := *r
	rel.Period, rel.AsOf = key, now.UTC().Format("2006-01-02")
	t.Query, t.QueryText, t.Expected, t.Relative = &q, "", model.Answer{}, &rel
	t.Alternates = relativeAlternates(r.Calendar, q.Measure, r.Unit, start)
	return t, true
}
