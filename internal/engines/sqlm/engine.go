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

	"github.com/countermark-dev/countermark/internal/discover/sqlparse"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/retailcal"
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
	base, alt := name, 0
	if i := strings.LastIndex(name, AltSep); i > 0 {
		n, err := strconv.Atoi(name[i+len(AltSep):])
		if err != nil || n < 1 {
			return Measure{}, false
		}
		base, alt = name[:i], n
	}
	for _, m := range e.Measures {
		if !strings.EqualFold(m.Name, base) {
			continue
		}
		if alt == 0 {
			return m, true
		}
		if alt > len(m.Alts) {
			return Measure{}, false
		}
		a := m.Alts[alt-1]
		v := m
		v.Name, v.Filter, v.Alts = name, a.Filter, nil
		if a.Expr != "" {
			v.Expr = a.Expr
		}
		if a.DateColumn != "" {
			v.keyDate, v.DateColumn = m.DateColumn, a.DateColumn
		}
		return v, true
	}
	return Measure{}, false
}

// from is what a measure reads: its table, or its table and the joins to
// its dimension tables as one derived table, each joined column named
// table_column. Every join is many-to-one, so it keeps every row once.
// A fiscal question on a calendar table adds an inner join to the
// calendar, which has one row per day, on the day of the date column.
func (e *Engine) from(m Measure, cal *retailcal.Filter) string {
	d := e.D
	if len(m.Joins) == 0 && cal == nil {
		return d.Table(m.Table)
	}
	var cols []string
	var joins []string
	for i, j := range m.Joins {
		alias := fmt.Sprintf("j%d", i+1)
		short := lastPart(j.Table)
		for _, dim := range m.Dimensions {
			if k := strings.Index(dim, "."); k > 0 && strings.EqualFold(dim[:k], short) {
				cols = append(cols, alias+"."+d.Ident(dim[k+1:])+" AS "+d.Ident(joinAlias(dim)))
			}
		}
		var on []string
		for _, p := range j.On {
			on = append(on, "f."+d.Ident(p[0])+" = "+alias+"."+d.Ident(p[1]))
		}
		if j.Filter != "" {
			on = append(on, e.qualify(j.Filter, alias))
		}
		joins = append(joins, " LEFT JOIN "+d.Table(j.Table)+" "+alias+" ON "+strings.Join(on, " AND "))
	}
	if cal != nil {
		joins = append(joins, cal.SQL(d.Ident, d.Table))
	}
	sel := "f.*"
	if len(cols) > 0 {
		sel += ", " + strings.Join(cols, ", ")
	}
	return "(SELECT " + sel + " FROM " + d.Table(m.Table) + " f" + strings.Join(joins, "") + ") t"
}

// joinAlias names a joined column inside the derived table.
func joinAlias(dim string) string { return strings.ReplaceAll(dim, ".", "_") }

// col is how a query names a dimension: its own column, or a joined one.
func (e *Engine) col(name string) string {
	if strings.Contains(name, ".") {
		return e.D.Ident(joinAlias(name))
	}
	return e.D.Ident(name)
}

// qualify puts alias. in front of each column in a join's filter. The
// filter must be one Countermark can read; otherwise it's used as written.
func (e *Engine) qualify(filter, alias string) string {
	s, err := sqlparse.Parse("SELECT 1 FROM t WHERE " + filter)
	if err != nil {
		return "(" + filter + ")"
	}
	return "(" + sqlparse.Render(s.Where, func(c string) string { return alias + "." + e.D.Ident(c) }) + ")"
}

// measureWhere is the measure's own filter, as a condition.
func measureWhere(m Measure) []string {
	if strings.TrimSpace(m.Filter) == "" {
		return nil
	}
	return []string{"(" + m.Filter + ")"}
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
	where, rng, cal, err := e.filters(m, q.Filters)
	if err != nil {
		return "", err
	}
	where = append(measureWhere(m), where...)
	d := e.D
	from := " FROM " + e.from(m, cal)
	switch {
	case q.Top != nil:
		t, col, ok := model.ParseRef(q.Top.By)
		if !ok || !strings.EqualFold(t, m.Table) || !hasDim(m, col) {
			return "", fmt.Errorf("%s can't be grouped by %s", m.Name, q.Top.By)
		}
		c := e.col(col)
		w := append(append([]string{}, where...), rng.where(d, m.DateColumn)...)
		w = append(w, c+" IS NOT NULL")
		return e.limit("SELECT", c+" AS k, "+m.Expr+" AS v"+from+whereClause(w)+" GROUP BY "+c+" ORDER BY v DESC"+d.NullsLast+", k", q.Top.N), nil
	case q.Change != nil:
		_, toR, toC, err := e.filters(m, map[string]string{q.Change.On: q.Change.To})
		if err != nil {
			return "", err
		}
		_, fromR, fromC, err := e.filters(m, map[string]string{q.Change.On: q.Change.From})
		if err != nil {
			return "", err
		}
		if (toR == nil && toC == nil) || (fromR == nil && fromC == nil) {
			return "", fmt.Errorf("a change needs a period, not %s", q.Change.On)
		}
		part := func(r *span, c *retailcal.Filter) string {
			w := append(append([]string{}, where...), rng.and(r).where(d, m.DateColumn)...)
			f := from
			if c != nil {
				f = " FROM " + e.from(m, andCal(cal, c))
			}
			return "(SELECT CAST(" + m.Expr + " AS " + d.Float + ") AS v" + f + whereClause(w) + ")"
		}
		return "SELECT (a.v - b.v) / NULLIF(b.v, 0) AS v FROM " + part(toR, toC) + " a CROSS JOIN " + part(fromR, fromC) + " b", nil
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

// andCal is both calendar filters: every condition of each.
func andCal(a, b *retailcal.Filter) *retailcal.Filter {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	c := *a
	c.Conds = append(append([]retailcal.Cond{}, a.Conds...), b.Conds...)
	return &c
}

// CalendarFilter is the dialect-neutral part of a query on a measure with
// a calendar table: the fiscal year, quarter, period and week its filters
// name, as conditions on the calendar's columns. It's nil when the filters
// name none, or the measure has no calendar. An engine that doesn't write
// SQL, like KQL, calls it and writes the join its own way.
func CalendarFilter(m Measure, f map[string]string) (*retailcal.Filter, error) {
	if m.Calendar == nil {
		return nil, nil
	}
	key := m.DateColumn
	if m.keyDate != "" {
		key = m.keyDate
	}
	var fy, fq, fp, fw int
	for k, v := range f {
		_, col, ok := model.ParseRef(k)
		if !ok {
			continue
		}
		var to *int
		switch col {
		case key + fiscalYearField:
			to = &fy
		case key + fiscalQtrField:
			to = &fq
		case key + fiscalPeriodField:
			to = &fp
		case key + fiscalWeekField:
			to = &fw
		default:
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 1 {
			return nil, fmt.Errorf("%s needs a whole number, not %q", col, v)
		}
		*to = n
	}
	if fy == 0 && fq == 0 && fp == 0 && fw == 0 {
		return nil, nil
	}
	return retailcal.NewFilter(*m.Calendar, m.DateColumn, fy, fq, fp, fw)
}

// filters turns filters into conditions on dimensions, one range of days
// for the calendar fields, and the calendar table's conditions for fiscal
// fields on a measure with one.
func (e *Engine) filters(m Measure, f map[string]string) ([]string, *span, *retailcal.Filter, error) {
	cal, err := CalendarFilter(m, f)
	if err != nil {
		return nil, nil, nil, err
	}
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
	key := m.DateColumn
	if m.keyDate != "" {
		key = m.keyDate
	}
	for _, k := range keys {
		v := f[k]
		t, col, ok := model.ParseRef(k)
		if !ok || !strings.EqualFold(t, m.Table) {
			return nil, nil, nil, fmt.Errorf("filter %s isn't a column of %s", k, m.Table)
		}
		var err error
		switch col {
		case key + fiscalYearField, key + fiscalQtrField, key + fiscalPeriodField, key + fiscalWeekField:
			if m.Calendar != nil {
				continue // in cal
			}
			if col == key+fiscalPeriodField || col == key+fiscalWeekField {
				return nil, nil, nil, fmt.Errorf("a fiscal period or week needs a calendar table on %s", m.Name)
			}
		}
		switch col {
		case key + yearField:
			year, err = num(col, v)
		case key + quarterField:
			qtr, err = num(col, v)
		case key + monthField:
			month = v
		case key + fiscalYearField:
			fy, err = num(col, v)
		case key + fiscalQtrField:
			fq, err = num(col, v)
		default:
			if !hasDim(m, col) {
				return nil, nil, nil, fmt.Errorf("%s isn't one of the dimensions of %s", col, m.Name)
			}
			c := e.col(col)
			if e.D.Text != nil {
				c = e.D.Text(c)
			}
			where = append(where, c+" = "+e.D.Lit(v))
		}
		if err != nil {
			return nil, nil, nil, err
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
			return nil, nil, nil, fmt.Errorf("month needs the form 2006-01, not %q", month)
		}
		r = &span{t, t.AddDate(0, 1, 0)}
	case year != 0 && qtr != 0:
		s := date(year, 3*(qtr-1)+1)
		r = &span{s, s.AddDate(0, 3, 0)}
	case year != 0:
		r = &span{date(year, 1), date(year+1, 1)}
	case fy != 0:
		if fiscalOf(m.FiscalStart) == 0 {
			return nil, nil, nil, fmt.Errorf("a fiscal period needs fiscal_start_month or a calendar table on %s", m.Name)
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
		return nil, nil, nil, errors.New("a quarter needs a year")
	}
	return where, r, cal, nil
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
	c := e.col(dim.Column)
	w := append(measureWhere(m), c+" IS NOT NULL")
	q := e.limit("SELECT", c+" AS k, "+m.Expr+" AS v FROM "+e.from(m, nil)+whereClause(w)+" GROUP BY "+c+" ORDER BY v DESC"+e.D.NullsLast+", k", n)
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

// HasValues says which of values a dimension has in the data, with one
// read-only query: SELECT DISTINCT the column WHERE it is one of them. The
// column is named countermark_k, so discovery and history never take this
// query for one a person ran.
func (e *Engine) HasValues(ctx context.Context, dim model.Dimension, values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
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
	c := e.col(dim.Column)
	cmp := c
	if e.D.Text != nil {
		cmp = e.D.Text(c)
	}
	lits := make([]string, len(values))
	for i, v := range values {
		lits[i] = e.D.Lit(v)
	}
	t, err := e.Execute(ctx, "SELECT DISTINCT "+c+" AS countermark_k FROM "+e.from(m, nil)+" WHERE "+cmp+" IN ("+strings.Join(lits, ", ")+")")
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
func ParseDay(s string) (time.Time, error) { return retailcal.ParseDay(s) }

// calDialect is the engine's dialect for the calendar's queries.
func (e *Engine) calDialect() retailcal.Dialect {
	return retailcal.Dialect{Ident: e.D.Ident, Table: e.D.Table, Count: e.D.Count, TopFirst: e.D.TopFirst}
}

// RetailCalendar reads a group's calendar table and checks it: a clean
// 4-4-5, 4-5-4 or 5-4-4 calendar of 52 and 53-week years, with a row for
// every day in the group's table. The error says why it isn't, in a
// sentence. Each read is one SELECT, checked first.
func (e *Engine) RetailCalendar(ctx context.Context, g *Group) (*model.RetailCalendar, error) {
	c := g.Calendar
	if c == nil {
		return nil, errors.New("no calendar table")
	}
	d := e.calDialect()
	t, err := e.Execute(ctx, retailcal.Query(d, *c))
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
	t, err = e.Execute(ctx, retailcal.MissingCount(d, g.Table, g.Date, *c))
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
		t, err = e.Execute(ctx, retailcal.MissingList(d, g.Table, g.Date, *c, 5))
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

// Probe is a query that reads no rows but fails if the table or any of the
// columns a measure needs is missing.
func (e *Engine) Probe(m Measure) string {
	cols := []string{e.D.Ident(m.DateColumn)}
	for _, d := range m.Dimensions {
		cols = append(cols, e.col(d))
	}
	w := append(measureWhere(m), "1 = 0")
	return e.limit("SELECT", strings.Join(cols, ", ")+" FROM "+e.from(m, nil)+whereClause(w), 1)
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
			if g.Calendar != nil {
				// countermark doctor says why a calendar can't be used.
				if rc, err := e.RetailCalendar(ctx, g); err == nil {
					cat.Calendar.Retail = rc
				}
			}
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
