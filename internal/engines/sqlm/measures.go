// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package sqlm works out right answers from measures a person lists in
// countermark.yaml, on a database Countermark reads directly: SQL Server and
// Azure SQL, Postgres, BigQuery, files through DuckDB, and KQL.
//
//	engine:
//	  sqlserver:
//	    server: sales.database.windows.net
//	    database: Sales
//	    measures:
//	      - name: revenue
//	        expr: SUM(amount)
//	        table: dbo.orders
//	        date_column: order_date
//	        fiscal_start_month: 7
//	        dimensions: [region, channel]
//
// With measures, answers are scored (grade A). Without them, the engine
// falls back to table mode: counts, sums and distinct counts on the tables
// it finds (grade C, shown but not scored).
package sqlm

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// Measure is one entry of engine.<name>.measures.
type Measure struct {
	Name        string
	Expr        string // in the source's own dialect, like SUM(amount)
	Table       string // one table or view, like dbo.orders
	DateColumn  string
	FiscalStart int // 1 to 12; 0 or 1 means no fiscal calendar
	Dimensions  []string
	Unit        model.Unit
}

// SettingError is a problem in the measures list.
type SettingError struct{ What, Fix string }

func (e *SettingError) Error() string { return e.What }

var nameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_ ]*$`)

// ParseMeasures reads engine.<engine>.measures. raw is what YAML gave: a
// list of maps. Nil or missing gives no measures.
func ParseMeasures(engine string, raw any) ([]Measure, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, &SettingError{What: "engine." + engine + ".measures isn't a list",
			Fix: "write each measure as a list item with name, expr, table and date_column"}
	}
	var out []Measure
	seen := map[string]bool{}
	for i, item := range list {
		at := fmt.Sprintf("engine.%s.measures[%d]", engine, i)
		m, ok := item.(map[string]any)
		if !ok {
			return nil, &SettingError{What: at + " isn't a map", Fix: "write it like - { name: revenue, expr: SUM(amount), table: orders, date_column: order_date }"}
		}
		str := func(k string) string {
			v, ok := m[k]
			if !ok || v == nil {
				return ""
			}
			return strings.TrimSpace(fmt.Sprint(v))
		}
		for k := range m {
			switch k {
			case "name", "expr", "table", "date_column", "fiscal_start_month", "dimensions", "unit":
			default:
				return nil, &SettingError{What: fmt.Sprintf("%s has %s, which isn't a measure setting", at, k),
					Fix: "use name, expr, table, date_column, fiscal_start_month, dimensions and unit"}
			}
		}
		me := Measure{Name: str("name"), Expr: str("expr"), Table: str("table"), DateColumn: str("date_column")}
		for _, req := range []struct{ k, v string }{{"name", me.Name}, {"expr", me.Expr}, {"table", me.Table}, {"date_column", me.DateColumn}} {
			if req.v == "" {
				return nil, &SettingError{What: at + " has no " + req.k, Fix: "every measure needs name, expr, table and date_column"}
			}
		}
		if me.Name != "" && !nameRE.MatchString(me.Name) {
			return nil, &SettingError{What: fmt.Sprintf("%s.name is %q", at, me.Name), Fix: "start it with a letter and use letters, digits, spaces and _"}
		}
		key := strings.ToLower(me.Name)
		if seen[key] {
			return nil, &SettingError{What: "two measures are named " + me.Name, Fix: "give each measure its own name"}
		}
		seen[key] = true
		if v := str("fiscal_start_month"); v != "" {
			var n int
			if _, err := fmt.Sscan(v, &n); err != nil || n < 1 || n > 12 || fmt.Sprint(n) != v {
				return nil, &SettingError{What: fmt.Sprintf("%s.fiscal_start_month is %s", at, v), Fix: "use a month number from 1 to 12"}
			}
			me.FiscalStart = n
		}
		switch d := m["dimensions"].(type) {
		case nil:
		case []any:
			for _, x := range d {
				s := strings.TrimSpace(fmt.Sprint(x))
				if s == "" || s == me.DateColumn {
					continue
				}
				me.Dimensions = append(me.Dimensions, s)
			}
		default:
			return nil, &SettingError{What: at + ".dimensions isn't a list", Fix: "write it like dimensions: [region, channel]"}
		}
		switch u := str("unit"); u {
		case "":
			me.Unit = unitOf(me.Name, me.Expr)
		case "currency", "count", "percent", "number":
			me.Unit = model.Unit(u)
		default:
			return nil, &SettingError{What: fmt.Sprintf("%s.unit is %s", at, u), Fix: "use currency, count, percent or number"}
		}
		out = append(out, me)
	}
	return out, nil
}

var (
	pctWords   = regexp.MustCompile(`(^|_| )(pct|percent|percentage|rate|ratio|margin|share)($|_| )`)
	moneyWords = regexp.MustCompile(`(^|_| )(revenue|amount|cost|costs|price|sales|profit|spend|value|income|aov|usd|eur|gbp)($|_| )`)
	countWords = regexp.MustCompile(`(^|_| )(count|orders|customers|users|units|quantity|qty|items|visits|sessions|transactions)($|_| )`)
)

// unitOf guesses a measure's unit from its name, and from COUNT in its
// expression.
func unitOf(name, expr string) model.Unit {
	n := strings.ToLower(name)
	switch {
	case pctWords.MatchString(n):
		return model.UnitPercent
	case moneyWords.MatchString(n):
		return model.UnitCurrency
	case countWords.MatchString(n), strings.HasPrefix(strings.ToUpper(strings.TrimSpace(expr)), "COUNT"):
		return model.UnitCount
	}
	return model.UnitNumber
}

// Calendar fields, written after the date column: orders[order_date.year].
const (
	yearField       = ".year"
	quarterField    = ".quarter"
	monthField      = ".month"
	fiscalYearField = ".fiscal_year"
	fiscalQtrField  = ".fiscal_quarter"
)

// Group is measures that share a table, date column, fiscal year and
// dimensions. Each group is one catalog, so every question pairs a measure
// only with dimensions and dates it has.
type Group struct {
	Key      string
	Table    string
	Date     string
	Fiscal   int
	Dims     []string
	Measures []Measure
}

// Groups splits measures into groups, in the order they were listed.
func Groups(ms []Measure) []*Group {
	var out []*Group
	idx := map[string]*Group{}
	for _, m := range ms {
		dims := append([]string{}, m.Dimensions...)
		sort.Strings(dims)
		key := fmt.Sprintf("%s|%s|%d|%s", strings.ToLower(m.Table), strings.ToLower(m.DateColumn), fiscalOf(m.FiscalStart), strings.Join(dims, ","))
		g, ok := idx[key]
		if !ok {
			g = &Group{Key: key, Table: m.Table, Date: m.DateColumn, Fiscal: fiscalOf(m.FiscalStart), Dims: dims}
			idx[key] = g
			out = append(out, g)
		}
		g.Measures = append(g.Measures, m)
	}
	return out
}

func fiscalOf(n int) int {
	if n < 2 {
		return 0
	}
	return n
}

// Catalog is the group's measures, dimensions and calendar, with no dates
// yet: the engine's DateRange fills those in.
func (g *Group) Catalog() *model.Catalog {
	cat := &model.Catalog{Name: g.Table}
	for _, m := range g.Measures {
		cat.Measures = append(cat.Measures, model.Measure{Name: m.Name, Table: g.Table, Expression: m.Expr, Unit: m.Unit,
			Spoken: strings.ReplaceAll(m.Name, "_", " ")})
	}
	for _, d := range g.Dims {
		noun := strings.ToLower(strings.ReplaceAll(d, "_", " "))
		cat.Dimensions = append(cat.Dimensions, model.Dimension{Table: g.Table, Column: d, Noun: noun, Plural: pluralOf(noun)})
	}
	cal := &model.Calendar{Table: g.Table, DateColumn: g.Date,
		Year: g.Date + yearField, Quarter: g.Date + quarterField, Month: g.Date + monthField,
		QuarterFormat: "%d", MonthFormat: "2006-01"}
	if g.Fiscal > 1 {
		cal.FiscalYear, cal.FiscalQtr, cal.FiscalStart = g.Date+fiscalYearField, g.Date+fiscalQtrField, g.Fiscal
		cal.FiscalYearFormat, cal.FiscalQtrFormat = "%d", "%d"
	}
	cat.Calendar = cal
	return cat
}

func pluralOf(noun string) string {
	switch {
	case strings.HasSuffix(noun, "s"):
		return noun
	case len(noun) > 1 && strings.HasSuffix(noun, "y") && !strings.ContainsAny(noun[len(noun)-2:len(noun)-1], "aeiou"):
		return noun[:len(noun)-1] + "ies"
	}
	return noun + "s"
}
