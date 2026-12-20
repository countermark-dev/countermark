// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlm

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// Dialect is how one database writes names, text, dates and limits.
type Dialect struct {
	Name  string              // "tsql", "postgres", "bigquery", "duckdb"
	Ident func(string) string // quotes one name
	Table func(string) string // quotes a table name that may have a schema
	Lit   func(string) string // quotes text
	Date  func(time.Time) string
	Float string // the type for CAST(x AS ...), like float or DOUBLE PRECISION
	// TopFirst writes SELECT TOP (n) instead of LIMIT n at the end.
	TopFirst bool
	// NullsLast is added after ORDER BY ... DESC where NULL would sort first.
	NullsLast string
	Count     string // COUNT(*) or COUNT_BIG(*)
	// Text, when set, turns a column into text for comparing with a value
	// that came back as text. BigQuery won't compare a number with a string.
	Text func(col string) string
}

// Runner runs one query, already checked, and returns its rows.
type Runner func(ctx context.Context, text string) (*model.ResultTable, error)

// TableLister lists the tables for table mode, and which Table[Column] refs
// hold numbers.
type TableLister func(ctx context.Context) ([]model.Table, map[string]bool, error)

// Engine answers questions about measures, or about tables when there are none.
type Engine struct {
	D        Dialect
	Run      Runner
	Measures []Measure
	Tables   TableLister
	// Check refuses a query that might not only read. Nil means
	// readonly.CheckSelect.
	Check func(string) error

	once    sync.Once
	tables  []model.Table
	numeric map[string]bool
	tblErr  error
}

func (e *Engine) Dialect() string { return e.D.Name }

func (e *Engine) measure(name string) (Measure, bool) {
	for _, m := range e.Measures {
		if strings.EqualFold(m.Name, name) {
			return m, true
		}
	}
	return Measure{}, false
}

// Compile writes one SELECT for q.
func (e *Engine) Compile(q model.Query) (string, error) {
	if q.Table != "" {
		return e.compileTable(q)
	}
	m, ok := e.measure(q.Measure)
	if !ok {
		return "", fmt.Errorf("measure %q isn't in countermark.yaml", q.Measure)
	}
	where, rng, err := e.filters(m, q.Filters)
	if err != nil {
		return "", err
	}
	d := e.D
	from := " FROM " + d.Table(m.Table)
	switch {
	case q.Top != nil:
		t, col, ok := model.ParseRef(q.Top.By)
		if !ok || !strings.EqualFold(t, m.Table) || !hasDim(m, col) {
			return "", fmt.Errorf("%s can't be grouped by %s", m.Name, q.Top.By)
		}
		c := d.Ident(col)
		w := append(append([]string{}, where...), rng.where(d, m.DateColumn)...)
		w = append(w, c+" IS NOT NULL")
		return e.limit("SELECT", c+" AS k, "+m.Expr+" AS v"+from+whereClause(w)+" GROUP BY "+c+" ORDER BY v DESC"+d.NullsLast+", k", q.Top.N), nil
	case q.Change != nil:
		_, toR, err := e.filters(m, map[string]string{q.Change.On: q.Change.To})
		if err != nil {
			return "", err
		}
		_, fromR, err := e.filters(m, map[string]string{q.Change.On: q.Change.From})
		if err != nil {
			return "", err
		}
		if toR == nil || fromR == nil {
			return "", fmt.Errorf("a change needs a period, not %s", q.Change.On)
		}
		part := func(r *span) string {
			w := append(append([]string{}, where...), rng.and(r).where(d, m.DateColumn)...)
			return "(SELECT CAST(" + m.Expr + " AS " + d.Float + ") AS v" + from + whereClause(w) + ")"
		}
		return "SELECT (a.v - b.v) / NULLIF(b.v, 0) AS v FROM " + part(toR) + " a CROSS JOIN " + part(fromR) + " b", nil
	}
	w := append(append([]string{}, where...), rng.where(d, m.DateColumn)...)
	return "SELECT " + m.Expr + " AS v" + from + whereClause(w), nil
}

func (e *Engine) limit(sel, rest string, n int) string {
	if e.D.TopFirst {
		return fmt.Sprintf("%s TOP (%d) %s", sel, n, rest)
	}
	return fmt.Sprintf("%s %s LIMIT %d", sel, rest, n)
}

func whereClause(w []string) string {
	if len(w) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(w, " AND ")
}

func hasDim(m Measure, col string) bool {
	for _, d := range m.Dimensions {
		if strings.EqualFold(d, col) {
			return true
		}
	}
	return false
}

// span is a range of days, [From, To).
type span struct{ From, To time.Time }

func (s *span) and(o *span) *span {
	if s == nil {
		return o
	}
	if o == nil {
		return s
	}
	r := *s
	if o.From.After(r.From) {
		r.From = o.From
	}
	if o.To.Before(r.To) {
		r.To = o.To
	}
	return &r
}

func (s *span) where(d Dialect, col string) []string {
	if s == nil {
		return nil
	}
	c := d.Ident(col)
	return []string{c + " >= " + d.Date(s.From), c + " < " + d.Date(s.To)}
}

// filters turns filters into conditions on dimensions and one range of days
// for the calendar fields.
func (e *Engine) filters(m Measure, f map[string]string) ([]string, *span, error) {
	var where []string
	var year, qtr, fy, fq int
	var month string
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	num := func(col, v string) (int, error) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("%s needs a number, not %q", col, v)
		}
		return n, nil
	}
	for _, k := range keys {
		v := f[k]
		t, col, ok := model.ParseRef(k)
		if !ok || !strings.EqualFold(t, m.Table) {
			return nil, nil, fmt.Errorf("filter %s isn't a column of %s", k, m.Table)
		}
		var err error
		switch col {
		case m.DateColumn + yearField:
			year, err = num(col, v)
		case m.DateColumn + quarterField:
			qtr, err = num(col, v)
		case m.DateColumn + monthField:
			month = v
		case m.DateColumn + fiscalYearField:
			fy, err = num(col, v)
		case m.DateColumn + fiscalQtrField:
			fq, err = num(col, v)
		default:
			if !hasDim(m, col) {
				return nil, nil, fmt.Errorf("%s isn't one of the dimensions of %s", col, m.Name)
			}
			c := e.D.Ident(col)
			if e.D.Text != nil {
				c = e.D.Text(c)
			}
			where = append(where, c+" = "+e.D.Lit(v))
		}
		if err != nil {
			return nil, nil, err
		}
	}
	date := func(y, mo int) time.Time {
		return time.Date(y, time.January, 1, 0, 0, 0, 0, time.UTC).AddDate(0, mo-1, 0)
	}
	var r *span
	switch {
	case month != "":
		t, err := time.Parse("2006-01", month)
		if err != nil {
			return nil, nil, fmt.Errorf("month needs the form 2006-01, not %q", month)
		}
		r = &span{t, t.AddDate(0, 1, 0)}
	case year != 0 && qtr != 0:
		s := date(year, 3*(qtr-1)+1)
		r = &span{s, s.AddDate(0, 3, 0)}
	case year != 0:
		r = &span{date(year, 1), date(year+1, 1)}
	case fy != 0:
		if fiscalOf(m.FiscalStart) == 0 {
			return nil, nil, fmt.Errorf("a fiscal period needs fiscal_start_month on %s", m.Name)
		}
		// Fiscal year N ends in calendar year N.
		s := date(fy-1, m.FiscalStart)
		if fq != 0 {
			s = s.AddDate(0, 3*(fq-1), 0)
			r = &span{s, s.AddDate(0, 3, 0)}
		} else {
			r = &span{s, s.AddDate(1, 0, 0)}
		}
	case qtr != 0 || fq != 0:
		return nil, nil, errors.New("a quarter needs a year")
	}
	return where, r, nil
}

// Execute checks that the query only reads, then runs it.
func (e *Engine) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	check := e.Check
	if check == nil {
		check = readonly.CheckSelect
	}
	if err := check(text); err != nil {
		return nil, err
	}
	return e.Run(ctx, text)
}

// SampleValues lists up to n values of a dimension, biggest first by the
// first measure that has it.
func (e *Engine) SampleValues(ctx context.Context, dim model.Dimension, n int) ([]string, error) {
	var m Measure
	found := false
	for _, x := range e.Measures {
		if strings.EqualFold(x.Table, dim.Table) && hasDim(x, dim.Column) {
			m, found = x, true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("no measure has %s", dim.Ref())
	}
	c := e.D.Ident(dim.Column)
	q := e.limit("SELECT", c+" AS k, "+m.Expr+" AS v FROM "+e.D.Table(m.Table)+" WHERE "+c+" IS NOT NULL GROUP BY "+c+" ORDER BY v DESC"+e.D.NullsLast+", k", n)
	t, err := e.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, row := range t.Rows {
		if len(row) == 0 {
			continue
		}
		if v := row[0]; v.Text != "" {
			out = append(out, v.Text)
		} else if v.Num != nil {
			out = append(out, model.FormatPlain(*v.Num))
		}
	}
	return out, nil
}

// DateRange finds the first and last dates with data in a group's table.
func (e *Engine) DateRange(ctx context.Context, g *Group) (time.Time, time.Time, error) {
	c := e.D.Ident(g.Date)
	t, err := e.Execute(ctx, "SELECT MIN("+c+") AS a, MAX("+c+") AS b FROM "+e.D.Table(g.Table))
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if len(t.Rows) != 1 || len(t.Rows[0]) < 2 || t.Rows[0][0].Text == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("%s has no dates in %s", g.Table, g.Date)
	}
	first, err := ParseDay(t.Rows[0][0].Text)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	last, err := ParseDay(t.Rows[0][1].Text)
	return first, last, err
}

// ParseDay reads a date or time the way drivers return them.
func ParseDay(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, l := range []string{"2006-01-02", "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04:05.999999999", time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999 MST"} {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("not a date: %q", s)
}

// Probe is a query that reads no rows but fails if the table or any of the
// columns a measure needs is missing.
func (e *Engine) Probe(m Measure) string {
	cols := []string{e.D.Ident(m.DateColumn)}
	for _, d := range m.Dimensions {
		cols = append(cols, e.D.Ident(d))
	}
	return e.limit("SELECT", strings.Join(cols, ", ")+" FROM "+e.D.Table(m.Table)+" WHERE 1 = 0", 1)
}

// Catalogs reads each group's dates. A group whose dates can't be read has
// no calendar, so it writes no period questions.
func (e *Engine) Catalogs(ctx context.Context, groups []*Group) []*model.Catalog {
	out := make([]*model.Catalog, len(groups))
	for i, g := range groups {
		cat := g.Catalog()
		first, last, err := e.DateRange(ctx, g)
		if err != nil {
			cat.Calendar = nil
		} else {
			cat.Calendar.First, cat.Calendar.Last = first, last
		}
		out[i] = cat
	}
	return out
}

// TableCatalog lists the tables for table mode.
func (e *Engine) TableCatalog(ctx context.Context, name string) (*model.Catalog, error) {
	e.loadTables(ctx)
	if e.tblErr != nil {
		return nil, e.tblErr
	}
	return &model.Catalog{Name: name, Tables: e.tables}, nil
}

func (e *Engine) loadTables(ctx context.Context) {
	e.once.Do(func() {
		if e.Tables == nil {
			e.tblErr = errors.New("this source can't list its tables")
			return
		}
		e.tables, e.numeric, e.tblErr = e.Tables(ctx)
	})
}

// compileTable writes a table-mode query as one SELECT returning v.
func (e *Engine) compileTable(q model.Query) (string, error) {
	d := e.D
	var expr string
	switch q.Agg {
	case model.AggCount:
		expr = d.Count
	case model.AggSum:
		expr = "SUM(CAST(" + d.Ident(q.Column) + " AS " + d.Float + "))"
	case model.AggDistinct:
		expr = "COUNT(DISTINCT " + d.Ident(q.Column) + ")"
	default:
		return "", fmt.Errorf("unknown aggregation %q", q.Agg)
	}
	var where []string
	for _, k := range q.FilterKeys() {
		t, c, ok := model.ParseRef(k)
		if !ok || !strings.EqualFold(t, q.Table) {
			return "", fmt.Errorf("filter %s isn't a column of %s", k, q.Table)
		}
		v := d.Lit(q.Filters[k])
		if e.numeric[k] {
			if _, err := strconv.ParseFloat(q.Filters[k], 64); err == nil {
				v = q.Filters[k]
			}
		}
		where = append(where, d.Ident(c)+" = "+v)
	}
	return "SELECT " + expr + " AS v FROM " + d.Table(q.Table) + whereClause(where), nil
}
