// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package retailcal reads a retail calendar from a calendar table: fiscal
// years of 52 or 53 weeks, cut into periods of whole weeks in a 4-4-5,
// 4-5-4 or 5-4-4 pattern, or 13 periods of 4 weeks. One SELECT reads the
// table's shape, grouped by its fiscal columns, so no query reads a whole
// table back. Check then decides, strictly, whether the shape is a
// calendar Countermark can ask about, and says why when it isn't.
//
// The same reads serve discovery, which finds the calendar, and the
// engines, which join each measure's table to it on the date column.
package retailcal

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// Spec names a calendar table and the columns Countermark reads from it.
// Year, Period, Quarter and Week hold whole numbers. Quarter and Week are
// optional.
type Spec struct {
	Table   string `json:"table" yaml:"table"`
	Date    string `json:"date_column" yaml:"date_column"`
	Year    string `json:"fiscal_year" yaml:"fiscal_year"`
	Period  string `json:"fiscal_period" yaml:"fiscal_period"`
	Quarter string `json:"fiscal_quarter,omitempty" yaml:"fiscal_quarter,omitempty"`
	Week    string `json:"fiscal_week,omitempty" yaml:"fiscal_week,omitempty"`
}

// Row is one group of the calendar: a fiscal year, quarter, period and
// week (0 for a column the calendar doesn't have), the first and last day
// in it, how many rows it has and how many different days.
type Row struct {
	Year, Quarter, Period, Week int
	First, Last                 time.Time
	Rows, Days                  int64
}

// Dialect is how one database writes the queries.
type Dialect struct {
	Ident    func(string) string // one column name, quoted
	Table    func(string) string // a table name, quoted
	Count    string              // COUNT(*) or COUNT_BIG(*)
	TopFirst bool                // SELECT TOP (n) instead of LIMIT n
}

// Limit is the most groups Query reads. A calendar of 40 years of weeks
// has about 2,100.
const Limit = 5000

// Day writes a column as a date, so a time compares with a date by day.
func Day(col string) string { return "CAST(" + col + " AS DATE)" }

func (d Dialect) count() string {
	if d.Count == "" {
		return "COUNT(*)"
	}
	return d.Count
}

func (s Spec) groupCols() []string {
	cols := []string{s.Year}
	for _, c := range []string{s.Quarter, s.Period, s.Week} {
		if c != "" {
			cols = append(cols, c)
		}
	}
	return cols
}

// Query reads the calendar's shape: one row per fiscal year, quarter,
// period and week, with the first and last day, the rows and the days.
func Query(d Dialect, s Spec) string {
	var sel, by []string
	names := []string{"countermark_y", "countermark_q", "countermark_p", "countermark_w"}
	for i, c := range []string{s.Year, s.Quarter, s.Period, s.Week} {
		if c == "" {
			continue
		}
		sel = append(sel, d.Ident(c)+" AS "+names[i])
		by = append(by, d.Ident(c))
	}
	day := Day(d.Ident(s.Date))
	sel = append(sel, "MIN("+day+") AS countermark_first", "MAX("+day+") AS countermark_last",
		d.count()+" AS countermark_n", "COUNT(DISTINCT "+day+") AS countermark_d")
	body := strings.Join(sel, ", ") + " FROM " + d.Table(s.Table) + " GROUP BY " + strings.Join(by, ", ") + " ORDER BY " + strings.Join(by, ", ")
	if d.TopFirst {
		return fmt.Sprintf("SELECT TOP (%d) %s", Limit+1, body)
	}
	return fmt.Sprintf("SELECT %s LIMIT %d", body, Limit+1)
}

// unmatched is the days of date in table with no row in the calendar.
func unmatched(d Dialect, table, date string, s Spec) string {
	f := Day("f." + d.Ident(date))
	return " FROM " + d.Table(table) + " f WHERE f." + d.Ident(date) + " IS NOT NULL AND NOT EXISTS (SELECT 1 FROM " +
		d.Table(s.Table) + " c WHERE " + Day("c."+d.Ident(s.Date)) + " = " + f + ")"
}

// MissingCount counts the days of date in table with no row in the
// calendar.
func MissingCount(d Dialect, table, date string, s Spec) string {
	return "SELECT " + d.count() + " AS countermark_n FROM (SELECT DISTINCT " + Day("f."+d.Ident(date)) + " AS countermark_day" +
		unmatched(d, table, date, s) + ") x"
}

// MissingList lists the first n of those days.
func MissingList(d Dialect, table, date string, s Spec, n int) string {
	body := Day("f."+d.Ident(date)) + " AS countermark_day" + unmatched(d, table, date, s) + " ORDER BY countermark_day"
	if d.TopFirst {
		return fmt.Sprintf("SELECT DISTINCT TOP (%d) %s", n, body)
	}
	return fmt.Sprintf("SELECT DISTINCT %s LIMIT %d", body, n)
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

func whole(v model.Value) (int64, bool, error) {
	if v.Num != nil {
		f := *v.Num
		if f != float64(int64(f)) {
			return 0, true, fmt.Errorf("%v isn't a whole number", f)
		}
		return int64(f), true, nil
	}
	t := strings.TrimSpace(v.Text)
	if t == "" {
		return 0, false, nil
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || f != float64(int64(f)) {
		return 0, true, fmt.Errorf("%q isn't a whole number", t)
	}
	return int64(f), true, nil
}

func day(v model.Value) (time.Time, error) {
	if strings.TrimSpace(v.Text) == "" {
		return time.Time{}, nil
	}
	t, err := ParseDay(v.Text)
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), nil
}

// ParseRows reads what Query returned.
func ParseRows(s Spec, t *model.ResultTable) ([]Row, error) {
	var out []Row
	for _, r := range t.Rows {
		var row Row
		i := 0
		for _, c := range []struct {
			col string
			to  *int
		}{{s.Year, &row.Year}, {s.Quarter, &row.Quarter}, {s.Period, &row.Period}, {s.Week, &row.Week}} {
			if c.col == "" {
				continue
			}
			if i >= len(r) {
				return nil, errors.New("the calendar query returned too few columns")
			}
			n, ok, err := whole(r[i])
			if err != nil {
				return nil, &Error{Reason: c.col + " has a value that isn't a whole number: " + err.Error() + "."}
			}
			if ok && n == 0 {
				return nil, &Error{Reason: c.col + " has the value 0, and fiscal years, quarters, periods and weeks count from 1."}
			}
			*c.to = int(n)
			i++
		}
		if i+4 > len(r) {
			return nil, errors.New("the calendar query returned too few columns")
		}
		var err error
		if row.First, err = day(r[i]); err != nil {
			return nil, err
		}
		if row.Last, err = day(r[i+1]); err != nil {
			return nil, err
		}
		n, _, err := whole(r[i+2])
		if err != nil {
			return nil, err
		}
		dd, _, err := whole(r[i+3])
		if err != nil {
			return nil, err
		}
		row.Rows, row.Days = n, dd
		out = append(out, row)
	}
	return out, nil
}

// ParseList reads what MissingList returned.
func ParseList(t *model.ResultTable) ([]time.Time, error) {
	var out []time.Time
	for _, r := range t.Rows {
		if len(r) == 0 {
			continue
		}
		d, err := day(r[0])
		if err != nil {
			return nil, err
		}
		if !d.IsZero() {
			out = append(out, d)
		}
	}
	return out, nil
}

// Error is why a calendar isn't one Countermark reads, in a sentence.
type Error struct{ Reason string }

func (e *Error) Error() string { return e.Reason }

func fail(format string, a ...any) error { return &Error{Reason: fmt.Sprintf(format, a...)} }

func ymd(t time.Time) string { return t.Format("2006-01-02") }

func daysBetween(a, b time.Time) int64 { return int64(b.Sub(a).Hours()/24 + 0.5) }

// Patterns are the week counts of a quarter's three periods Countermark
// reads.
var Patterns = []string{"4-4-5", "4-5-4", "5-4-4"}

type span struct {
	first, last time.Time
	days        int64
	quarters    map[int]bool
}

func (s *span) add(r Row) {
	if s.first.IsZero() || r.First.Before(s.first) {
		s.first = r.First
	}
	if r.Last.After(s.last) {
		s.last = r.Last
	}
	s.days += r.Days
	if r.Quarter != 0 {
		if s.quarters == nil {
			s.quarters = map[int]bool{}
		}
		s.quarters[r.Quarter] = true
	}
}

// Check reads rows as a retail calendar, or says in a sentence why they
// aren't one.
func Check(s Spec, rows []Row) (*model.RetailCalendar, error) {
	if s.Period == "" {
		return nil, fail("It has no fiscal period column.")
	}
	if len(rows) == 0 {
		return nil, fail("It has no rows.")
	}
	if len(rows) > Limit {
		return nil, fail("It has more than %d groups of fiscal year, period and week, more than a calendar has.", Limit)
	}
	for _, r := range rows {
		switch {
		case r.Year == 0:
			return nil, fail("Some rows have no %s.", s.Year)
		case r.Period == 0:
			return nil, fail("Some rows have no %s.", s.Period)
		case s.Quarter != "" && r.Quarter == 0:
			return nil, fail("Some rows have no %s.", s.Quarter)
		case s.Week != "" && r.Week == 0:
			return nil, fail("Some rows have no %s.", s.Week)
		case r.First.IsZero() || r.Last.IsZero():
			return nil, fail("Some rows have no %s.", s.Date)
		case r.Rows != r.Days:
			return nil, fail("Some days have more than one row, so it isn't one row per day.")
		}
	}
	byYear := map[int][]Row{}
	var years []int
	for _, r := range rows {
		if _, ok := byYear[r.Year]; !ok {
			years = append(years, r.Year)
		}
		byYear[r.Year] = append(byYear[r.Year], r)
	}
	sort.Ints(years)
	cal := &model.RetailCalendar{}
	var prevEnd time.Time
	for i, y := range years {
		yr, err := checkYear(s, y, byYear[y])
		if err != nil {
			return nil, err
		}
		n := len(yr.Periods)
		if cal.Periods == 0 {
			cal.Periods = n
		} else if n != cal.Periods {
			return nil, fail("FY%d has %d fiscal periods and FY%d has %d.", years[i-1], cal.Periods, y, n)
		}
		if i > 0 {
			if y != years[i-1]+1 {
				return nil, fail("Its fiscal years jump from FY%d to FY%d.", years[i-1], y)
			}
			if !yr.Start.Equal(prevEnd.AddDate(0, 0, 1)) {
				return nil, fail("FY%d starts on %s, not the day after FY%d ends on %s.", y, ymd(yr.Start), years[i-1], ymd(prevEnd))
			}
		}
		prevEnd = yr.End
		p, err := pattern(yr)
		if err != nil {
			return nil, err
		}
		if cal.Pattern == "" {
			cal.Pattern = p
		} else if p != cal.Pattern {
			return nil, fail("Its fiscal periods are %s weeks in FY%d and %s weeks in FY%d, so it has no one pattern.", cal.Pattern, years[0], p, y)
		}
		cal.Years = append(cal.Years, yr)
	}
	return cal, nil
}

func checkYear(s Spec, y int, rows []Row) (model.RetailYear, error) {
	yr := model.RetailYear{Year: y}
	per := map[int]*span{}
	var nums []int
	for _, r := range rows {
		sp, ok := per[r.Period]
		if !ok {
			sp = &span{}
			per[r.Period] = sp
			nums = append(nums, r.Period)
		}
		sp.add(r)
	}
	sort.Ints(nums)
	n := len(nums)
	if n != 12 && n != 13 {
		return yr, fail("FY%d has %d fiscal periods. A retail calendar has 12 or 13.", y, n)
	}
	for i, p := range nums {
		if p != i+1 {
			return yr, fail("FY%d has fiscal periods numbered %s, not 1 to %d.", y, joinInts(nums), n)
		}
	}
	var total int64
	for p := 1; p <= n; p++ {
		sp := per[p]
		if span := daysBetween(sp.first, sp.last) + 1; span != sp.days {
			return yr, fail("Fiscal period %d of FY%d runs from %s to %s but has %d days, so some days are missing.", p, y, ymd(sp.first), ymd(sp.last), sp.days)
		}
		if sp.days%7 != 0 {
			return yr, fail("Fiscal period %d of FY%d has %d days, which isn't a whole number of weeks.", p, y, sp.days)
		}
		if p > 1 && !sp.first.Equal(per[p-1].last.AddDate(0, 0, 1)) {
			return yr, fail("Fiscal period %d of FY%d starts on %s, not the day after period %d ends.", p, y, ymd(sp.first), p-1)
		}
		q := 0
		if s.Quarter != "" {
			if len(sp.quarters) != 1 {
				return yr, fail("Fiscal period %d of FY%d is in more than one fiscal quarter.", p, y)
			}
			for k := range sp.quarters {
				q = k
			}
		} else if n == 12 {
			q = (p-1)/3 + 1
		}
		total += sp.days
		yr.Periods = append(yr.Periods, model.RetailPeriod{Number: p, Quarter: q, Start: sp.first, End: sp.last, Weeks: int(sp.days / 7)})
	}
	if s.Quarter != "" {
		if err := checkQuarters(y, yr.Periods); err != nil {
			return yr, err
		}
	}
	yr.Start, yr.End, yr.Weeks = yr.Periods[0].Start, yr.Periods[n-1].End, int(total/7)
	if yr.Weeks != 52 && yr.Weeks != 53 {
		return yr, fail("FY%d has %d weeks. A retail year has 52 or 53.", y, yr.Weeks)
	}
	if s.Week != "" {
		if err := checkWeeks(y, yr.Weeks, rows); err != nil {
			return yr, err
		}
	}
	return yr, nil
}

// checkQuarters wants quarters 1 to 4 in order: periods 1 to 3 in quarter
// 1 and so on for 12 periods, and runs of periods for 13.
func checkQuarters(y int, ps []model.RetailPeriod) error {
	for i, p := range ps {
		if len(ps) == 12 {
			if want := i/3 + 1; p.Quarter != want {
				return fail("Fiscal period %d of FY%d is in fiscal quarter %d, not %d.", p.Number, y, p.Quarter, want)
			}
			continue
		}
		prev := 1
		if i > 0 {
			prev = ps[i-1].Quarter
		}
		if p.Quarter != prev && p.Quarter != prev+1 {
			return fail("Fiscal period %d of FY%d is in fiscal quarter %d, out of order.", p.Number, y, p.Quarter)
		}
	}
	if ps[len(ps)-1].Quarter != 4 {
		return fail("FY%d has %d fiscal quarters, not 4.", y, ps[len(ps)-1].Quarter)
	}
	return nil
}

// checkWeeks wants weeks 1 to the year's weeks, each 7 days in one period,
// in the order of their dates.
func checkWeeks(y, weeks int, rows []Row) error {
	byWeek := map[int][]Row{}
	for _, r := range rows {
		byWeek[r.Week] = append(byWeek[r.Week], r)
	}
	if len(byWeek) != weeks {
		return fail("FY%d has %d weeks of days but %d week numbers.", y, weeks, len(byWeek))
	}
	var prev time.Time
	for w := 1; w <= weeks; w++ {
		rs, ok := byWeek[w]
		if !ok {
			return fail("FY%d has no week %d.", y, w)
		}
		if len(rs) > 1 {
			return fail("Week %d of FY%d is in more than one fiscal period.", w, y)
		}
		r := rs[0]
		if r.Days != 7 || daysBetween(r.First, r.Last) != 6 {
			return fail("Week %d of FY%d has %d days, not 7.", w, y, r.Days)
		}
		if w > 1 && !r.First.Equal(prev.AddDate(0, 0, 1)) {
			return fail("Week %d of FY%d doesn't start the day after week %d ends, so its week numbers don't follow the dates.", w, y, w-1)
		}
		prev = r.Last
	}
	return nil
}

// pattern names a year's pattern. A 53-week year has its extra week in its
// last period.
func pattern(yr model.RetailYear) (string, error) {
	w := make([]int, len(yr.Periods))
	for i, p := range yr.Periods {
		w[i] = p.Weeks
	}
	extra := ""
	if yr.Weeks == 53 {
		w[len(w)-1]--
		extra = fmt.Sprintf(" FY%d has 53 weeks, and Countermark reads a 53-week year only when the extra week is in its last period.", yr.Year)
	}
	if len(w) == 13 {
		for _, n := range w {
			if n != 4 {
				return "", fail("Its fiscal periods in FY%d are %s weeks long, not 13 periods of 4 weeks.%s", yr.Year, joinInts(weeksOf(yr)), extra)
			}
		}
		return "4-4-4-4", nil
	}
	q := fmt.Sprintf("%d-%d-%d", w[0], w[1], w[2])
	ok := false
	for _, p := range Patterns {
		if p == q {
			ok = true
		}
	}
	for i := 3; i < 12 && ok; i += 3 {
		if fmt.Sprintf("%d-%d-%d", w[i], w[i+1], w[i+2]) != q {
			ok = false
		}
	}
	if !ok {
		return "", fail("Its fiscal periods in FY%d are %s weeks long, not a 4-4-5, 4-5-4 or 5-4-4 pattern.%s", yr.Year, joinInts(weeksOf(yr)), extra)
	}
	return q, nil
}

func weeksOf(yr model.RetailYear) []int {
	var out []int
	for _, p := range yr.Periods {
		out = append(out, p.Weeks)
	}
	return out
}

func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

// MissingReason says which days of table.date have no row in the
// calendar: the first few and how many.
func MissingReason(table, date string, s Spec, n int64, first []time.Time) string {
	days := make([]string, len(first))
	for i, d := range first {
		days[i] = ymd(d)
	}
	list := strings.Join(days, ", ")
	if more := n - int64(len(first)); more > 0 && len(days) > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	noun := "dates"
	if n == 1 {
		noun = "date"
	}
	return fmt.Sprintf("%s.%s has %d %s with no row in %s: %s.", short(table), date, n, noun, short(s.Table), list)
}

func short(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

// Describe names a calendar for people: "the 4-4-5 calendar in dim_date,
// FY2024 to FY2026".
func Describe(s Spec, c *model.RetailCalendar) string {
	d := "the " + c.Pattern + " calendar in " + short(s.Table)
	if c.Pattern == "4-4-4-4" {
		d = "the calendar of 13 four-week periods in " + short(s.Table)
	}
	if len(c.Years) > 0 {
		d += fmt.Sprintf(", FY%d to FY%d", c.Years[0].Year, c.Years[len(c.Years)-1].Year)
	}
	return d
}

// Cond is one condition on a calendar column: From <= Column <= To.
type Cond struct {
	Column   string
	From, To int
}

// Filter is the part of the calendar a fiscal question asks about, in no
// one database's language. A row of the measure's table counts when the
// day of its date column On has a calendar row where every Cond holds.
// Each engine writes it as a join: SQL as an inner join on the day, KQL as
// a join or an in() on the calendar's days.
type Filter struct {
	Calendar Spec
	On       string
	Conds    []Cond
}

// NewFilter is the filter for fiscal year, and quarter, period or week
// when not 0. A quarter is the calendar's quarter column, or without one,
// periods 1 to 3, 4 to 6 and so on.
func NewFilter(s Spec, on string, year, quarter, period, week int) (*Filter, error) {
	if year == 0 {
		return nil, errors.New("a fiscal quarter, period or week needs a fiscal year")
	}
	f := &Filter{Calendar: s, On: on, Conds: []Cond{{s.Year, year, year}}}
	if quarter != 0 {
		if quarter < 1 || quarter > 4 {
			return nil, fmt.Errorf("fiscal quarter %d isn't 1 to 4", quarter)
		}
		if s.Quarter != "" {
			f.Conds = append(f.Conds, Cond{s.Quarter, quarter, quarter})
		} else {
			f.Conds = append(f.Conds, Cond{s.Period, 3*quarter - 2, 3 * quarter})
		}
	}
	if period != 0 {
		f.Conds = append(f.Conds, Cond{s.Period, period, period})
	}
	if week != 0 {
		if s.Week == "" {
			return nil, fmt.Errorf("a fiscal week needs fiscal_week in the calendar for %s", s.Table)
		}
		f.Conds = append(f.Conds, Cond{s.Week, week, week})
	}
	return f, nil
}

// SQL writes the join for a table aliased f, in a dialect: the calendar is
// joined as cal, one row per day, so no row of f is counted twice.
func (f *Filter) SQL(ident, table func(string) string) string {
	on := []string{Day("f."+ident(f.On)) + " = " + Day("cal."+ident(f.Calendar.Date))}
	for _, c := range f.Conds {
		col := "cal." + ident(c.Column)
		if c.From == c.To {
			on = append(on, fmt.Sprintf("%s = %d", col, c.From))
		} else {
			on = append(on, fmt.Sprintf("%s BETWEEN %d AND %d", col, c.From, c.To))
		}
	}
	return " INNER JOIN " + table(f.Calendar.Table) + " cal ON " + strings.Join(on, " AND ")
}
