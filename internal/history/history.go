// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package history turns the queries people ran into the questions they
// ask: which measure, which filter value, which period and which grouping,
// ranked by how often the queries ran. It reads no database itself. Each
// engine reads its own history and hands over what every statement asked,
// as a Use, so SQL engines and KQL share one ranking and one set of
// privacy rules.
//
// Query text never leaves an engine's reader: a Use holds only the parts a
// question needs, and a pick holds only counts. No language model is
// involved.
package history

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/model"
)

// Use is one aggregate a statement from history computed, and what it
// asked about.
type Use struct {
	// Table is the table the statement reads, as the engine's catalog names it.
	Table string
	// Agg is the aggregate in one normal form: SUM(amount), COUNT(*),
	// COUNT(DISTINCT customer_id). It's compared with each measure's.
	Agg string
	// Where is every condition the statement had, split on AND.
	Where []Cond
	// GroupBy lists the plain columns of Table the statement grouped by.
	GroupBy []string
	// GroupOther is set when it grouped by anything else: a month, an
	// expression.
	GroupOther bool
	// Runs is how many times the statement ran.
	Runs int64
}

// Cond is one condition of a statement.
type Cond struct {
	// Key is the condition in one normal form, compared with the conditions
	// of a measure's own filter.
	Key string
	// Column and Value are set for column = value.
	Column string
	Value  string
	// Param is set when the value is a placeholder: history kept no value.
	Param bool
	// Date is set for a condition on a date column; Column names it.
	Date *DateCond
}

// DateCond is a condition on a date column.
type DateCond struct {
	// Part is empty when the date itself is compared, else year, quarter
	// or month: YEAR(order_date) = 2025.
	Part string
	// Op is =, >=, >, < or <=, or between.
	Op string
	// Value is a day like 2025-01-01, or a time on it, with no Part; a
	// whole number with a Part. Hi is BETWEEN's upper bound.
	Value, Hi string
}

// Read is what an engine read from its history.
type Read struct {
	Uses []Use
	// Statements counts the statements read from history.
	Statements int
	// Dropped counts statements left out before any measure was matched,
	// by reason: Countermark's own queries, SQL the parser can't read with
	// certainty, and so on.
	Dropped map[string]int
	// Unread says what the sign-in couldn't read of the history.
	Unread []string
}

// Source reads an engine's query history. SQL engines read it with their
// discovery reader (see SQL); others add their own.
type Source interface {
	Read(ctx context.Context) (*Read, error)
}

// Measure is a measure in countermark.yaml, as history is matched to it.
type Measure struct {
	Name  string
	Table string
	// Defs is the measure's own definition first, then its alternatives.
	Defs []Def
	// Dims are the dimensions on Table itself, by column name.
	Dims        []string
	DateColumn  string
	FiscalStart int // 1 to 12; 0 or 1 is no fiscal calendar
}

// Def is one definition of a measure: its aggregate and the conditions of
// its filter, in the same normal form as a Use.
type Def struct {
	Agg     string
	Filters []string
}

// PostgresNote says what history can't give on Postgres. pg_stat_statements
// keeps each query normalised, with its values replaced by $1, $2.
const PostgresNote = "On Postgres, pg_stat_statements keeps queries without their values, so history gives groupings, like the top regions by revenue, but no filter values. A date in a query isn't kept either, so those questions use the latest full year."

// KQLNote says what history covers on Azure Data Explorer and Fabric
// Eventhouse: .show queries lists only the sign-in's own queries, unless it
// may see everyone's.
const KQLNote = "On KQL, .show queries lists the queries your own sign-in ran, unless it's a database admin or monitor, so history covers only those."

// NoteFor says what history can't give on an engine, like postgres, or ""
// when it gives everything it reads.
func NoteFor(engine string) string {
	switch engine {
	case "postgres":
		return PostgresNote
	case "kql":
		return KQLNote
	}
	return ""
}

// Why a statement or a pick is left out. Each is counted and shown; none
// is ever guessed past.
const (
	ReasonOwn         = "a query Countermark sent"
	ReasonUnreadable  = "SQL outside what Countermark reads with certainty"
	ReasonNoTable     = "a query on a table not in the catalog"
	ReasonJoin        = "a query with a join"
	ReasonNoAggregate = "a query with no aggregate Countermark can use"
	ReasonNoMeasure   = "no measure in countermark.yaml reads that table with that aggregate"
	ReasonNotDim      = "a filter on a column that isn't a dimension of the measure"
	ReasonCondition   = "a condition Countermark can't ask about"
	ReasonTwoFilters  = "more than one filter"
	ReasonParam       = "a filter value history didn't keep"
	ReasonPrivate     = "a private column"
	ReasonPersonal    = "a value that looks like personal data"
	ReasonTrueFalse   = "a true or false value"
	ReasonPeriod      = "a date range that isn't a year, quarter or month"
	ReasonOtherDate   = "a date filter on another date column"
	ReasonGrouping    = "grouped by something other than one dimension"
	ReasonBoth        = "a filter and a grouping together"
)

// Units of a HistoryPeriod.
const (
	UnitYear          = "year"
	UnitQuarter       = "quarter"
	UnitMonth         = "month"
	UnitFiscalYear    = "fiscal_year"
	UnitFiscalQuarter = "fiscal_quarter"
)

// Plan is what history asks, ranked.
type Plan struct {
	// Picks are the questions, most run first. Ties go by measure,
	// dimension, value and period, so the same history always gives the
	// same order.
	Picks []model.HistoryPick
	// Matched counts the uses that became a pick.
	Matched int
	// Dropped counts what was left out, by reason, with the reader's.
	Dropped map[string]int
}

// PlanFor matches every use to a measure, works out what it asked, drops
// what isn't safe or can't be asked, and ranks what's left by how often it
// ran.
func PlanFor(r *Read, ms []Measure) Plan {
	p := Plan{Dropped: map[string]int{}}
	if r == nil {
		return p
	}
	for k, n := range r.Dropped {
		p.Dropped[k] += n
	}
	byKey := map[string]*model.HistoryPick{}
	for _, u := range r.Uses {
		pick, why := pickOf(u, ms)
		if why != "" {
			p.Dropped[why]++
			continue
		}
		p.Matched++
		k := pickKey(pick)
		if have, ok := byKey[k]; ok {
			have.Queries += pick.Queries
			continue
		}
		pp := pick
		byKey[k] = &pp
	}
	for _, v := range byKey {
		p.Picks = append(p.Picks, *v)
	}
	sort.Slice(p.Picks, func(i, j int) bool {
		a, b := p.Picks[i], p.Picks[j]
		if a.Queries != b.Queries {
			return a.Queries > b.Queries
		}
		return pickKey(a) < pickKey(b)
	})
	return p
}

func pickKey(p model.HistoryPick) string {
	return fmt.Sprintf("%s|%s|%t|%s|%s|%04d|%02d", strings.ToLower(p.Measure), strings.ToLower(p.Dim), p.Top, p.Value,
		p.Period.Unit, p.Period.Year, p.Period.N)
}

// pickOf works out the question one use asks, or why it can't be asked.
func pickOf(u Use, ms []Measure) (model.HistoryPick, string) {
	m, rest, ok := match(u, ms)
	if !ok {
		return model.HistoryPick{}, ReasonNoMeasure
	}
	runs := u.Runs
	if runs < 1 {
		runs = 1
	}
	pick := model.HistoryPick{Measure: m.Name, Queries: runs}
	var dates []Cond
	var eq []Cond
	for _, c := range rest {
		switch {
		case c.Date != nil:
			if !strings.EqualFold(c.Column, m.DateColumn) {
				return pick, ReasonOtherDate
			}
			dates = append(dates, c)
		case c.Column != "":
			if discover.PrivateColumn(c.Column) {
				return pick, ReasonPrivate
			}
			if dim(m, c.Column) == "" {
				return pick, ReasonNotDim
			}
			eq = append(eq, c)
		default:
			return pick, ReasonCondition
		}
	}
	if len(eq) > 1 {
		return pick, ReasonTwoFilters
	}
	if len(eq) == 1 {
		c := eq[0]
		if c.Param {
			return pick, ReasonParam
		}
		v := strings.TrimSpace(c.Value)
		if LooksPersonal(v) {
			return pick, ReasonPersonal
		}
		if l := strings.ToLower(v); l == "true" || l == "false" {
			return pick, ReasonTrueFalse
		}
		if v == "" {
			return pick, ReasonCondition
		}
		pick.Dim, pick.Value = dim(m, c.Column), v
	}
	// A grouping on the column the statement already filters to one value
	// groups nothing.
	var groups []string
	for _, g := range u.GroupBy {
		if len(eq) == 1 && strings.EqualFold(g, eq[0].Column) {
			continue
		}
		groups = append(groups, g)
	}
	if u.GroupOther || len(groups) > 1 {
		return pick, ReasonGrouping
	}
	if len(groups) == 1 {
		if discover.PrivateColumn(groups[0]) {
			return pick, ReasonPrivate
		}
		d := dim(m, groups[0])
		if d == "" {
			return pick, ReasonGrouping
		}
		if pick.Value != "" {
			return pick, ReasonBoth
		}
		pick.Dim, pick.Top = d, true
	}
	per, ok := periodOf(dates, m.FiscalStart)
	if !ok {
		return pick, ReasonPeriod
	}
	pick.Period = per
	return pick, ""
}

// match finds the first measure whose table and aggregate, or one of whose
// alternatives', match the use. rest is the use's conditions less the
// ones in that definition's own filter.
func match(u Use, ms []Measure) (Measure, []Cond, bool) {
	for _, m := range ms {
		if !sameTable(u.Table, m.Table) {
			continue
		}
		for _, d := range m.Defs {
			if d.Agg == "" || !strings.EqualFold(d.Agg, u.Agg) {
				continue
			}
			own := map[string]bool{}
			for _, f := range d.Filters {
				own[strings.ToLower(f)] = true
			}
			var rest []Cond
			for _, c := range u.Where {
				if !own[strings.ToLower(c.Key)] {
					rest = append(rest, c)
				}
			}
			return m, rest, true
		}
	}
	return Measure{}, nil, false
}

// sameTable compares two table names, by their last part when one of them
// has no schema.
func sameTable(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if a == b {
		return true
	}
	if strings.Contains(a, ".") && strings.Contains(b, ".") {
		return false
	}
	return last(a) == last(b)
}

func last(s string) string {
	if i := strings.LastIndex(s, "."); i >= 0 {
		return s[i+1:]
	}
	return s
}

// dim returns the measure's dimension with that column name, as the
// measure spells it, or empty.
func dim(m Measure, col string) string {
	for _, d := range m.Dims {
		if strings.EqualFold(d, col) {
			return d
		}
	}
	return ""
}

// periodOf turns the conditions on a measure's date column into one of the
// periods gen asks about. No conditions, or any placeholder, is no period:
// gen asks about the latest full year.
func periodOf(conds []Cond, fiscalStart int) (model.HistoryPeriod, bool) {
	if len(conds) == 0 {
		return model.HistoryPeriod{}, true
	}
	for _, c := range conds {
		if c.Param {
			return model.HistoryPeriod{}, true
		}
	}
	parts := map[string]int{}
	var from, to time.Time
	for _, c := range conds {
		d := c.Date
		if d.Part != "" {
			n, ok := whole(d.Value)
			if d.Op != "=" || !ok {
				return model.HistoryPeriod{}, false
			}
			if _, dup := parts[d.Part]; dup {
				return model.HistoryPeriod{}, false
			}
			parts[d.Part] = n
			continue
		}
		set := func(t *time.Time, v time.Time) bool {
			if !t.IsZero() {
				return false
			}
			*t = v
			return true
		}
		lo, loEnd, ok := day(d.Value)
		if !ok {
			return model.HistoryPeriod{}, false
		}
		var good bool
		switch d.Op {
		case ">=":
			good = !loEnd && set(&from, lo)
		case ">":
			good = set(&from, lo.AddDate(0, 0, 1))
		case "<":
			good = !loEnd && set(&to, lo)
		case "<=":
			good = set(&to, lo.AddDate(0, 0, 1))
		case "=":
			good = !loEnd && set(&from, lo) && set(&to, lo.AddDate(0, 0, 1))
		case "between":
			hi, _, ok := day(d.Hi)
			good = ok && !loEnd && set(&from, lo) && set(&to, hi.AddDate(0, 0, 1))
		}
		if !good {
			return model.HistoryPeriod{}, false
		}
	}
	if len(parts) > 0 {
		if !from.IsZero() || !to.IsZero() {
			return model.HistoryPeriod{}, false
		}
		y, ok := parts["year"]
		if !ok || y < 1900 || y > 2999 {
			return model.HistoryPeriod{}, false
		}
		q, hasQ := parts["quarter"]
		mo, hasM := parts["month"]
		switch {
		case len(parts) == 1:
			return model.HistoryPeriod{Unit: UnitYear, Year: y}, true
		case len(parts) == 2 && hasQ && q >= 1 && q <= 4:
			return model.HistoryPeriod{Unit: UnitQuarter, Year: y, N: q}, true
		case len(parts) == 2 && hasM && mo >= 1 && mo <= 12:
			return model.HistoryPeriod{Unit: UnitMonth, Year: y, N: mo}, true
		}
		return model.HistoryPeriod{}, false
	}
	if from.IsZero() || to.IsZero() || from.Day() != 1 {
		return model.HistoryPeriod{}, false
	}
	fiscal := fiscalStart > 1 && fiscalStart <= 12
	mo := int(from.Month())
	switch {
	case to.Equal(from.AddDate(1, 0, 0)):
		if mo == 1 {
			return model.HistoryPeriod{Unit: UnitYear, Year: from.Year()}, true
		}
		if fiscal && mo == fiscalStart {
			return model.HistoryPeriod{Unit: UnitFiscalYear, Year: from.Year() + 1}, true
		}
	case to.Equal(from.AddDate(0, 3, 0)):
		if (mo-1)%3 == 0 {
			return model.HistoryPeriod{Unit: UnitQuarter, Year: from.Year(), N: (mo-1)/3 + 1}, true
		}
		if fiscal && (mo-fiscalStart+12)%3 == 0 {
			fy := from.Year()
			if mo >= fiscalStart {
				fy++
			}
			return model.HistoryPeriod{Unit: UnitFiscalQuarter, Year: fy, N: ((mo-fiscalStart+12)%12)/3 + 1}, true
		}
	case to.Equal(from.AddDate(0, 1, 0)):
		return model.HistoryPeriod{Unit: UnitMonth, Year: from.Year(), N: mo}, true
	}
	return model.HistoryPeriod{}, false
}

func whole(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 6 {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

// day reads 2025-01-01, or a time on that day. A time of midnight is the
// day; 23:59:59 is its last moment, which end says, so <= takes the whole
// day. Any other time isn't read.
func day(s string) (d time.Time, end bool, ok bool) {
	s = strings.TrimSpace(s)
	if len(s) < 10 {
		return time.Time{}, false, false
	}
	d, err := time.Parse("2006-01-02", s[:10])
	if err != nil {
		return time.Time{}, false, false
	}
	rest := strings.TrimLeft(s[10:], "T ")
	if i := strings.IndexAny(rest, ".+Z"); i >= 0 {
		rest = rest[:i]
	}
	switch rest {
	case "", "00:00:00", "00:00":
		return d, false, true
	case "23:59:59":
		return d, true, true
	}
	return time.Time{}, false, false
}
