// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package kql

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

var retailSales = sqlm.Measure{Name: "sales", Expr: "sum(Amount)", Table: "Orders", DateColumn: "OrderDate", Dimensions: []string{"Region"},
	Calendar: &retailcal.Spec{Table: "RetailCalendar", Date: "Day", Year: "FiscalYear", Period: "FiscalPeriod", Week: "FiscalWeek"}}

func TestRetailCalendarWritesKQL(t *testing.T) {
	e := &Engine{Measures: []sqlm.Measure{retailSales}}
	cases := []struct {
		f    map[string]string
		want string
	}{
		{map[string]string{"Orders[OrderDate.fiscal_year]": "2025", "Orders[OrderDate.fiscal_period]": "3"},
			"Orders | where startofday(OrderDate) in ((RetailCalendar | where FiscalYear == 2025 and FiscalPeriod == 3 | project startofday(Day))) | summarize v = sum(Amount)"},
		// No quarter column: a quarter is three periods.
		{map[string]string{"Orders[OrderDate.fiscal_year]": "2025", "Orders[OrderDate.fiscal_quarter]": "1"},
			"Orders | where startofday(OrderDate) in ((RetailCalendar | where FiscalYear == 2025 and FiscalPeriod between (1 .. 3) | project startofday(Day))) | summarize v = sum(Amount)"},
		{map[string]string{"Orders[OrderDate.fiscal_year]": "2024", "Orders[OrderDate.fiscal_week]": "53", "Orders[Region]": "West"},
			`Orders | where tostring(Region) == "West" | where startofday(OrderDate) in ((RetailCalendar | where FiscalYear == 2024 and FiscalWeek == 53 | project startofday(Day))) | summarize v = sum(Amount)`},
		{map[string]string{"Orders[OrderDate.fiscal_year]": "2025"},
			"Orders | where startofday(OrderDate) in ((RetailCalendar | where FiscalYear == 2025 | project startofday(Day))) | summarize v = sum(Amount)"},
		// A calendar year is still a range of days.
		{map[string]string{"Orders[OrderDate.year]": "2025"},
			"Orders | where OrderDate >= datetime(2025-01-01) and OrderDate < datetime(2026-01-01) | summarize v = sum(Amount)"},
	}
	for _, c := range cases {
		got, err := e.Compile(model.Query{Measure: "sales", Filters: c.f})
		if err != nil || got != c.want {
			t.Errorf("%v:\n got %s %v\nwant %s", c.f, got, err, c.want)
			continue
		}
		if err := readonly.CheckKQL(got); err != nil {
			t.Errorf("the guard refused %s: %v", got, err)
		}
	}
	// A top and a change keep the calendar step in each part.
	got, err := e.Compile(model.Query{Measure: "sales", Top: &model.Top{By: "Orders[Region]", N: 2},
		Filters: map[string]string{"Orders[OrderDate.fiscal_year]": "2025", "Orders[OrderDate.fiscal_period]": "12"}})
	if err != nil || !strings.Contains(got, "in ((RetailCalendar | where FiscalYear == 2025 and FiscalPeriod == 12 | project startofday(Day))) | where isnotempty(Region)") {
		t.Errorf("top: %s %v", got, err)
	}
	got, err = e.Compile(model.Query{Measure: "sales", Change: &model.Change{On: "Orders[OrderDate.fiscal_year]", From: "2024", To: "2025"}})
	if err != nil || !strings.Contains(got, "FiscalYear == 2025 |") || !strings.Contains(got, "FiscalYear == 2024 |") {
		t.Errorf("change: %s %v", got, err)
	} else if err := readonly.CheckKQL(got); err != nil {
		t.Errorf("the guard refused %s: %v", got, err)
	}
	for _, f := range []map[string]string{
		{"Orders[OrderDate.fiscal_period]": "3"},                                           // no year
		{"Orders[OrderDate.fiscal_year]": "FY2025"},                                        // not a number
		{"Orders[OrderDate.fiscal_year]": "2025", "Orders[OrderDate.fiscal_quarter]": "5"}, // no quarter 5
	} {
		if s, err := e.Compile(model.Query{Measure: "sales", Filters: f}); err == nil {
			t.Errorf("%v compiled to %s", f, s)
		}
	}
	// Names that need quotes are quoted in the calendar step too.
	odd := retailSales
	odd.Table, odd.DateColumn = "Order Lines", "Order Date"
	odd.Calendar = &retailcal.Spec{Table: "Retail Calendar", Date: "Calendar Day", Year: "Fiscal Year", Period: "Fiscal Period"}
	got, err = (&Engine{Measures: []sqlm.Measure{odd}}).Compile(model.Query{Measure: "sales",
		Filters: map[string]string{"Order Lines[Order Date.fiscal_year]": "2025", "Order Lines[Order Date.fiscal_period]": "1"}})
	want := "['Order Lines'] | where startofday(['Order Date']) in ((['Retail Calendar'] | where ['Fiscal Year'] == 2025 and ['Fiscal Period'] == 1 | project startofday(['Calendar Day']))) | summarize v = sum(Amount)"
	if err != nil || got != want {
		t.Errorf("quoted:\n got %s %v\nwant %s", got, err, want)
	}
}

// fakeRetail answers the calendar's KQL: a 4-4-5 calendar of FY2025 and
// FY2026 from 2024-06-30, one group per week, and missing days as given.
func fakeRetail(t *testing.T, missing int) Runner {
	return func(_ context.Context, text string) (*model.ResultTable, error) {
		if err := readonly.CheckKQL(text); err != nil {
			t.Errorf("the guard refused %s: %v", text, err)
		}
		num := func(f float64) model.Value { return model.Value{Num: &f} }
		switch {
		case strings.Contains(text, "countermark_first"):
			var rows [][]model.Value
			d := time.Date(2024, 6, 30, 0, 0, 0, 0, time.UTC)
			for y := 2025; y <= 2026; y++ {
				for p, w := range []int{4, 4, 5, 4, 4, 5, 4, 4, 5, 4, 4, 5} {
					for k := 0; k < w; k++ {
						rows = append(rows, []model.Value{num(float64(y)), num(float64(p + 1)), num(float64(len(rows)%52 + 1)),
							{Text: d.Format(time.RFC3339)}, {Text: d.AddDate(0, 0, 6).Format(time.RFC3339)}, num(7), num(7)})
						d = d.AddDate(0, 0, 7)
					}
				}
			}
			return &model.ResultTable{Rows: rows}, nil
		case strings.Contains(text, "sort by countermark_day"):
			return &model.ResultTable{Rows: [][]model.Value{{{Text: "2026-07-01T00:00:00Z"}}, {{Text: "2026-07-04T00:00:00Z"}}}}, nil
		case strings.Contains(text, "countermark_day !in"):
			return &model.ResultTable{Rows: [][]model.Value{{num(float64(missing))}}}, nil
		case strings.Contains(text, "summarize a = min("):
			return &model.ResultTable{Rows: [][]model.Value{{{Text: "2024-07-01T00:00:00Z"}, {Text: "2026-06-20T00:00:00Z"}}}}, nil
		}
		return nil, errors.New("unexpected query: " + text)
	}
}

func TestRetailCalendarIsReadForGen(t *testing.T) {
	e := &Engine{Measures: []sqlm.Measure{retailSales}, Run: fakeRetail(t, 0)}
	groups := sqlm.Groups(e.Measures)
	cats := e.Catalogs(context.Background(), groups)
	cal := cats[0].Calendar
	if cal == nil || !cal.HasRetail() || cal.Retail.Pattern != "4-4-5" || len(cal.Retail.Years) != 2 {
		t.Fatalf("retail: %+v", cal)
	}
	if p := cal.Retail.Years[0].Periods[2]; !p.Start.Equal(time.Date(2024, 8, 25, 0, 0, 0, 0, time.UTC)) || p.Weeks != 5 {
		t.Errorf("FY2025 period 3: %+v", p)
	}
	want := "RetailCalendar | summarize countermark_first = min(startofday(Day)), countermark_last = max(startofday(Day)), countermark_n = count(), " +
		"countermark_d = count_distinct(startofday(Day)) by countermark_y = FiscalYear, countermark_p = FiscalPeriod, countermark_w = FiscalWeek" +
		" | sort by countermark_y asc, countermark_p asc, countermark_w asc | take 5001"
	if got := CalendarQuery(*retailSales.Calendar); got != want {
		t.Errorf("calendar query:\n got %s\nwant %s", got, want)
	}
	if got := MissingCountQuery("Orders", "OrderDate", *retailSales.Calendar); got != "Orders | where isnotnull(OrderDate) | summarize by countermark_day = startofday(OrderDate)"+
		" | where countermark_day !in ((RetailCalendar | project startofday(Day))) | summarize countermark_n = count()" {
		t.Errorf("missing count: %s", got)
	}

	// A calendar without every date gives no fiscal questions, and says why.
	e = &Engine{Measures: []sqlm.Measure{retailSales}, Run: fakeRetail(t, 12)}
	cats = e.Catalogs(context.Background(), groups)
	if cats[0].Calendar.HasRetail() {
		t.Error("a calendar with missing dates is used")
	}
	_, err := e.RetailCalendar(context.Background(), groups[0])
	var re *retailcal.Error
	if !errors.As(err, &re) || !strings.Contains(re.Reason, "Orders.OrderDate has 12 dates with no row in RetailCalendar: 2026-07-01, 2026-07-04 and 10 more.") {
		t.Errorf("reason: %v", err)
	}
	// A measure with no calendar sends no calendar query.
	plain := retailSales
	plain.Calendar = nil
	e = &Engine{Measures: []sqlm.Measure{plain}, Run: fakeRetail(t, 0)}
	if cats := e.Catalogs(context.Background(), sqlm.Groups(e.Measures)); cats[0].Calendar.HasRetail() {
		t.Error("a measure with no calendar has a retail calendar")
	}
}
