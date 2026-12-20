// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package kql works out right answers in KQL, on Kusto: Fabric Eventhouse
// and KQL databases, Azure Data Explorer and Azure Monitor Log Analytics.
// Measures are listed in countermark.yaml in the same shape as for SQL,
// with expr one KQL aggregate like sum(Amount) or count():
//
//	engine:
//	  kql:
//	    cluster: https://mycluster.westeurope.kusto.windows.net
//	    database: Sales
//	    measures:
//	      - { name: revenue, expr: sum(Amount), table: Orders, date_column: OrderDate }
//
// Each question is one KQL pipeline:
//
//	Orders
//	| where OrderDate >= datetime(2025-01-01) and OrderDate < datetime(2025-04-01)
//	| summarize v = sum(Amount)
package kql

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// Runner runs one query, already checked, and returns its rows.
type Runner func(ctx context.Context, text string) (*model.ResultTable, error)

// CalendarHook lets a calendar table answer fiscal questions. Given a
// measure and a question's filters, it returns pipeline steps that keep
// only the rows in the fiscal period the filters name, like
//
//	| where startofday(OrderDate) in ((Calendar | where FiscalYear == 2025 | project Day))
//
// or a join to the calendar, and which calendar fields those steps answer,
// so they aren't also read as a range of days. An empty step means the
// filters name no fiscal period it handles.
type CalendarHook func(m sqlm.Measure, filters map[string]string) (step string, handled func(col string) bool, err error)

// Engine answers questions about measures, or about tables when there are
// none.
type Engine struct {
	Run      Runner
	Measures []sqlm.Measure
	// Tables lists the tables for table mode, and which Table[Column] refs
	// hold numbers.
	Tables func(ctx context.Context) ([]model.Table, map[string]bool, error)
	// Check refuses a query that might not only read. Nil means
	// readonly.CheckKQL.
	Check func(string) error
	// Calendar answers fiscal filters from a calendar table. Nil means
	// RetailCalendar, which uses calendar: on the measure.
	Calendar CalendarHook

	once    sync.Once
	tables  []model.Table
	numeric map[string]bool
	tblErr  error
}

// Dialect is kql.
func (e *Engine) Dialect() string { return "kql" }

var plainIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// keywords are words that must be quoted to be read as a name.
var keywords = map[string]bool{
	"and": true, "or": true, "not": true, "by": true, "on": true, "in": true, "between": true, "where": true,
	"project": true, "extend": true, "summarize": true, "let": true, "set": true, "true": true, "false": true,
	"null": true, "has": true, "contains": true, "kind": true, "with": true, "asc": true, "desc": true,
	"take": true, "top": true, "sort": true, "order": true, "count": true, "as": true, "to": true, "of": true,
	"like": true, "is": true, "evaluate": true, "join": true, "lookup": true, "union": true, "print": true,
	"datatable": true, "range": true, "step": true, "from": true, "materialize": true, "toscalar": true,
	"typeof": true, "dynamic": true, "datetime": true, "timespan": true, "string": true, "int": true, "long": true,
	"real": true, "bool": true, "decimal": true, "guid": true, "access": true, "alias": true, "declare": true,
	"pattern": true, "restrict": true, "database": true, "cluster": true,
}

// Ident writes one name, quoted as ['name'] when it needs to be.
func Ident(s string) string {
	if plainIdent.MatchString(s) && !keywords[strings.ToLower(s)] {
		return s
	}
	return "['" + escape(s, '\'') + "']"
}

// Table writes a table, a materialized view or a stored function with no
// parameters (written Name()), or db.Table for a table in another
// database of the same cluster.
func Table(name string) string {
	name = strings.TrimSpace(name)
	if strings.HasSuffix(name, "()") {
		return Ident(strings.TrimSuffix(name, "()")) + "()"
	}
	if i := strings.LastIndex(name, "."); i > 0 && !strings.HasPrefix(name, "[") {
		return "database(" + Lit(name[:i]) + ")." + Ident(name[i+1:])
	}
	return Ident(name)
}

func escape(s string, quote byte) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case quote:
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// Lit writes text as a KQL string.
func Lit(v string) string { return `"` + escape(v, '"') + `"` }

// Date writes a day as a KQL datetime.
func Date(t time.Time) string { return "datetime(" + t.Format("2006-01-02") + ")" }

func joinAlias(dim string) string { return strings.ReplaceAll(dim, ".", "_") }

func lastPart(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

// col is how a query names a dimension: its own column, or a joined one.
func col(name string) string {
	if strings.Contains(name, ".") {
		return Ident(joinAlias(name))
	}
	return Ident(name)
}

// from is what a measure reads: its table, then a lookup to each dimension
// table it joins, many rows to one, each joined column named
// table_column. A lookup keeps every row of the measure's table.
func from(m sqlm.Measure) string {
	s := Table(m.Table)
	for i, j := range m.Joins {
		var keys, proj []string
		var ext []string
		for k, p := range j.On {
			key := fmt.Sprintf("countermark_j%d_%d", i+1, k+1)
			ext = append(ext, key+" = "+Ident(p[0]))
			proj = append(proj, key+" = "+Ident(p[1]))
			keys = append(keys, key)
		}
		short := lastPart(j.Table)
		for _, dim := range m.Dimensions {
			if k := strings.Index(dim, "."); k > 0 && strings.EqualFold(dim[:k], short) {
				proj = append(proj, Ident(joinAlias(dim))+" = "+Ident(dim[k+1:]))
			}
		}
		right := Table(j.Table)
		if j.Filter != "" {
			right += " | where (" + j.Filter + ")"
		}
		right += " | project " + strings.Join(proj, ", ")
		s += " | extend " + strings.Join(ext, ", ") + " | lookup kind=leftouter (" + right + ") on " + strings.Join(keys, ", ")
	}
	return s
}

// measureWhere is the measure's own filter, as a pipeline step.
func measureWhere(m sqlm.Measure) string {
	if strings.TrimSpace(m.Filter) == "" {
		return ""
	}
	return " | where (" + m.Filter + ")"
}

func rangeWhere(m sqlm.Measure, s sqlm.Slice) string {
	if !s.HasRange {
		return ""
	}
	d := Ident(m.DateColumn)
	return " | where " + d + " >= " + Date(s.From) + " and " + d + " < " + Date(s.To)
}

func dimWhere(s sqlm.Slice) string {
	out := ""
	for _, f := range s.Dims {
		out += " | where tostring(" + col(f.Column) + ") == " + Lit(f.Value)
	}
	return out
}

// slice resolves a question's filters, letting the calendar hook take the
// fiscal fields it answers.
func (e *Engine) slice(m sqlm.Measure, f map[string]string) (sqlm.Slice, string, error) {
	hook := e.Calendar
	if hook == nil {
		hook = RetailCalendar
	}
	step, skip, err := hook(m, f)
	if err != nil {
		return sqlm.Slice{}, "", err
	}
	if step != "" && !strings.HasPrefix(strings.TrimSpace(step), "|") {
		step = " | " + strings.TrimSpace(step)
	} else if step != "" {
		step = " " + strings.TrimSpace(step)
	}
	s, err := sqlm.Resolve(m, f, skip)
	return s, step, err
}

// Compile writes one KQL query for q.
func (e *Engine) Compile(q model.Query) (string, error) {
	if q.Table != "" {
		return e.compileTable(q)
	}
	m, ok := sqlm.Lookup(e.Measures, q.Measure)
	if !ok {
		return "", fmt.Errorf("measure %q isn't in countermark.yaml", q.Measure)
	}
	s, cal, err := e.slice(m, q.Filters)
	if err != nil {
		return "", err
	}
	base := from(m) + measureWhere(m) + dimWhere(s)
	switch {
	case q.Top != nil:
		t, c, ok := model.ParseRef(q.Top.By)
		if !ok || !strings.EqualFold(t, m.Table) || !sqlm.HasDim(m, c) {
			return "", fmt.Errorf("%s can't be grouped by %s", m.Name, q.Top.By)
		}
		k := col(c)
		return fmt.Sprintf("%s%s%s | where isnotempty(%s) | summarize v = %s by k = tostring(%s) | sort by v desc nulls last, k asc | take %d",
			base, rangeWhere(m, s), cal, k, m.Expr, k, q.Top.N), nil
	case q.Change != nil:
		part := func(period string) (string, error) {
			f := map[string]string{q.Change.On: period}
			ps, pcal, err := e.slice(m, f)
			if err != nil {
				return "", err
			}
			if !ps.HasRange && pcal == "" {
				return "", fmt.Errorf("a change needs a period, not %s", q.Change.On)
			}
			if s.HasRange && ps.HasRange {
				if s.From.After(ps.From) {
					ps.From = s.From
				}
				if s.To.Before(ps.To) {
					ps.To = s.To
				}
			} else if s.HasRange {
				ps.From, ps.To, ps.HasRange = s.From, s.To, true
			}
			return "toscalar(" + base + rangeWhere(m, ps) + cal + pcal + " | summarize todouble(" + m.Expr + "))", nil
		}
		to, err := part(q.Change.To)
		if err != nil {
			return "", err
		}
		fromV, err := part(q.Change.From)
		if err != nil {
			return "", err
		}
		return "let countermark_a = " + to + "; let countermark_b = " + fromV +
			"; print v = iff(countermark_b == 0, real(null), (countermark_a - countermark_b) / countermark_b)", nil
	}
	return base + rangeWhere(m, s) + cal + " | summarize v = " + m.Expr, nil
}

// Execute checks that the query only reads, then runs it.
func (e *Engine) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	check := e.Check
	if check == nil {
		check = readonly.CheckKQL
	}
	if err := check(text); err != nil {
		return nil, err
	}
	return e.Run(ctx, text)
}

// SampleValues lists up to n values of a dimension, biggest first by the
// first measure that has it.
func (e *Engine) SampleValues(ctx context.Context, dim model.Dimension, n int) ([]string, error) {
	var m sqlm.Measure
	found := false
	for _, x := range e.Measures {
		if strings.EqualFold(x.Table, dim.Table) && sqlm.HasDim(x, dim.Column) {
			m, found = x, true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("no measure has %s", dim.Ref())
	}
	k := col(dim.Column)
	q := fmt.Sprintf("%s%s | where isnotempty(%s) | summarize v = %s by k = tostring(%s) | sort by v desc nulls last, k asc | take %d",
		from(m), measureWhere(m), k, m.Expr, k, n)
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
func (e *Engine) DateRange(ctx context.Context, g *sqlm.Group) (time.Time, time.Time, error) {
	d := Ident(g.Date)
	t, err := e.Execute(ctx, Table(g.Table)+" | summarize a = min("+d+"), b = max("+d+")")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if len(t.Rows) != 1 || len(t.Rows[0]) < 2 || t.Rows[0][0].Text == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("%s has no dates in %s", g.Table, g.Date)
	}
	first, err := sqlm.ParseDay(t.Rows[0][0].Text)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	last, err := sqlm.ParseDay(t.Rows[0][1].Text)
	return first, last, err
}

// Probe is a query that returns no rows but fails if the table or any of
// the columns a measure needs is missing.
func (e *Engine) Probe(m sqlm.Measure) string {
	cols := []string{Ident(m.DateColumn)}
	for _, d := range m.Dimensions {
		cols = append(cols, col(d))
	}
	return from(m) + measureWhere(m) + " | project " + strings.Join(cols, ", ") + " | take 0"
}

// Catalogs reads each group's dates. A group whose dates can't be read has
// no calendar, so it writes no period questions.
func (e *Engine) Catalogs(ctx context.Context, groups []*sqlm.Group) []*model.Catalog {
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
	e.once.Do(func() {
		if e.Tables == nil {
			e.tblErr = errors.New("this source can't list its tables")
			return
		}
		e.tables, e.numeric, e.tblErr = e.Tables(ctx)
	})
	if e.tblErr != nil {
		return nil, e.tblErr
	}
	return &model.Catalog{Name: name, Tables: e.tables}, nil
}

// compileTable writes a table-mode query returning v.
func (e *Engine) compileTable(q model.Query) (string, error) {
	var where string
	for _, k := range q.FilterKeys() {
		t, c, ok := model.ParseRef(k)
		if !ok || !strings.EqualFold(t, q.Table) {
			return "", fmt.Errorf("filter %s isn't a column of %s", k, q.Table)
		}
		v := q.Filters[k]
		if e.numeric[k] {
			if _, err := strconv.ParseFloat(v, 64); err == nil {
				where += " | where " + Ident(c) + " == " + v
				continue
			}
		}
		where += " | where tostring(" + Ident(c) + ") == " + Lit(v)
	}
	src := Table(q.Table) + where
	switch q.Agg {
	case model.AggCount:
		return src + " | summarize v = count()", nil
	case model.AggSum:
		return src + " | summarize v = sum(todouble(" + Ident(q.Column) + "))", nil
	case model.AggDistinct:
		c := Ident(q.Column)
		return src + " | where isnotnull(" + c + ") | distinct " + c + " | summarize v = count()", nil
	}
	return "", fmt.Errorf("unknown aggregation %q", q.Agg)
}
