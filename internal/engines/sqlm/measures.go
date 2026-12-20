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
// A retail calendar (4-4-5, 4-5-4 or 5-4-4 periods, 52 or 53-week years)
// comes from a calendar table instead of fiscal_start_month:
//
//	calendar: { table: dbo.dim_date, date_column: day, fiscal_year: fiscal_year, fiscal_period: fiscal_period }
//
// With measures, answers are scored (grade A). Without them, the engine
// falls back to table mode: counts, sums and distinct counts on the tables
// it finds (grade C, shown but not scored).
package sqlm

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

// Measure is one entry of engine.<name>.measures.
type Measure struct {
	Name        string
	Expr        string // in the source's own dialect, like SUM(amount)
	Table       string // one table or view, like dbo.orders
	DateColumn  string
	FiscalStart int // 1 to 12; 0 or 1 means no fiscal calendar
	// Calendar is a calendar table that defines fiscal years, quarters,
	// periods and weeks. A fiscal question joins the measure's table to
	// it on DateColumn.
	Calendar   *retailcal.Spec
	Dimensions []string
	Unit       model.Unit
	// Filter is a condition every row must meet, in the source's own SQL:
	// status <> 'cancelled'.
	Filter string
	// Joins take the table to dimension tables, many rows to one. A
	// dimension on a joined table is written table.column.
	Joins []Join
	// Evidence says where a discovered measure was found. Empty for a
	// measure a person wrote.
	Evidence string
	// Grade is B for a measure found in views, routines or history, C for
	// one from the schema only. Empty is a measure a person wrote: A.
	Grade model.Grade
	// Alts are other definitions with less evidence. Each one's right
	// answer is worked out too; an agent that gives one is ambiguous.
	Alts []Alt
	// keyDate is the date column period filters name, when an alternative
	// counts periods by another column.
	keyDate string
}

// Join is one many-to-one join from a measure's table.
type Join struct {
	Table  string
	On     [][2]string // pairs of this table's column, the joined table's column
	Filter string      // a condition on the joined table, like is_current = 1
}

// Alt is another definition of a measure.
type Alt struct {
	Label      string
	Expr       string // empty: the measure's own
	Filter     string // the whole filter for this definition; empty is none
	DateColumn string // empty: the measure's own
}

// AltSep joins a measure's name and an alternative's number, counted
// from 1: revenue~1 is the first alternative.
const AltSep = "~"

// SettingError is a problem in the measures list.
type SettingError struct{ What, Fix string }

func (e *SettingError) Error() string { return e.What }

var nameRE = regexp.MustCompile(`^\pL[\pL\pN_ ]*$`)

// measureKeys and calendarKeys are the settings a measure and its calendar
// take. config/schema.json lists the same ones.
var (
	measureKeys = []string{"name", "expr", "table", "date_column", "fiscal_start_month", "calendar", "dimensions", "unit",
		"filter", "joins", "evidence", "grade", "alternatives"}
	calendarKeys = []string{"table", "date_column", "fiscal_year", "fiscal_period", "fiscal_quarter", "fiscal_week"}
)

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
			switch {
			case slices.Contains(measureKeys, k):
			default:
				return nil, &SettingError{What: fmt.Sprintf("%s has %s, which isn't a measure setting", at, k),
					Fix: "use name, expr, table, date_column, fiscal_start_month, calendar, dimensions, unit, filter, joins, evidence, grade and alternatives"}
			}
		}
		me := Measure{Name: str("name"), Expr: str("expr"), Table: str("table"), DateColumn: str("date_column"),
			Filter: str("filter"), Evidence: str("evidence")}
		switch g := str("grade"); g {
		case "":
		case "B", "C":
			if me.Evidence == "" && g == "B" {
				return nil, &SettingError{What: at + " has grade B but no evidence", Fix: "a measure you wrote is grade A: take grade out"}
			}
			me.Grade = model.Grade(g)
		case "A":
		default:
			return nil, &SettingError{What: fmt.Sprintf("%s.grade is %s", at, g), Fix: "take grade out for a measure you wrote, or use B or C for a discovered one"}
		}
		if err := parseJoins(at, m["joins"], &me); err != nil {
			return nil, err
		}
		if err := parseAlts(at, m["alternatives"], &me); err != nil {
			return nil, err
		}
		for _, req := range []struct{ k, v string }{{"name", me.Name}, {"expr", me.Expr}, {"table", me.Table}, {"date_column", me.DateColumn}} {
			if req.v == "" {
				return nil, &SettingError{What: at + " has no " + req.k, Fix: "every measure needs name, expr, table and date_column"}
			}
		}
		if me.Name != "" && !nameRE.MatchString(me.Name) {
			return nil, &SettingError{What: fmt.Sprintf("%s.name is %q", at, me.Name), Fix: "start it with a letter and use letters, digits, spaces and _"}
		}
		for _, d := range dimsOf(m["dimensions"]) {
			if i := strings.Index(d, "."); i > 0 && !joined(me, d[:i]) {
				return nil, &SettingError{What: fmt.Sprintf("%s has the dimension %s, but no join to %s", at, d, d[:i]),
					Fix: "add the table under joins:, or use a column of " + me.Table}
			}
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
		if err := parseCalendar(at, m["calendar"], &me); err != nil {
			return nil, err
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

func dimsOf(raw any) []string {
	list, _ := raw.([]any)
	var out []string
	for _, x := range list {
		out = append(out, strings.TrimSpace(fmt.Sprint(x)))
	}
	return out
}

// joined says whether the measure joins a table whose last name part is short.
func joined(m Measure, short string) bool {
	for _, j := range m.Joins {
		if strings.EqualFold(lastPart(j.Table), short) {
			return true
		}
	}
	return false
}

func lastPart(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

func parseJoins(at string, raw any, me *Measure) error {
	if raw == nil {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return &SettingError{What: at + ".joins isn't a list", Fix: "write each join as - { table: sales.customers, on: [[customer_id, id]] }"}
	}
	for i, x := range list {
		jat := fmt.Sprintf("%s.joins[%d]", at, i)
		m, ok := x.(map[string]any)
		if !ok {
			return &SettingError{What: jat + " isn't a map", Fix: "write it as { table: sales.customers, on: [[customer_id, id]] }"}
		}
		j := Join{Table: strings.TrimSpace(fmt.Sprint(m["table"])), Filter: strings.TrimSpace(fmt.Sprint(orEmpty(m["filter"])))}
		for k := range m {
			if k != "table" && k != "on" && k != "filter" && k != "inferred" {
				return &SettingError{What: fmt.Sprintf("%s has %s, which isn't a join setting", jat, k), Fix: "use table, on and filter"}
			}
		}
		pairs, _ := m["on"].([]any)
		for _, p := range pairs {
			pp, ok := p.([]any)
			if !ok || len(pp) != 2 {
				return &SettingError{What: jat + ".on isn't a list of pairs", Fix: "write it as on: [[customer_id, id]]: this table's column, then the joined table's"}
			}
			j.On = append(j.On, [2]string{strings.TrimSpace(fmt.Sprint(pp[0])), strings.TrimSpace(fmt.Sprint(pp[1]))})
		}
		if j.Table == "" || j.Table == "<nil>" || len(j.On) == 0 {
			return &SettingError{What: jat + " needs a table and on", Fix: "write it as { table: sales.customers, on: [[customer_id, id]] }"}
		}
		me.Joins = append(me.Joins, j)
	}
	return nil
}

// parseCalendar reads a measure's calendar: a table, its date column, and
// its fiscal year and period columns, with fiscal_quarter and fiscal_week
// when it has them.
func parseCalendar(at string, raw any, me *Measure) error {
	if raw == nil {
		return nil
	}
	fix := "write it as calendar: { table: dbo.dim_date, date_column: day, fiscal_year: fiscal_year, fiscal_period: fiscal_period }"
	m, ok := raw.(map[string]any)
	if !ok {
		return &SettingError{What: at + ".calendar isn't a map", Fix: fix}
	}
	s := func(k string) string { return strings.TrimSpace(fmt.Sprint(orEmpty(m[k]))) }
	for k := range m {
		switch {
		case slices.Contains(calendarKeys, k):
		default:
			return &SettingError{What: fmt.Sprintf("%s.calendar has %s, which isn't a calendar setting", at, k),
				Fix: "use table, date_column, fiscal_year, fiscal_period, fiscal_quarter and fiscal_week"}
		}
	}
	c := &retailcal.Spec{Table: s("table"), Date: s("date_column"), Year: s("fiscal_year"), Period: s("fiscal_period"),
		Quarter: s("fiscal_quarter"), Week: s("fiscal_week")}
	for _, req := range []struct{ k, v string }{{"table", c.Table}, {"date_column", c.Date}, {"fiscal_year", c.Year}, {"fiscal_period", c.Period}} {
		if req.v == "" {
			return &SettingError{What: at + ".calendar has no " + req.k, Fix: fix}
		}
	}
	if me.FiscalStart > 1 {
		return &SettingError{What: at + " has both fiscal_start_month and calendar",
			Fix: "use fiscal_start_month for a fiscal year that starts on the 1st of a month, or calendar for a 4-4-5 or 53-week calendar, not both"}
	}
	me.Calendar = c
	return nil
}

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}

func parseAlts(at string, raw any, me *Measure) error {
	if raw == nil {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return &SettingError{What: at + ".alternatives isn't a list", Fix: "write each one as - { label: with no filter, filter: \"\" }"}
	}
	for i, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			return &SettingError{What: fmt.Sprintf("%s.alternatives[%d] isn't a map", at, i), Fix: "write it as { label: with no filter, filter: \"\" }"}
		}
		s := func(k string) string { return strings.TrimSpace(fmt.Sprint(orEmpty(m[k]))) }
		for k := range m {
			switch k {
			case "label", "expr", "filter", "date_column":
			default:
				return &SettingError{What: fmt.Sprintf("%s.alternatives[%d] has %s", at, i, k), Fix: "use label, expr, filter and date_column"}
			}
		}
		a := Alt{Label: s("label"), Expr: s("expr"), Filter: s("filter"), DateColumn: s("date_column")}
		if a.Label == "" {
			return &SettingError{What: fmt.Sprintf("%s.alternatives[%d] has no label", at, i), Fix: "say in a few words how it differs, like: with no filter"}
		}
		me.Alts = append(me.Alts, a)
	}
	return nil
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
	// With a calendar table only.
	fiscalPeriodField = ".fiscal_period"
	fiscalWeekField   = ".fiscal_week"
)

// Group is measures that share a table, date column, fiscal year and
// dimensions. Each group is one catalog, so every question pairs a measure
// only with dimensions and dates it has.
type Group struct {
	Key      string
	Table    string
	Date     string
	Fiscal   int
	Calendar *retailcal.Spec
	Dims     []string
	Measures []Measure
	Grade    model.Grade
}

// Groups splits measures into groups, in the order they were listed.
func Groups(ms []Measure) []*Group {
	var out []*Group
	idx := map[string]*Group{}
	for _, m := range ms {
		dims := append([]string{}, m.Dimensions...)
		sort.Strings(dims)
		grade := m.Grade
		if grade == "" {
			grade = model.GradeA
		}
		cal := ""
		if m.Calendar != nil {
			c := m.Calendar
			cal = strings.ToLower(strings.Join([]string{c.Table, c.Date, c.Year, c.Period, c.Quarter, c.Week}, ","))
		}
		key := fmt.Sprintf("%s|%s|%d|%s|%s|%s", strings.ToLower(m.Table), strings.ToLower(m.DateColumn), fiscalOf(m.FiscalStart), strings.Join(dims, ","), grade, cal)
		g, ok := idx[key]
		if !ok {
			g = &Group{Key: key, Table: m.Table, Date: m.DateColumn, Fiscal: fiscalOf(m.FiscalStart), Calendar: m.Calendar, Dims: dims, Grade: grade}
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
		if i := strings.Index(noun, "."); i > 0 {
			// customers.segment is the customer segment.
			noun = singular(noun[:i]) + " " + noun[i+1:]
		}
		cat.Dimensions = append(cat.Dimensions, model.Dimension{Table: g.Table, Column: d, Noun: noun, Plural: pluralOf(noun)})
	}
	cal := &model.Calendar{Table: g.Table, DateColumn: g.Date,
		Year: g.Date + yearField, Quarter: g.Date + quarterField, Month: g.Date + monthField,
		QuarterFormat: "%d", MonthFormat: "2006-01"}
	if g.Fiscal > 1 {
		cal.FiscalYear, cal.FiscalQtr, cal.FiscalStart = g.Date+fiscalYearField, g.Date+fiscalQtrField, g.Fiscal
		cal.FiscalYearFormat, cal.FiscalQtrFormat = "%d", "%d"
	}
	if c := g.Calendar; c != nil {
		// The engine's Catalogs reads the calendar into cal.Retail; until
		// then, and if it can't, there are no fiscal questions.
		cal.FiscalYear, cal.FiscalQtr = g.Date+fiscalYearField, g.Date+fiscalQtrField
		cal.FiscalYearFormat, cal.FiscalQtrFormat = "%d", "%d"
		cal.FiscalPeriod = g.Date + fiscalPeriodField
		if c.Week != "" {
			cal.FiscalWeek = g.Date + fiscalWeekField
		}
	}
	cat.Calendar = cal
	return cat
}

func singular(noun string) string {
	switch {
	case strings.HasSuffix(noun, "ies") && len(noun) > 3:
		return noun[:len(noun)-3] + "y"
	case strings.HasSuffix(noun, "ses"), strings.HasSuffix(noun, "xes"):
		return noun[:len(noun)-2]
	case strings.HasSuffix(noun, "s") && !strings.HasSuffix(noun, "ss"):
		return noun[:len(noun)-1]
	}
	return noun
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

// Describe names a measure's definition for a report, like
// "revenue in countermark.yaml: SUM(net_amount) on orders where status <> 'cancelled'".
// When another definition counts periods by another date column, it says
// which one this one uses: "... by rental_date".
func Describe(m Measure) string {
	s := m.Name + " in countermark.yaml: " + m.Expr + " on " + m.Table
	if m.Filter != "" {
		s += " where " + m.Filter
	}
	for _, a := range m.Alts {
		if a.DateColumn != "" && !strings.EqualFold(a.DateColumn, m.DateColumn) && m.DateColumn != "" {
			s += " by " + m.DateColumn
			break
		}
	}
	return s
}
