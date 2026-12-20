// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package history

import (
	"context"
	"regexp"
	"strings"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/sqlparse"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
)

// SQL is the history of a SQL engine: Postgres pg_stat_statements, SQL
// Server Query Store, BigQuery INFORMATION_SCHEMA.JOBS_BY_USER, as
// discovery's reader for that engine reads them. It reads KQL history too,
// .show queries on Azure Data Explorer and Fabric Eventhouse, which the KQL
// reader keeps as definitions in KQL. ReadCatalog reads the
// database once; a catalog discovery already read is handed over as it is
// with Catalog.
type SQL struct {
	ReadCatalog func(ctx context.Context) (*discover.Catalog, error)
}

// Read reads the catalog and turns its history into uses.
func (s SQL) Read(ctx context.Context) (*Read, error) {
	cat, err := s.ReadCatalog(ctx)
	if err != nil {
		return nil, err
	}
	return FromSQL(cat), nil
}

// Catalog is a Source for a catalog already read, so gen --discover
// --from-history reads the database once.
func Catalog(cat *discover.Catalog) Source {
	return SQL{ReadCatalog: func(context.Context) (*discover.Catalog, error) { return cat, nil }}
}

// unreadHistory picks out what the sign-in couldn't read of the history.
var unreadHistory = regexp.MustCompile(`(?i)pg_stat_statements|query store|jobs_by_user|\.show queries|keeps no history`)

// FromSQL turns the history in a catalog into uses, with the same parser
// and the same rules discovery uses: SQL it can't read with certainty and
// Countermark's own queries are counted and left out. History in KQL is
// read with the KQL parser, into the same tree.
func FromSQL(cat *discover.Catalog) *Read {
	r := &Read{Dropped: map[string]int{}}
	if cat == nil {
		return r
	}
	for _, u := range cat.Unread {
		if unreadHistory.MatchString(u) {
			r.Unread = append(r.Unread, u)
		}
	}
	for _, d := range cat.Defs {
		if d.Kind != "history" {
			continue
		}
		r.Statements++
		var sel *sqlparse.Select
		var err error
		if d.Lang == "kql" {
			sel, err = sqlparse.ParseKQL(d.SQL)
		} else {
			sel, err = sqlparse.ParseDateParts(d.SQL)
		}
		if err != nil {
			r.Dropped[ReasonUnreadable]++
			continue
		}
		if discover.OwnQuery(sel) {
			r.Dropped[ReasonOwn]++
			continue
		}
		uses, why := sqlUses(cat, sel)
		if why != "" {
			r.Dropped[why]++
			continue
		}
		for i := range uses {
			uses[i].Runs = max(d.Runs, 1)
		}
		r.Uses = append(r.Uses, uses...)
	}
	return r
}

// sqlUses reads the aggregates of one statement and what it asked about.
func sqlUses(cat *discover.Catalog, sel *sqlparse.Select) ([]Use, string) {
	from := cat.Table(sel.From.Name)
	if from == nil {
		return nil, ReasonNoTable
	}
	if len(sel.Joins) > 0 {
		return nil, ReasonJoin
	}
	norm := plainer(sel, from)
	var where []Cond
	for _, c := range sqlparse.Conjuncts(norm(sel.Where)) {
		where = append(where, sqlCond(c, from))
	}
	var groups []string
	other := false
	for _, g := range sel.GroupBy {
		g = norm(g)
		if l, ok := g.(sqlparse.Lit); ok && l.Kind == "number" {
			// GROUP BY 1 names the first item.
			n, ok := whole(l.Text)
			if !ok || n < 1 || n > len(sel.Items) {
				other = true
				continue
			}
			g = norm(sel.Items[n-1].Expr)
		}
		col, ok := g.(sqlparse.Col)
		if !ok || col.Qual != "" {
			other = true
			continue
		}
		tc, ok := from.Col(col.Name)
		if !ok || tc.Kind == discover.KindDate {
			other = true
			continue
		}
		groups = append(groups, tc.Name)
	}
	var out []Use
	for _, it := range sel.Items {
		agg, filter, ok := discover.Aggregate(norm(it.Expr))
		if !ok || !onTable(agg.Arg, from) || !onTable(filter, from) {
			continue
		}
		u := Use{Table: from.Name, Agg: aggKey(agg), GroupBy: groups, GroupOther: other}
		u.Where = append(u.Where, where...)
		for _, c := range sqlparse.Conjuncts(filter) {
			u.Where = append(u.Where, sqlCond(c, from))
		}
		out = append(out, u)
	}
	if len(out) == 0 {
		return nil, ReasonNoAggregate
	}
	return out, ""
}

func aggKey(a sqlparse.Agg) string {
	if a.Star {
		return a.Func + "(*)"
	}
	return a.String()
}

// onTable says whether every column e reads is a plain column of t.
func onTable(e sqlparse.Expr, t *discover.Table) bool {
	for _, c := range sqlparse.Columns(e) {
		if c.Qual != "" {
			return false
		}
		if _, ok := t.Col(c.Name); !ok {
			return false
		}
	}
	return true
}

// plainer writes a column named by its table, orders.status or o.status,
// as plain status, and drops a cast to text on a text column, the way
// Postgres stores (status)::text, so conditions compare with a measure's
// filter however they were written.
func plainer(sel *sqlparse.Select, t *discover.Table) func(sqlparse.Expr) sqlparse.Expr {
	quals := map[string]bool{strings.ToLower(sel.From.Ref()): true, strings.ToLower(sel.From.Name): true, strings.ToLower(t.Name): true}
	return func(e sqlparse.Expr) sqlparse.Expr {
		return sqlparse.Map(e, func(x sqlparse.Expr) sqlparse.Expr {
			if col, ok := x.(sqlparse.Col); ok && col.Qual != "" && quals[strings.ToLower(col.Qual)] {
				if _, ok := t.Col(col.Name); ok {
					return sqlparse.Col{Name: col.Name}
				}
			}
			c, ok := x.(sqlparse.Cast)
			if !ok || !sqlparse.TextType(c.Type) {
				return x
			}
			switch v := c.X.(type) {
			case sqlparse.Col:
				if tc, ok := t.Col(v.Name); ok && v.Qual == "" && tc.Kind == discover.KindText {
					return v
				}
			case sqlparse.Lit:
				if v.Kind == "string" || v.Kind == "param" {
					return v
				}
			}
			return x
		})
	}
}

var dayLike = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)

// sqlCond reads one condition: column = value, a condition on a date
// column, or anything else, which only its key describes.
func sqlCond(c sqlparse.Expr, t *discover.Table) Cond {
	out := Cond{Key: c.String()}
	if col, dc, ok := sqlDate(c, t); ok {
		out.Column, out.Date = col, dc
		out.Param = dc.Value == "?" || dc.Hi == "?"
		return out
	}
	b, ok := c.(sqlparse.Bin)
	if !ok || b.Op != "=" {
		return out
	}
	l, r := b.L, b.R
	if _, ok := l.(sqlparse.Col); !ok {
		l, r = r, l
	}
	col, ok := l.(sqlparse.Col)
	if !ok || col.Qual != "" {
		return out
	}
	tc, ok := t.Col(col.Name)
	if !ok {
		return out
	}
	lit, ok := r.(sqlparse.Lit)
	if !ok {
		return out
	}
	switch lit.Kind {
	case "string", "number", "bool":
		out.Column, out.Value = tc.Name, lit.Text
	case "param":
		out.Column, out.Param = tc.Name, true
	}
	return out
}

var flip = map[string]string{"=": "=", "<": ">", ">": "<", "<=": ">=", ">=": "<="}

// sqlDate reads a condition on a date column of t: d >= '2025-01-01',
// d BETWEEN a AND b, YEAR(d) = 2025, DATEPART(quarter, d) = 1,
// date_part('month', d) = 3.
func sqlDate(c sqlparse.Expr, t *discover.Table) (string, *DateCond, bool) {
	dateCol := func(e sqlparse.Expr) (string, bool) {
		col, ok := e.(sqlparse.Col)
		if !ok || col.Qual != "" {
			return "", false
		}
		tc, ok := t.Col(col.Name)
		return tc.Name, ok && tc.Kind == discover.KindDate
	}
	bound := func(e sqlparse.Expr) (string, bool) {
		if cs, ok := e.(sqlparse.Cast); ok {
			e = cs.X
		}
		l, ok := e.(sqlparse.Lit)
		switch {
		case !ok:
			return "", false
		case l.Kind == "param":
			return "?", true
		case l.Kind == "date" || l.Kind == "string" && dayLike.MatchString(l.Text):
			return l.Text, true
		}
		return "", false
	}
	part := func(e sqlparse.Expr) (string, string, bool) {
		call, ok := e.(sqlparse.Call)
		if !ok {
			return "", "", false
		}
		var p string
		var arg sqlparse.Expr
		switch strings.ToUpper(call.Name) {
		case "YEAR", "QUARTER", "MONTH":
			if len(call.Args) != 1 {
				return "", "", false
			}
			p, arg = strings.ToLower(call.Name), call.Args[0]
		case "DATEPART", "DATE_PART":
			if len(call.Args) != 2 {
				return "", "", false
			}
			switch a := call.Args[0].(type) {
			case sqlparse.Col:
				p = a.Name
			case sqlparse.Lit:
				p = a.Text
			}
			p = map[string]string{"year": "year", "yy": "year", "yyyy": "year", "quarter": "quarter", "qq": "quarter", "q": "quarter",
				"month": "month", "mm": "month", "m": "month"}[strings.ToLower(p)]
			arg = call.Args[1]
		default:
			return "", "", false
		}
		col, ok := dateCol(arg)
		return col, p, ok && p != ""
	}
	number := func(e sqlparse.Expr) (string, bool) {
		l, ok := e.(sqlparse.Lit)
		if !ok {
			return "", false
		}
		switch l.Kind {
		case "number":
			return l.Text, true
		case "param":
			return "?", true
		}
		return "", false
	}
	switch x := c.(type) {
	case sqlparse.Bin:
		op, ok := flip[x.Op]
		if !ok {
			return "", nil, false
		}
		if col, ok := dateCol(x.L); ok {
			if v, ok := bound(x.R); ok {
				return col, &DateCond{Op: x.Op, Value: v}, true
			}
		}
		if col, ok := dateCol(x.R); ok {
			if v, ok := bound(x.L); ok {
				return col, &DateCond{Op: op, Value: v}, true
			}
		}
		if col, p, ok := part(x.L); ok {
			if v, ok := number(x.R); ok {
				return col, &DateCond{Part: p, Op: x.Op, Value: v}, true
			}
		}
		if col, p, ok := part(x.R); ok {
			if v, ok := number(x.L); ok {
				return col, &DateCond{Part: p, Op: op, Value: v}, true
			}
		}
	case sqlparse.Between:
		if x.Not {
			return "", nil, false
		}
		if col, ok := dateCol(x.X); ok {
			lo, ok1 := bound(x.Lo)
			hi, ok2 := bound(x.Hi)
			if ok1 && ok2 {
				return col, &DateCond{Op: "between", Value: lo, Hi: hi}, true
			}
		}
	}
	return "", nil, false
}

// ParseDef reads a measure's expression and filter in its engine's SQL,
// in the same normal form as a Use. ok is false for an expression that
// isn't one aggregate, which history can't be matched to.
func ParseDef(expr, filter string) (Def, bool) {
	q := "SELECT " + expr + " FROM t"
	if strings.TrimSpace(filter) != "" {
		q += " WHERE " + filter
	}
	sel, err := sqlparse.Parse(q)
	if err != nil || len(sel.Items) != 1 {
		return Def{}, false
	}
	agg, f, ok := discover.Aggregate(sel.Items[0].Expr)
	if !ok {
		return Def{}, false
	}
	d := Def{Agg: aggKey(agg)}
	for _, c := range append(sqlparse.Conjuncts(sel.Where), sqlparse.Conjuncts(f)...) {
		d.Filters = append(d.Filters, c.String())
	}
	return d, true
}

// ParseKQLDef reads a measure's expression and filter written in KQL, in
// the same normal form as a Use read from KQL history.
func ParseKQLDef(expr, filter string) (Def, bool) {
	q := "t"
	if strings.TrimSpace(filter) != "" {
		q += " | where " + filter
	}
	q += " | summarize " + expr
	sel, err := sqlparse.ParseKQL(q)
	if err != nil || len(sel.Items) != 1 {
		return Def{}, false
	}
	agg, f, ok := discover.Aggregate(sel.Items[0].Expr)
	if !ok {
		return Def{}, false
	}
	d := Def{Agg: aggKey(agg)}
	for _, c := range append(sqlparse.Conjuncts(sel.Where), sqlparse.Conjuncts(f)...) {
		d.Filters = append(d.Filters, c.String())
	}
	return d, true
}

// Measures turns the measures of a SQL engine into what history is
// matched to: each one's own definition and its alternatives, and its
// dimensions on its own table.
func Measures(ms []sqlm.Measure) []Measure { return measuresWith(ms, ParseDef) }

// KQLMeasures is Measures for measures written in KQL.
func KQLMeasures(ms []sqlm.Measure) []Measure { return measuresWith(ms, ParseKQLDef) }

func measuresWith(ms []sqlm.Measure, parse func(expr, filter string) (Def, bool)) []Measure {
	var out []Measure
	for _, m := range ms {
		hm := Measure{Name: m.Name, Table: m.Table, DateColumn: m.DateColumn, FiscalStart: m.FiscalStart}
		if d, ok := parse(m.Expr, m.Filter); ok {
			hm.Defs = append(hm.Defs, d)
		}
		for _, a := range m.Alts {
			expr := a.Expr
			if expr == "" {
				expr = m.Expr
			}
			if d, ok := parse(expr, a.Filter); ok {
				hm.Defs = append(hm.Defs, d)
			}
		}
		for _, d := range m.Dimensions {
			if !strings.Contains(d, ".") {
				hm.Dims = append(hm.Dims, d)
			}
		}
		out = append(out, hm)
	}
	return out
}
