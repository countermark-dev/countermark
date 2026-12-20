// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package retailcal

import (
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

var (
	p445 = []int{4, 4, 5, 4, 4, 5, 4, 4, 5, 4, 4, 5}
	p454 = []int{4, 5, 4, 4, 5, 4, 4, 5, 4, 4, 5, 4}
	p544 = []int{5, 4, 4, 5, 4, 4, 5, 4, 4, 5, 4, 4}
	p13  = []int{4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4}
)

func plus53(p []int) []int {
	out := append([]int{}, p...)
	out[len(out)-1]++
	return out
}

func date(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

// rows groups a calendar the way Query does: years from first, each a list
// of period lengths in weeks, by year, quarter (when q), period and week
// (when w).
func rows(first string, startYear int, years [][]int, q, w bool) []Row {
	d := date(first)
	var out []Row
	for i, ps := range years {
		week := 1
		for p, weeks := range ps {
			quarter := 0
			if q {
				quarter = p/3 + 1
				if len(ps) == 13 {
					quarter = min(p/3+1, 4)
				}
			}
			if w {
				for k := 0; k < weeks; k++ {
					out = append(out, Row{Year: startYear + i, Quarter: quarter, Period: p + 1, Week: week, First: d, Last: d.AddDate(0, 0, 6), Rows: 7, Days: 7})
					d = d.AddDate(0, 0, 7)
					week++
				}
				continue
			}
			n := int64(weeks * 7)
			out = append(out, Row{Year: startYear + i, Quarter: quarter, Period: p + 1, First: d, Last: d.AddDate(0, 0, int(n)-1), Rows: n, Days: n})
			d = d.AddDate(0, 0, int(n))
		}
	}
	return out
}

var spec = Spec{Table: "sales.dim_date", Date: "day", Year: "fiscal_year", Period: "fiscal_period"}

func TestCheckReadsEachPattern(t *testing.T) {
	for _, c := range []struct {
		name    string
		years   [][]int
		pattern string
		q, w    bool
	}{
		{"4-4-5", [][]int{p445, p445, p445}, "4-4-5", false, false},
		{"4-5-4", [][]int{p454, p454}, "4-5-4", false, false},
		{"5-4-4", [][]int{p544, p544}, "5-4-4", true, true},
		{"4-4-5 with a 53-week year", [][]int{p445, plus53(p445), p445}, "4-4-5", false, true},
		{"4-5-4 with a 53-week year first", [][]int{plus53(p454), p454}, "4-5-4", true, false},
		{"13 periods", [][]int{p13, plus53(p13)}, "4-4-4-4", true, true},
	} {
		s := spec
		if c.q {
			s.Quarter = "fiscal_quarter"
		}
		if c.w {
			s.Week = "fiscal_week"
		}
		cal, err := Check(s, rows("2023-07-02", 2024, c.years, c.q, c.w))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if cal.Pattern != c.pattern || len(cal.Years) != len(c.years) || cal.Periods != len(c.years[0]) {
			t.Errorf("%s: %+v", c.name, cal)
		}
		for i, y := range cal.Years {
			want := 0
			for _, w := range c.years[i] {
				want += w
			}
			if y.Weeks != want {
				t.Errorf("%s: FY%d has %d weeks, want %d", c.name, y.Year, y.Weeks, want)
			}
			if y.Year != 2024+i || !y.Periods[0].Start.Equal(y.Start) || !y.Periods[len(y.Periods)-1].End.Equal(y.End) {
				t.Errorf("%s: year %+v", c.name, y)
			}
		}
	}
}

func TestCheckQuartersFromPeriods(t *testing.T) {
	cal, err := Check(spec, rows("2024-02-04", 2024, [][]int{p454}, false, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cal.Years[0].Periods {
		if p.Quarter != (p.Number-1)/3+1 {
			t.Errorf("period %d is in quarter %d", p.Number, p.Quarter)
		}
	}
	if p := cal.Years[0].Periods[1]; p.Weeks != 5 || !p.Start.Equal(date("2024-03-03")) || !p.End.Equal(date("2024-04-06")) {
		t.Errorf("period 2: %+v", p)
	}
}

func TestCheckDeclinesWhatIsntClean(t *testing.T) {
	broken := func(f func([]Row) []Row, years ...[]int) []Row {
		return f(rows("2023-07-02", 2024, years, false, false))
	}
	same := func(r []Row) []Row { return r }
	for _, c := range []struct {
		name string
		s    Spec
		rows []Row
		want string
	}{
		{"no rows", spec, nil, "no rows"},
		{"no period column", Spec{Table: "d", Date: "day", Year: "fy"}, rows("2023-07-02", 2024, [][]int{p445}, false, false), "no fiscal period column"},
		{"mixed patterns", spec, broken(same, p445, p454), "4-4-5 weeks in FY2024 and 4-5-4 weeks in FY2025"},
		{"mixed quarters", spec, broken(same, []int{4, 4, 5, 4, 5, 4, 4, 4, 5, 4, 4, 5}), "not a 4-4-5, 4-5-4 or 5-4-4 pattern"},
		{"5-5-3", spec, broken(same, []int{5, 5, 3, 5, 5, 3, 5, 5, 3, 5, 5, 3}), "not a 4-4-5"},
		{"extra week not last", spec, broken(same, []int{5, 4, 5, 4, 4, 5, 4, 4, 5, 4, 4, 5}), "extra week is in its last period"},
		{"51 weeks", spec, broken(same, []int{4, 4, 5, 4, 4, 5, 4, 4, 5, 4, 4, 4}), "51 weeks"},
		{"11 periods", spec, broken(same, p445[:11]), "11 fiscal periods"},
		{"12 then 13", spec, broken(same, p445, p13), "FY2024 has 12 fiscal periods and FY2025 has 13"},
		{"a hole", spec, broken(func(r []Row) []Row { r[4].Days--; r[4].Rows--; return r }, p445), "Fiscal period 5 of FY2024 runs from 2023-10-29 to 2023-11-25 but has 27 days"},
		{"a day twice", spec, broken(func(r []Row) []Row { r[0].Rows++; return r }, p445), "more than one row"},
		{"no fiscal year on some rows", spec, broken(func(r []Row) []Row { r[0].Year = 0; return r }, p445), "Some rows have no fiscal_year"},
		{"years jump", spec, broken(func(r []Row) []Row {
			for i := 12; i < 24; i++ {
				r[i].Year = 2026
			}
			return r
		}, p445, p445), "jump from FY2024 to FY2026"},
		{"a gap between years", spec, broken(func(r []Row) []Row {
			for i := 12; i < 24; i++ {
				r[i].First, r[i].Last = r[i].First.AddDate(0, 0, 7), r[i].Last.AddDate(0, 0, 7)
			}
			return r
		}, p445, p445), "not the day after FY2024 ends"},
		{"periods out of order", spec, broken(func(r []Row) []Row { r[1].Period, r[2].Period = 3, 2; return r }, p445), "starts on"},
		{"periods numbered from 0", spec, broken(func(r []Row) []Row {
			for i := range r {
				r[i].Period++
			}
			return r
		}, p445), "not 1 to 12"},
	} {
		_, err := Check(c.s, c.rows)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
		var e *Error
		if err != nil && !asError(err, &e) {
			t.Errorf("%s: %T isn't a reason", c.name, err)
		}
	}
}

func asError(err error, e **Error) bool {
	x, ok := err.(*Error)
	*e = x
	return ok
}

func TestCheckWeeksAndQuarters(t *testing.T) {
	s := spec
	s.Week, s.Quarter = "fiscal_week", "fiscal_quarter"
	good := rows("2023-07-02", 2024, [][]int{p445, plus53(p445)}, true, true)
	cal, err := Check(s, good)
	if err != nil {
		t.Fatal(err)
	}
	if y := cal.Years[1]; y.Weeks != 53 || y.Periods[11].Weeks != 6 {
		t.Errorf("53-week year: %+v", y)
	}
	split := append([]Row{}, good...)
	// Week 4 of FY2024 also in period 2.
	split[4].Week = 4
	if _, err := Check(s, split); err == nil || !strings.Contains(err.Error(), "week") {
		t.Errorf("a week in two periods: %v", err)
	}
	wrongQ := append([]Row{}, good...)
	for i := range wrongQ {
		if wrongQ[i].Year == 2024 && wrongQ[i].Period == 4 {
			wrongQ[i].Quarter = 1
		}
	}
	if _, err := Check(s, wrongQ); err == nil || !strings.Contains(err.Error(), "fiscal period 4 of FY2024 is in fiscal quarter 1, not 2") &&
		!strings.Contains(err.Error(), "Fiscal period 4 of FY2024 is in fiscal quarter 1, not 2") {
		t.Errorf("period 4 in quarter 1: %v", err)
	}
	noWeek53 := append([]Row{}, good...)
	for i := range noWeek53 {
		if noWeek53[i].Year == 2025 && noWeek53[i].Week == 53 {
			noWeek53[i].Week = 52
		}
	}
	if _, err := Check(s, noWeek53); err == nil {
		t.Error("a 53-week year with no week 53 passed")
	}
}

func TestQueriesOnlyRead(t *testing.T) {
	ansi := func(s string) string { return `"` + s + `"` }
	tsql := Dialect{Ident: func(s string) string { return "[" + s + "]" }, Table: func(s string) string { return "[" + strings.ReplaceAll(s, ".", "].[") + "]" }, Count: "COUNT_BIG(*)", TopFirst: true}
	pg := Dialect{Ident: ansi, Table: ansi}
	s := spec
	s.Week = "fiscal_week"
	for name, c := range map[string]struct {
		d    Dialect
		want []string
	}{
		"tsql": {tsql, []string{
			"SELECT TOP (5001) [fiscal_year] AS countermark_y, [fiscal_period] AS countermark_p, [fiscal_week] AS countermark_w, MIN(CAST([day] AS DATE)) AS countermark_first, MAX(CAST([day] AS DATE)) AS countermark_last, COUNT_BIG(*) AS countermark_n, COUNT(DISTINCT CAST([day] AS DATE)) AS countermark_d FROM [sales].[dim_date] GROUP BY [fiscal_year], [fiscal_period], [fiscal_week] ORDER BY [fiscal_year], [fiscal_period], [fiscal_week]",
			"SELECT COUNT_BIG(*) AS countermark_n FROM (SELECT DISTINCT CAST(f.[order_date] AS DATE) AS countermark_day FROM [sales].[orders] f WHERE f.[order_date] IS NOT NULL AND NOT EXISTS (SELECT 1 FROM [sales].[dim_date] c WHERE CAST(c.[day] AS DATE) = CAST(f.[order_date] AS DATE))) x",
			"SELECT DISTINCT TOP (5) CAST(f.[order_date] AS DATE) AS countermark_day FROM [sales].[orders] f WHERE f.[order_date] IS NOT NULL AND NOT EXISTS (SELECT 1 FROM [sales].[dim_date] c WHERE CAST(c.[day] AS DATE) = CAST(f.[order_date] AS DATE)) ORDER BY countermark_day"}},
		"postgres": {pg, []string{
			`SELECT "fiscal_year" AS countermark_y, "fiscal_period" AS countermark_p, "fiscal_week" AS countermark_w, MIN(CAST("day" AS DATE)) AS countermark_first, MAX(CAST("day" AS DATE)) AS countermark_last, COUNT(*) AS countermark_n, COUNT(DISTINCT CAST("day" AS DATE)) AS countermark_d FROM "sales.dim_date" GROUP BY "fiscal_year", "fiscal_period", "fiscal_week" ORDER BY "fiscal_year", "fiscal_period", "fiscal_week" LIMIT 5001`,
			`SELECT COUNT(*) AS countermark_n FROM (SELECT DISTINCT CAST(f."order_date" AS DATE) AS countermark_day FROM "sales.orders" f WHERE f."order_date" IS NOT NULL AND NOT EXISTS (SELECT 1 FROM "sales.dim_date" c WHERE CAST(c."day" AS DATE) = CAST(f."order_date" AS DATE))) x`,
			`SELECT DISTINCT CAST(f."order_date" AS DATE) AS countermark_day FROM "sales.orders" f WHERE f."order_date" IS NOT NULL AND NOT EXISTS (SELECT 1 FROM "sales.dim_date" c WHERE CAST(c."day" AS DATE) = CAST(f."order_date" AS DATE)) ORDER BY countermark_day LIMIT 5`}},
	} {
		got := []string{Query(c.d, s), MissingCount(c.d, "sales.orders", "order_date", s), MissingList(c.d, "sales.orders", "order_date", s, 5)}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s %d:\n%s\nwant\n%s", name, i, got[i], c.want[i])
			}
			if err := readonly.CheckSelect(got[i]); err != nil {
				t.Errorf("%s: the guard refused %s: %v", name, got[i], err)
			}
		}
	}
}

func TestParseRows(t *testing.T) {
	n := func(f float64) model.Value { return model.Value{Num: &f} }
	s := spec
	s.Week = "fiscal_week"
	res := &model.ResultTable{Rows: [][]model.Value{
		{n(2025), n(1), n(1), {Text: "2024-06-30T00:00:00Z"}, {Text: "2024-07-06"}, n(7), n(7)},
		{{Text: "2025"}, n(1), n(2), {Text: "2024-07-07 00:00:00"}, {Text: "2024-07-13"}, {Text: "7"}, n(7)},
	}}
	got, err := ParseRows(s, res)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Year != 2025 || got[1].Week != 2 || !got[0].First.Equal(date("2024-06-30")) || got[1].Rows != 7 {
		t.Errorf("%+v", got)
	}
	res.Rows[0][0] = model.Value{Text: "FY2025"}
	if _, err := ParseRows(s, res); err == nil || !strings.Contains(err.Error(), "whole number") {
		t.Errorf("FY2025: %v", err)
	}
	// NULL fiscal year reads as 0, which Check declines.
	res.Rows[0][0] = model.Value{}
	rows, err := ParseRows(s, res)
	if err != nil || rows[0].Year != 0 {
		t.Errorf("a NULL year: %v %+v", err, rows)
	}
}

func TestMissingReason(t *testing.T) {
	got := MissingReason("shop.orders", "order_date", spec, 58, []time.Time{date("2025-06-30"), date("2025-07-03")})
	want := "orders.order_date has 58 dates with no row in dim_date: 2025-06-30, 2025-07-03 and 56 more."
	if got != want {
		t.Errorf("got %s", got)
	}
	if got := MissingReason("orders", "d", spec, 1, []time.Time{date("2025-06-30")}); got != "orders.d has 1 date with no row in dim_date: 2025-06-30." {
		t.Errorf("got %s", got)
	}
}

func TestFilter(t *testing.T) {
	ansi := func(s string) string { return `"` + s + `"` }
	s := spec
	f, err := NewFilter(s, "order_date", 2025, 2, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.SQL(ansi, ansi); got != ` INNER JOIN "sales.dim_date" cal ON CAST(f."order_date" AS DATE) = CAST(cal."day" AS DATE) AND cal."fiscal_year" = 2025 AND cal."fiscal_period" BETWEEN 4 AND 6` {
		t.Errorf("quarter from periods: %s", got)
	}
	s.Quarter, s.Week = "fiscal_quarter", "fiscal_week"
	f, _ = NewFilter(s, "order_date", 2024, 1, 0, 0)
	if got := f.SQL(ansi, ansi); !strings.HasSuffix(got, `cal."fiscal_year" = 2024 AND cal."fiscal_quarter" = 1`) {
		t.Errorf("quarter column: %s", got)
	}
	f, _ = NewFilter(s, "order_date", 2024, 0, 0, 53)
	if got := f.SQL(ansi, ansi); !strings.HasSuffix(got, `cal."fiscal_week" = 53`) {
		t.Errorf("week 53: %s", got)
	}
	if _, err := NewFilter(spec, "order_date", 0, 0, 3, 0); err == nil {
		t.Error("a period with no year")
	}
	if _, err := NewFilter(spec, "order_date", 2024, 0, 0, 53); err == nil {
		t.Error("a week with no week column")
	}
	if _, err := NewFilter(spec, "order_date", 2024, 5, 0, 0); err == nil {
		t.Error("quarter 5")
	}
}

func TestDescribe(t *testing.T) {
	cal, err := Check(spec, rows("2023-07-02", 2024, [][]int{p445, p445}, false, false))
	if err != nil {
		t.Fatal(err)
	}
	if got := Describe(spec, cal); got != "the 4-4-5 calendar in dim_date, FY2024 to FY2025" {
		t.Errorf("got %s", got)
	}
}
