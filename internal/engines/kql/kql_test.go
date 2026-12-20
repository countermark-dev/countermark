// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package kql

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

var orders = sqlm.Measure{Name: "revenue", Expr: "sum(Amount)", Table: "Orders", DateColumn: "OrderDate",
	Dimensions: []string{"Region", "Customers.Segment"}, Filter: `Status != "Cancelled"`,
	Joins: []sqlm.Join{{Table: "Customers", On: [][2]string{{"CustomerId", "Id"}}, Filter: "IsCurrent == true"}}}

func TestIdent(t *testing.T) {
	cases := map[string]string{
		"Amount":      "Amount",
		"order_date":  "order_date",
		"Order Date":  "['Order Date']",
		"where":       "['where']",
		"it's":        `['it\'s']`,
		"2025":        "['2025']",
		"Größe":       "['Größe']",
		"back\\slash": `['back\\slash']`,
	}
	for in, want := range cases {
		if got := Ident(in); got != want {
			t.Errorf("Ident(%q) = %s, want %s", in, got, want)
		}
	}
	tables := map[string]string{
		"Orders":          "Orders",
		"ValidOrders()":   "ValidOrders()",
		"Sales.Orders":    `database("Sales").Orders`,
		"Order Lines":     "['Order Lines']",
		"Archive.Old One": `database("Archive").['Old One']`,
	}
	for in, want := range tables {
		if got := Table(in); got != want {
			t.Errorf("Table(%q) = %s, want %s", in, got, want)
		}
	}
	if got := Lit(`say "hi"\n`); got != `"say \"hi\"\\n"` {
		t.Errorf("Lit: %s", got)
	}
}

func TestCompile(t *testing.T) {
	plain := sqlm.Measure{Name: "orders", Expr: "count()", Table: "Orders", DateColumn: "OrderDate", Dimensions: []string{"Region"}}
	spaced := sqlm.Measure{Name: "units", Expr: "sum(['Unit Count'])", Table: "Order Lines", DateColumn: "Ship Date", Dimensions: []string{"Store Name"}}
	e := &Engine{Measures: []sqlm.Measure{orders, plain, spaced}}
	join := `Orders | extend countermark_j1_1 = CustomerId | lookup kind=leftouter (Customers | where (IsCurrent == true) | project countermark_j1_1 = Id, Customers_Segment = Segment) on countermark_j1_1 | where (Status != "Cancelled")`
	cases := []struct {
		q    model.Query
		want string
	}{
		{model.Query{Measure: "orders"}, "Orders | summarize v = count()"},
		{model.Query{Measure: "orders", Filters: map[string]string{"Orders[OrderDate.year]": "2025", "Orders[OrderDate.quarter]": "1"}},
			"Orders | where OrderDate >= datetime(2025-01-01) and OrderDate < datetime(2025-04-01) | summarize v = count()"},
		{model.Query{Measure: "orders", Filters: map[string]string{"Orders[OrderDate.month]": "2025-12", "Orders[Region]": "West"}},
			`Orders | where tostring(Region) == "West" | where OrderDate >= datetime(2025-12-01) and OrderDate < datetime(2026-01-01) | summarize v = count()`},
		{model.Query{Measure: "orders", Top: &model.Top{By: "Orders[Region]", N: 3}, Filters: map[string]string{"Orders[OrderDate.year]": "2024"}},
			"Orders | where OrderDate >= datetime(2024-01-01) and OrderDate < datetime(2025-01-01) | where isnotempty(Region) | summarize v = count() by k = tostring(Region) | sort by v desc nulls last, k asc | take 3"},
		{model.Query{Measure: "revenue", Filters: map[string]string{"Orders[Customers.Segment]": "Retail"}},
			join + ` | where tostring(Customers_Segment) == "Retail" | summarize v = sum(Amount)`},
		{model.Query{Measure: "revenue", Top: &model.Top{By: "Orders[Customers.Segment]", N: 2}},
			join + " | where isnotempty(Customers_Segment) | summarize v = sum(Amount) by k = tostring(Customers_Segment) | sort by v desc nulls last, k asc | take 2"},
		{model.Query{Measure: "units", Filters: map[string]string{"Order Lines[Ship Date.year]": "2025", "Order Lines[Store Name]": "O'Brien's"}},
			`['Order Lines'] | where tostring(['Store Name']) == "O'Brien's" | where ['Ship Date'] >= datetime(2025-01-01) and ['Ship Date'] < datetime(2026-01-01) | summarize v = sum(['Unit Count'])`},
		{model.Query{Measure: "orders", Change: &model.Change{On: "Orders[OrderDate.year]", From: "2024", To: "2025"}},
			"let countermark_a = toscalar(Orders | where OrderDate >= datetime(2025-01-01) and OrderDate < datetime(2026-01-01) | summarize todouble(count())); " +
				"let countermark_b = toscalar(Orders | where OrderDate >= datetime(2024-01-01) and OrderDate < datetime(2025-01-01) | summarize todouble(count())); " +
				"print v = iff(countermark_b == 0, real(null), (countermark_a - countermark_b) / countermark_b)"},
	}
	for _, c := range cases {
		got, err := e.Compile(c.q)
		if err != nil {
			t.Errorf("%+v: %v", c.q, err)
			continue
		}
		if got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.q, got, c.want)
		}
		// Everything the engine writes passes the guard.
		if err := readonly.CheckKQL(got); err != nil {
			t.Errorf("%s: refused: %v", got, err)
		}
	}
	for _, q := range []model.Query{
		{Measure: "missing"},
		{Measure: "orders", Filters: map[string]string{"Orders[Store]": "x"}},
		{Measure: "orders", Filters: map[string]string{"Orders[OrderDate.quarter]": "1"}},
		{Measure: "orders", Top: &model.Top{By: "Orders[Store]", N: 3}},
		{Measure: "orders", Filters: map[string]string{"Orders[OrderDate.fiscal_year]": "2025"}},
	} {
		if got, err := e.Compile(q); err == nil {
			t.Errorf("%+v: compiled to %s", q, got)
		}
	}
}

func TestCompileTable(t *testing.T) {
	e := &Engine{numeric: map[string]bool{"Orders[Amount]": true, "Orders[Qty]": true}}
	cases := []struct {
		q    model.Query
		want string
	}{
		{model.Query{Table: "Orders", Agg: model.AggCount}, "Orders | summarize v = count()"},
		{model.Query{Table: "Orders", Agg: model.AggSum, Column: "Amount", Filters: map[string]string{"Orders[Region]": "West", "Orders[Qty]": "2"}},
			`Orders | where Qty == 2 | where tostring(Region) == "West" | summarize v = sum(todouble(Amount))`},
	}
	for _, c := range cases {
		got, err := e.Compile(c.q)
		if err != nil || got != c.want {
			t.Errorf("%+v:\n got %s %v\nwant %s", c.q, got, err, c.want)
		}
	}
}

func TestCalendarHook(t *testing.T) {
	m := orders
	m.FiscalStart = 7
	var gotFilters map[string]string
	e := &Engine{Measures: []sqlm.Measure{m}, Calendar: func(m sqlm.Measure, f map[string]string) (string, func(string) bool, error) {
		gotFilters = f
		if f["Orders[OrderDate.fiscal_year]"] == "" {
			return "", nil, nil
		}
		return "| where startofday(OrderDate) in ((RetailCalendar | where FiscalYear == " + f["Orders[OrderDate.fiscal_year]"] + " | project Day))",
			func(col string) bool { return strings.HasPrefix(col, "OrderDate.fiscal_") }, nil
	}}
	got, err := e.Compile(model.Query{Measure: "revenue", Filters: map[string]string{"Orders[OrderDate.fiscal_year]": "2025"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got, " | where startofday(OrderDate) in ((RetailCalendar | where FiscalYear == 2025 | project Day)) | summarize v = sum(Amount)") ||
		strings.Contains(got, "datetime(") || gotFilters == nil {
		t.Errorf("calendar step: %s", got)
	}
	if err := readonly.CheckKQL(got); err != nil {
		t.Errorf("refused: %v", err)
	}
	// Without the hook taking it, a fiscal year is a range of days.
	got, err = (&Engine{Measures: []sqlm.Measure{m}}).Compile(model.Query{Measure: "revenue", Filters: map[string]string{"Orders[OrderDate.fiscal_year]": "2025"}})
	if err != nil || !strings.Contains(got, "OrderDate >= datetime(2024-07-01) and OrderDate < datetime(2025-07-01)") {
		t.Errorf("fiscal range: %s %v", got, err)
	}
	e.Calendar = func(sqlm.Measure, map[string]string) (string, func(string) bool, error) {
		return "", nil, errors.New("no calendar for 2031")
	}
	if _, err := e.Compile(model.Query{Measure: "revenue"}); err == nil {
		t.Error("a calendar error was dropped")
	}
}

func TestExecuteChecksFirst(t *testing.T) {
	ran := 0
	e := &Engine{Run: func(context.Context, string) (*model.ResultTable, error) { ran++; return &model.ResultTable{}, nil }}
	if _, err := e.Execute(context.Background(), ".drop table Orders"); err == nil || ran != 0 {
		t.Errorf("a control command ran: %v", err)
	}
	if _, err := e.Execute(context.Background(), "Orders | count"); err != nil || ran != 1 {
		t.Errorf("a query didn't run: %v", err)
	}
	m := sqlm.Measure{Name: "bad", Expr: "sum(Amount) | evaluate http_request('https://example.com')", Table: "Orders", DateColumn: "OrderDate"}
	e.Measures = []sqlm.Measure{m}
	q, err := e.Compile(model.Query{Measure: "bad"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(context.Background(), q); err == nil || ran != 1 {
		t.Errorf("an expr that reaches out ran: %v", err)
	}
}

func TestProbeAndDates(t *testing.T) {
	var sent []string
	e := &Engine{Measures: []sqlm.Measure{orders}, Run: func(_ context.Context, q string) (*model.ResultTable, error) {
		sent = append(sent, q)
		s := "2024-01-05T00:00:00"
		l := "2025-11-30T13:00:00"
		return &model.ResultTable{Columns: []string{"a", "b"}, Rows: [][]model.Value{{{Text: s}, {Text: l}}}}, nil
	}}
	if p := e.Probe(orders); !strings.HasSuffix(p, `| where (Status != "Cancelled") | project OrderDate, Region, Customers_Segment | take 0`) {
		t.Errorf("probe %s", p)
	}
	cats := e.Catalogs(context.Background(), sqlm.Groups(e.Measures))
	if len(cats) != 1 || cats[0].Calendar == nil || cats[0].Calendar.First.Format("2006-01-02") != "2024-01-05" || cats[0].Calendar.Last.Format("2006-01-02") != "2025-11-30" {
		t.Errorf("catalog %+v", cats)
	}
	if sent[0] != "Orders | summarize a = min(OrderDate), b = max(OrderDate)" {
		t.Errorf("date range query %s", sent[0])
	}
}
