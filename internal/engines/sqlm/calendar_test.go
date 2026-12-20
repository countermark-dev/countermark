// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

const retail = `
- name: revenue
  expr: SUM(amount)
  table: dbo.orders
  date_column: order_date
  calendar: { table: dbo.dim_date, date_column: day, fiscal_year: fiscal_year, fiscal_period: fiscal_period, fiscal_week: fiscal_week }
  dimensions: [region]
- name: orders
  expr: COUNT(*)
  table: dbo.orders
  date_column: order_date
  calendar: { table: dbo.dim_date, date_column: day, fiscal_year: fiscal_year, fiscal_period: fiscal_period, fiscal_week: fiscal_week }
  dimensions: [region]
`

func retailEngine(t *testing.T, d Dialect) *Engine {
	t.Helper()
	ms, err := parse(t, retail)
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{D: d, Measures: ms}
}

func TestParseCalendar(t *testing.T) {
	ms, err := parse(t, retail)
	if err != nil {
		t.Fatal(err)
	}
	c := ms[0].Calendar
	if c == nil || c.Table != "dbo.dim_date" || c.Date != "day" || c.Year != "fiscal_year" || c.Period != "fiscal_period" || c.Week != "fiscal_week" || c.Quarter != "" {
		t.Fatalf("calendar: %+v", c)
	}
	g := Groups(ms)
	if len(g) != 1 || g[0].Calendar == nil {
		t.Fatalf("groups: %+v", g)
	}
	cal := g[0].Catalog().Calendar
	if cal.FiscalYear != "order_date.fiscal_year" || cal.FiscalQtr != "order_date.fiscal_quarter" || cal.FiscalPeriod != "order_date.fiscal_period" ||
		cal.FiscalWeek != "order_date.fiscal_week" || cal.FiscalStart != 0 {
		t.Errorf("catalog calendar: %+v", cal)
	}
	if cal.HasRetail() {
		t.Error("a calendar not read yet has fiscal questions")
	}
	// Another calendar is another group.
	ms[1].Calendar = &retailcal.Spec{Table: "dbo.retail_weeks", Date: "d", Year: "fy", Period: "fp"}
	if len(Groups(ms)) != 2 {
		t.Error("two calendars in one group")
	}
	for _, c := range []struct{ yaml, want string }{
		{`[{name: x, expr: SUM(a), table: t, date_column: d, calendar: dim_date}]`, "calendar isn't a map"},
		{`[{name: x, expr: SUM(a), table: t, date_column: d, calendar: {table: dim_date, date_column: day, fiscal_year: fy}}]`, "calendar has no fiscal_period"},
		{`[{name: x, expr: SUM(a), table: t, date_column: d, calendar: {table: dim_date, date_column: day, fiscal_year: fy, fiscal_period: fp, colour: red}}]`, "isn't a calendar setting"},
		{`[{name: x, expr: SUM(a), table: t, date_column: d, fiscal_start_month: 7, calendar: {table: dim_date, date_column: day, fiscal_year: fy, fiscal_period: fp}}]`, "both fiscal_start_month and calendar"},
	} {
		_, err := parse(t, c.yaml)
		var se *SettingError
		if !errors.As(err, &se) || !strings.Contains(se.What+" "+se.Fix, c.want) {
			t.Errorf("%s: got %v, want %q", c.yaml, err, c.want)
		}
	}
}

func TestCompileCalendarJoin(t *testing.T) {
	period := map[string]string{"dbo.orders[order_date.fiscal_year]": "2025", "dbo.orders[order_date.fiscal_period]": "3", "dbo.orders[region]": "EMEA"}
	quarter := map[string]string{"dbo.orders[order_date.fiscal_year]": "2025", "dbo.orders[order_date.fiscal_quarter]": "1"}
	week := map[string]string{"dbo.orders[order_date.fiscal_year]": "2024", "dbo.orders[order_date.fiscal_week]": "53"}
	for _, c := range []struct {
		d       Dialect
		filters map[string]string
		want    string
	}{
		{TSQL, period, "SELECT SUM(amount) AS v FROM (SELECT f.* FROM [dbo].[orders] f INNER JOIN [dbo].[dim_date] cal ON CAST(f.[order_date] AS DATE) = CAST(cal.[day] AS DATE) AND cal.[fiscal_year] = 2025 AND cal.[fiscal_period] = 3) t WHERE [region] = N'EMEA'"},
		{Postgres, quarter, `SELECT SUM(amount) AS v FROM (SELECT f.* FROM "dbo"."orders" f INNER JOIN "dbo"."dim_date" cal ON CAST(f."order_date" AS DATE) = CAST(cal."day" AS DATE) AND cal."fiscal_year" = 2025 AND cal."fiscal_period" BETWEEN 1 AND 3) t`},
		{DuckDB, week, `SELECT SUM(amount) AS v FROM (SELECT f.* FROM "dbo"."orders" f INNER JOIN "dbo"."dim_date" cal ON CAST(f."order_date" AS DATE) = CAST(cal."day" AS DATE) AND cal."fiscal_year" = 2024 AND cal."fiscal_week" = 53) t`},
		{BigQuery, period, "SELECT SUM(amount) AS v FROM (SELECT f.* FROM `dbo.orders` f INNER JOIN `dbo.dim_date` cal ON CAST(f.`order_date` AS DATE) = CAST(cal.`day` AS DATE) AND cal.`fiscal_year` = 2025 AND cal.`fiscal_period` = 3) t WHERE CAST(`region` AS STRING) = 'EMEA'"},
		// Calendar years still use dates, with no join.
		{BigQuery, map[string]string{"dbo.orders[order_date.year]": "2025"}, "SELECT SUM(amount) AS v FROM `dbo.orders` WHERE `order_date` >= '2025-01-01' AND `order_date` < '2026-01-01'"},
	} {
		got, err := retailEngine(t, c.d).Compile(model.Query{Measure: "revenue", Filters: c.filters})
		if err != nil {
			t.Fatalf("%s %v: %v", c.d.Name, c.filters, err)
		}
		if got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.d.Name, got, c.want)
		}
		if err := readonly.CheckSelect(got); err != nil {
			t.Errorf("the guard refused %s: %v", got, err)
		}
	}
}

func TestCompileCalendarTopAndChange(t *testing.T) {
	e := retailEngine(t, TSQL)
	fy := "dbo.orders[order_date.fiscal_year]"
	got, err := e.Compile(model.Query{Measure: "revenue", Filters: map[string]string{fy: "2025", "dbo.orders[order_date.fiscal_period]": "1"}, Top: &model.Top{By: "dbo.orders[region]", N: 3}})
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT TOP (3) [region] AS k, SUM(amount) AS v FROM (SELECT f.* FROM [dbo].[orders] f INNER JOIN [dbo].[dim_date] cal ON CAST(f.[order_date] AS DATE) = CAST(cal.[day] AS DATE) AND cal.[fiscal_year] = 2025 AND cal.[fiscal_period] = 1) t WHERE [region] IS NOT NULL GROUP BY [region] ORDER BY v DESC, k"
	if got != want {
		t.Errorf("top:\n%s\nwant\n%s", got, want)
	}
	got, err = e.Compile(model.Query{Measure: "revenue", Change: &model.Change{On: fy, From: "2024", To: "2025"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "cal.[fiscal_year] = 2025) t) a CROSS JOIN") || !strings.Contains(got, "cal.[fiscal_year] = 2024) t) b") {
		t.Errorf("change: %s", got)
	}
	if err := readonly.CheckSelect(got); err != nil {
		t.Errorf("the guard refused %s: %v", got, err)
	}
}

func TestCompileCalendarRefuses(t *testing.T) {
	e := retailEngine(t, Postgres)
	for _, f := range []map[string]string{
		{"dbo.orders[order_date.fiscal_period]": "3"},                                                // no year
		{"dbo.orders[order_date.fiscal_year]": "FY2025"},                                             // not a number
		{"dbo.orders[order_date.fiscal_year]": "2025", "dbo.orders[order_date.fiscal_quarter]": "5"}, // no quarter 5
	} {
		if s, err := e.Compile(model.Query{Measure: "revenue", Filters: f}); err == nil {
			t.Errorf("%v compiled to %s", f, s)
		}
	}
	// A fiscal period with no calendar table.
	plain := engine(t, Postgres)
	if s, err := plain.Compile(model.Query{Measure: "revenue", Filters: map[string]string{"dbo.orders[order_date.fiscal_year]": "2026", "dbo.orders[order_date.fiscal_period]": "3"}}); err == nil {
		t.Errorf("compiled %s", s)
	}
}

func TestCalendarFilterIsDialectNeutral(t *testing.T) {
	ms, _ := parse(t, retail)
	f, err := CalendarFilter(ms[0], map[string]string{"dbo.orders[order_date.fiscal_year]": "2024", "dbo.orders[order_date.fiscal_week]": "53", "dbo.orders[region]": "EMEA"})
	if err != nil {
		t.Fatal(err)
	}
	if f.On != "order_date" || f.Calendar.Table != "dbo.dim_date" || len(f.Conds) != 2 || f.Conds[1] != (retailcal.Cond{Column: "fiscal_week", From: 53, To: 53}) {
		t.Errorf("%+v", f)
	}
	if f, _ := CalendarFilter(ms[0], map[string]string{"dbo.orders[order_date.year]": "2024"}); f != nil {
		t.Errorf("a calendar year gave %+v", f)
	}
}

// fakeCalendar answers the calendar's queries: a 4-4-5 calendar of FY2025
// and FY2026 from 2024-06-30, and missing dates as given.
func fakeCalendar(missing int) Runner {
	return func(_ context.Context, text string) (*model.ResultTable, error) {
		num := func(f float64) model.Value { return model.Value{Num: &f} }
		switch {
		case strings.Contains(text, "countermark_first"):
			var rows [][]model.Value
			d := time.Date(2024, 6, 30, 0, 0, 0, 0, time.UTC)
			for y := 2025; y <= 2026; y++ {
				for p, w := range []int{4, 4, 5, 4, 4, 5, 4, 4, 5, 4, 4, 5} {
					for k := 0; k < w; k++ {
						rows = append(rows, []model.Value{num(float64(y)), num(float64(p + 1)), num(float64(len(rows)%52 + 1)),
							{Text: d.Format("2006-01-02")}, {Text: d.AddDate(0, 0, 6).Format("2006-01-02")}, num(7), num(7)})
						d = d.AddDate(0, 0, 7)
					}
				}
			}
			return &model.ResultTable{Rows: rows}, nil
		case strings.HasPrefix(text, "SELECT DISTINCT"):
			return &model.ResultTable{Rows: [][]model.Value{{{Text: "2026-07-01"}}, {{Text: "2026-07-04"}}}}, nil
		case strings.Contains(text, "NOT EXISTS"):
			return &model.ResultTable{Rows: [][]model.Value{{num(float64(missing))}}}, nil
		case strings.HasPrefix(text, "SELECT MIN"):
			return &model.ResultTable{Rows: [][]model.Value{{{Text: "2024-07-01"}, {Text: "2026-06-20"}}}}, nil
		}
		return nil, errors.New("unexpected query: " + text)
	}
}

func TestRetailCalendarIsReadForGen(t *testing.T) {
	e := retailEngine(t, Postgres)
	e.Run = fakeCalendar(0)
	cats := e.Catalogs(context.Background(), Groups(e.Measures))
	cal := cats[0].Calendar
	if !cal.HasRetail() || cal.Retail.Pattern != "4-4-5" || len(cal.Retail.Years) != 2 {
		t.Fatalf("retail: %+v", cal.Retail)
	}
	if p := cal.Retail.Years[0].Periods[2]; !p.Start.Equal(time.Date(2024, 8, 25, 0, 0, 0, 0, time.UTC)) || p.Weeks != 5 {
		t.Errorf("FY2025 period 3: %+v", p)
	}
	// A calendar without every date gives no fiscal questions, and says why.
	e.Run = fakeCalendar(12)
	cats = e.Catalogs(context.Background(), Groups(e.Measures))
	if cats[0].Calendar.HasRetail() {
		t.Error("a calendar with missing dates is used")
	}
	_, err := e.RetailCalendar(context.Background(), Groups(e.Measures)[0])
	var re *retailcal.Error
	if !errors.As(err, &re) || !strings.Contains(re.Reason, "orders.order_date has 12 dates with no row in dim_date: 2026-07-01, 2026-07-04 and 10 more.") {
		t.Errorf("reason: %v", err)
	}
}

// TestSchemaListsMeasureSettings keeps config/schema.json in step with
// the settings ParseMeasures reads.
func TestSchemaListsMeasureSettings(t *testing.T) {
	b, err := os.ReadFile("../../config/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties struct {
			Engine struct {
				Defs struct {
					Measures struct {
						Items struct {
							Properties map[string]struct {
								Properties map[string]any `json:"properties"`
							} `json:"properties"`
						} `json:"items"`
					} `json:"measures"`
				} `json:"$defs"`
			} `json:"engine"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	props := s.Properties.Engine.Defs.Measures.Items.Properties
	var got []string
	for k := range props {
		got = append(got, k)
	}
	sort.Strings(got)
	want := append([]string{}, measureKeys...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("schema.json has %v, ParseMeasures reads %v", got, want)
	}
	got = got[:0]
	for k := range props["calendar"].Properties {
		got = append(got, k)
	}
	sort.Strings(got)
	want = append([]string{}, calendarKeys...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("schema.json's calendar has %v, ParseMeasures reads %v", got, want)
	}
}
