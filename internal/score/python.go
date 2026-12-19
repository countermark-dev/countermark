// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/pyread"
)

// pythonDialect reports whether the agent's query is Python, as a code
// interpreter writes it.
func pythonDialect(d string) bool {
	d = strings.ToLower(d)
	return strings.Contains(d, "python") || d == "py" || d == "pandas"
}

// explainPython labels a failure whose query is Python. It reads the code
// with pyread, which parses it and never runs it, then compares what it
// finds with the right query, or with the question when there's no query.
func explainPython(t model.Test, expectedQuery string, res model.Result, measures map[string]string) Cause {
	q, err := pyread.Read(res.AgentQuery)
	var unreadable *pyread.Unreadable
	switch {
	case errors.As(err, &unreadable):
		return Cause{Key: CauseUnreadable}
	case errors.Is(err, pyread.ErrNoAnswer):
		return Cause{Key: CauseNoAnswer}
	case err != nil:
		return Cause{Key: CauseUnreadable}
	}

	if strings.TrimSpace(expectedQuery) != "" {
		exp := features(expectedQuery)
		if c, ok := pyMeasure(t, res, exp, q, measures); ok {
			return c
		}
		if c, ok := pyFilters(exp, q); ok {
			return c
		}
	}
	if c, ok := pyPeriod(t, expectedQuery, q); ok {
		return c
	}
	if t.Query != nil && t.Query.Change != nil && t.Unit == model.UnitPercent && q.Op == "-" {
		return Cause{Key: CauseChangeCount, Agent: "a count", Right: "a percent"}
	}
	if c := numberCause(t, res); c.Key != CauseUnknown {
		return c
	}
	return Cause{Key: CauseUnclear}
}

var pyFn = map[string]string{
	"sum": "sum", "mean": "average", "count": "count", "nunique": "distinctcount",
	"size": "countrows", "min": "min", "max": "max", "median": "median",
}

// pyMeasure compares the one aggregation the right query makes with the
// one the agent's code makes. When either makes more than one, or the right
// query names a measure whose definition isn't known, there's nothing safe
// to compare.
func pyMeasure(t model.Test, res model.Result, exp queryFeatures, q *pyread.Query, measures map[string]string) (Cause, bool) {
	if len(exp.aggKeys()) != 1 || len(q.Aggs) == 0 {
		return Cause{}, false
	}
	for _, a := range q.Aggs[1:] {
		if a.Fn != q.Aggs[0].Fn || a.Column != q.Aggs[0].Column {
			return Cause{}, false
		}
	}
	e := exp.firstAgg()
	inner := e
	if e.fn == "measure" {
		def, ok := measures[e.arg]
		if !ok {
			return Cause{}, false
		}
		df := features(def)
		if len(df.aggKeys()) != 1 {
			return Cause{}, false
		}
		inner = df.firstAgg()
	}
	ga := q.Aggs[0]
	g := agg{fn: pyFn[ga.Fn], arg: ga.Column, span: model.Span{Start: ga.Span.Start, End: ga.Span.End}}
	sameCol := ga.Column != "" && colTail(inner.arg) == colTail(ga.Column)
	if inner.fn == g.fn && (sameCol || inner.fn == "countrows") {
		return Cause{}, false
	}
	if inner.fn == "distinctcount" && (g.fn == "count" || g.fn == "countrows") {
		return Cause{Key: CauseDoubleCount, Agent: g.display(), Right: e.display(), Spans: []model.Span{g.span}}, true
	}
	agent, right := g.display(), e.display()
	if sameCol || agent == right {
		agent, right = fnWord(g.fn)+" of "+g.display(), fnWord(inner.fn)+" of "+inner.display()
	}
	c := Cause{Key: CauseWrongMeasure, Agent: agent, Right: right, Spans: []model.Span{g.span}}
	if isRate(t, e) && !isRate(t, g) && t.Unit == model.UnitPercent && !answeredAsRate(res) {
		c.Key, c.Agent, c.Right = CauseUnits, "a count", "a rate"
	}
	return c, true
}

func fnWord(fn string) string {
	switch fn {
	case "sum":
		return "sum"
	case "average":
		return "average"
	case "count", "countrows":
		return "count"
	case "distinctcount":
		return "distinct count"
	}
	return fn
}

// colTail is a column's own name, without its table, normalised:
// 'Customer'[Country Name], customer.country_name and CountryName all give countryname.
func colTail(s string) string {
	n := normCol(s)
	if i := strings.LastIndex(n, "["); i >= 0 {
		n = strings.TrimSuffix(n[i+1:], "]")
	}
	return n
}

// dateCol reports whether a column holds a date or a part of one.
func dateCol(tail string) bool {
	switch tail {
	case "year", "quarter", "month", "day", "calendaryear", "fiscalyear", "fiscalquarter", "fy":
		return true
	}
	return strings.Contains(tail, "date") || strings.Contains(tail, "fiscal")
}

// pyFilters checks each filter the right query has, other than dates,
// against the agent's code.
func pyFilters(exp queryFeatures, q *pyread.Query) (Cause, bool) {
	for _, col := range exp.filterCols() {
		tail := colTail(col)
		if dateCol(tail) {
			continue
		}
		ef := exp.filters[col]
		var found *pyread.Cond
		for i, c := range q.Filters {
			if c.Part == "" && colTail(c.Column) == tail {
				found = &q.Filters[i]
				break
			}
		}
		if found == nil {
			return Cause{Key: CauseMissedFilter, Right: ef.display}, true
		}
		if !filterMatches(*found, ef.value) {
			agent := strings.Join(found.Values, ", ")
			return Cause{Key: CauseFilterValue, Agent: agent, Right: ef.value,
				Spans: []model.Span{{Start: found.Span.Start, End: found.Span.End}}}, true
		}
	}
	return Cause{}, false
}

// filterMatches reports whether the agent's filter keeps the value the
// right query filters on. pandas compares text exactly unless the code
// lower- or upper-cased the column first.
func filterMatches(c pyread.Cond, want string) bool {
	eq := func(a, b string) bool {
		if c.Fold {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	switch c.Op {
	case "==", "in":
		for _, v := range c.Values {
			if eq(v, want) {
				return true
			}
		}
		return false
	case "contains":
		v := c.Values[0]
		if c.Fold {
			return strings.Contains(strings.ToLower(want), strings.ToLower(v))
		}
		return strings.Contains(want, v)
	case "startswith":
		return strings.HasPrefix(strings.ToLower(want), strings.ToLower(c.Values[0])) && (c.Fold || strings.HasPrefix(want, c.Values[0]))
	case "endswith":
		return strings.HasSuffix(strings.ToLower(want), strings.ToLower(c.Values[0])) && (c.Fold || strings.HasSuffix(want, c.Values[0]))
	}
	// Ranges and != don't name one value: no cause from them.
	return true
}

// period is the span of dates the question asks about.
type period struct {
	from, to time.Time
	known    bool   // from and to are known
	fiscal   string // the fiscal year's label, when the question asks about one
	label    string
	column   string // the column the right query filters on, for "missed a filter"
}

// wantPeriod works out the period the question asks about: from a relative
// question's period, the right query's date filters, or the question's words.
func wantPeriod(t model.Test, expectedQuery string) (period, bool) {
	if t.Relative != nil && t.Relative.Period != "" {
		if from, to, ok := periodKey(t.Relative.Period); ok {
			return period{from: from, to: to, known: true, label: pyread.RangeLabel(from, to), column: "the date"}, true
		}
	}
	if strings.TrimSpace(expectedQuery) != "" {
		return queryPeriod(features(expectedQuery))
	}
	return questionPeriod(t.Question)
}

// periodKey reads "2027-01" and "2026-Q4".
func periodKey(k string) (time.Time, time.Time, bool) {
	if y, q, ok := strings.Cut(k, "-Q"); ok {
		yi, err1 := strconv.Atoi(y)
		qi, err2 := strconv.Atoi(q)
		if err1 != nil || err2 != nil || qi < 1 || qi > 4 {
			return time.Time{}, time.Time{}, false
		}
		from := time.Date(yi, time.Month(3*qi-2), 1, 0, 0, 0, 0, time.UTC)
		return from, from.AddDate(0, 3, -1), true
	}
	m, err := time.Parse("2006-01", k)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	return m, m.AddDate(0, 1, -1), true
}

var digits = regexp.MustCompile(`\d+`)

// queryPeriod reads the right query's filters on year, quarter, month and
// fiscal year.
func queryPeriod(exp queryFeatures) (period, bool) {
	var year, quarter, month int
	var fy, fq string
	var col string
	for _, k := range exp.filterCols() {
		f := exp.filters[k]
		v := strings.TrimSpace(f.value)
		switch colTail(k) {
		case "year", "calendaryear":
			year, _ = strconv.Atoi(v)
			col = f.display
		case "quarter", "calendarquarter":
			quarter, _ = strconv.Atoi(strings.TrimPrefix(strings.ToUpper(v), "Q"))
		case "month":
			if m, err := time.Parse("2006-01", v); err == nil {
				year, month = m.Year(), int(m.Month())
				col = f.display
			} else if n, err := strconv.Atoi(v); err == nil {
				month = n
			}
		case "fiscalyear", "fy":
			fy = digits.FindString(v)
			col = f.display
		case "fiscalquarter":
			fq = digits.FindString(v)
		}
	}
	switch {
	case fy != "":
		label := "fiscal " + fy
		if fq != "" {
			label = "fiscal Q" + fq + " " + fy
		}
		return period{fiscal: fy, label: label, column: col}, true
	case year != 0:
		from, to := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
		switch {
		case month >= 1 && month <= 12:
			from = time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
			to = from.AddDate(0, 1, -1)
		case quarter >= 1 && quarter <= 4:
			from = time.Date(year, time.Month(3*quarter-2), 1, 0, 0, 0, 0, time.UTC)
			to = from.AddDate(0, 3, -1)
		}
		return period{from: from, to: to, known: true, label: pyread.RangeLabel(from, to), column: col}, true
	}
	return period{}, false
}

// questionPeriod reads a year from the question when it names exactly
// one: "in 2026" is the calendar year, "in fiscal 2026" or "FY2026" the fiscal one.
func questionPeriod(q string) (period, bool) {
	years := yearWord.FindAllString(q, -1)
	if len(years) != 1 {
		return period{}, false
	}
	y := years[0]
	if fiscalWord.MatchString(q) {
		return period{fiscal: y, label: "fiscal " + y, column: "the fiscal year"}, true
	}
	yi, _ := strconv.Atoi(y)
	from, to := time.Date(yi, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(yi, 12, 31, 0, 0, 0, 0, time.UTC)
	return period{from: from, to: to, known: true, label: "calendar " + y, column: "the year"}, true
}

// pyPeriod compares the dates the agent's code covers with the period the
// question asks about.
func pyPeriod(t model.Test, expectedQuery string, q *pyread.Query) (Cause, bool) {
	want, ok := wantPeriod(t, expectedQuery)
	if !ok {
		return Cause{}, false
	}
	got, ok := q.Period()
	if !ok {
		if !hasDateFilter(q) {
			return Cause{Key: CauseMissedFilter, Right: want.column}, true
		}
		return Cause{}, false // dates the reader can't put together: no guess
	}
	spans := make([]model.Span, 0, len(got.Spans))
	for _, s := range got.Spans {
		spans = append(spans, model.Span{Start: s.Start, End: s.End})
	}
	sameRange := got.Known && want.known && got.From.Equal(want.from) && got.To.Equal(want.to)
	switch {
	case sameRange:
		return Cause{}, false
	case want.fiscal == "" && got.FiscalYear != "":
		// Asked about the calendar year, answered for a fiscal year.
		if want.label == "calendar "+got.FiscalYear {
			return Cause{Key: CauseFiscal, Agent: "fiscal " + got.FiscalYear, Right: want.label, Spans: spans}, true
		}
	case want.fiscal != "" && got.FiscalYear == "":
		// Asked about a fiscal year, answered for calendar dates.
		if got.Known && got.Label() == "calendar "+want.fiscal {
			return Cause{Key: CauseFiscal, Agent: got.Label(), Right: want.label, Spans: spans}, true
		}
		if !want.known {
			return Cause{Key: CauseFiscal, Agent: "calendar", Right: "fiscal", Spans: spans}, true
		}
	case want.fiscal != "" && got.FiscalYear != "":
		if want.fiscal == got.FiscalYear && !strings.Contains(want.label, "Q") {
			return Cause{}, false
		}
	}
	agent, right := got.Label(), want.label
	if agent == "" || right == "" || agent == right {
		return Cause{}, false
	}
	return Cause{Key: CausePeriod, Agent: agent, Right: right, Spans: spans}, true
}

func hasDateFilter(q *pyread.Query) bool {
	for _, c := range q.Filters {
		if c.Part != "" || dateCol(colTail(c.Column)) {
			return true
		}
		for _, v := range c.Values {
			if _, err := time.Parse("2006-01-02", strings.TrimSpace(v)); err == nil {
				return true
			}
		}
	}
	return false
}
