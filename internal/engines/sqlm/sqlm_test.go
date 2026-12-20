// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlm

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

func parse(t *testing.T, y string) ([]Measure, error) {
	t.Helper()
	var raw any
	if err := yaml.Unmarshal([]byte(y), &raw); err != nil {
		t.Fatal(err)
	}
	return ParseMeasures("sqlserver", raw)
}

const sample = `
- name: revenue
  expr: SUM(amount)
  table: dbo.orders
  date_column: order_date
  fiscal_start_month: 7
  dimensions: [region, channel]
- name: orders
  expr: COUNT(*)
  table: dbo.orders
  date_column: order_date
  fiscal_start_month: 7
  dimensions: [channel, region]
- name: refund_rate
  expr: AVG(CASE WHEN refunded = 1 THEN 1.0 ELSE 0 END)
  table: dbo.returns
  date_column: returned_on
`

func engine(t *testing.T, d Dialect) *Engine {
	t.Helper()
	ms, err := parse(t, sample)
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{D: d, Measures: ms}
}

func TestParseMeasures(t *testing.T) {
	ms, err := parse(t, sample)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 3 {
		t.Fatalf("got %d measures", len(ms))
	}
	if ms[0].Unit != model.UnitCurrency || ms[1].Unit != model.UnitCount || ms[2].Unit != model.UnitPercent {
		t.Errorf("units %s %s %s", ms[0].Unit, ms[1].Unit, ms[2].Unit)
	}
	if ms[0].FiscalStart != 7 || ms[2].FiscalStart != 0 {
		t.Errorf("fiscal %d %d", ms[0].FiscalStart, ms[2].FiscalStart)
	}
	g := Groups(ms)
	if len(g) != 2 || len(g[0].Measures) != 2 {
		t.Fatalf("groups: %+v", g)
	}
	cat := g[0].Catalog()
	if cat.Calendar.FiscalStart != 7 || cat.Calendar.Year != "order_date.year" || len(cat.Dimensions) != 2 {
		t.Errorf("catalog: %+v %+v", cat.Calendar, cat.Dimensions)
	}
	if g[1].Catalog().Calendar.HasFiscal() {
		t.Error("returns has no fiscal calendar")
	}
}

func TestParseMeasuresErrors(t *testing.T) {
	for _, c := range []struct{ yaml, want string }{
		{`{name: x}`, "isn't a list"},
		{`[{name: x, expr: SUM(a), table: t}]`, "has no date_column"},
		{`[{name: x, expr: SUM(a), table: t, date_column: d, fiscal_start_month: 13}]`, "fiscal_start_month is 13"},
		{`[{name: x, expr: SUM(a), table: t, date_column: d}, {name: X, expr: SUM(b), table: t, date_column: d}]`, "two measures are named"},
		{`[{name: x, expr: SUM(a), table: t, date_column: d, colour: red}]`, "isn't a measure setting"},
		{`[{name: 1x, expr: SUM(a), table: t, date_column: d}]`, "start it with a letter"},
		{`[{name: x, expr: SUM(a), table: t, date_column: d, unit: euros}]`, "unit is euros"},
		{`[{name: x, expr: SUM(a), table: t, date_column: d, dimensions: region}]`, "dimensions isn't a list"},
	} {
		_, err := parse(t, c.yaml)
		var se *SettingError
		if !errors.As(err, &se) || !strings.Contains(se.What+" "+se.Fix, c.want) {
			t.Errorf("%s: got %v, want %q", c.yaml, err, c.want)
		}
	}
}

func TestCompileTSQL(t *testing.T) {
	e := engine(t, TSQL)
	for _, c := range []struct {
		q    model.Query
		want string
	}{
		{model.Query{Measure: "revenue", Filters: map[string]string{"dbo.orders[order_date.year]": "2025", "dbo.orders[region]": "EMEA"}},
			"SELECT SUM(amount) AS v FROM [dbo].[orders] WHERE [region] = N'EMEA' AND [order_date] >= '2025-01-01' AND [order_date] < '2026-01-01'"},
		{model.Query{Measure: "revenue", Filters: map[string]string{"dbo.orders[order_date.fiscal_year]": "2026", "dbo.orders[order_date.fiscal_quarter]": "2"}},
			"SELECT SUM(amount) AS v FROM [dbo].[orders] WHERE [order_date] >= '2025-10-01' AND [order_date] < '2026-01-01'"},
		{model.Query{Measure: "orders", Filters: map[string]string{"dbo.orders[order_date.month]": "2026-11"}},
			"SELECT COUNT(*) AS v FROM [dbo].[orders] WHERE [order_date] >= '2026-11-01' AND [order_date] < '2026-12-01'"},
		{model.Query{Measure: "revenue", Filters: map[string]string{"dbo.orders[order_date.year]": "2026"}, Top: &model.Top{By: "dbo.orders[channel]", N: 3}},
			"SELECT TOP (3) [channel] AS k, SUM(amount) AS v FROM [dbo].[orders] WHERE [order_date] >= '2026-01-01' AND [order_date] < '2027-01-01' AND [channel] IS NOT NULL GROUP BY [channel] ORDER BY v DESC, k"},
		{model.Query{Measure: "revenue", Change: &model.Change{On: "dbo.orders[order_date.year]", From: "2024", To: "2025"}},
			"SELECT (a.v - b.v) / NULLIF(b.v, 0) AS v FROM (SELECT CAST(SUM(amount) AS float) AS v FROM [dbo].[orders] WHERE [order_date] >= '2025-01-01' AND [order_date] < '2026-01-01') a CROSS JOIN (SELECT CAST(SUM(amount) AS float) AS v FROM [dbo].[orders] WHERE [order_date] >= '2024-01-01' AND [order_date] < '2025-01-01') b"},
		{model.Query{Measure: "revenue"}, "SELECT SUM(amount) AS v FROM [dbo].[orders]"},
	} {
		got, err := e.Compile(c.q)
		if err != nil {
			t.Fatalf("%+v: %v", c.q, err)
		}
		if got != c.want {
			t.Errorf("got\n%s\nwant\n%s", got, c.want)
		}
		if err := readonly.CheckSelect(got); err != nil {
			t.Errorf("CheckSelect refused %s: %v", got, err)
		}
	}
}

func TestCompilePostgresAndBigQuery(t *testing.T) {
	q := model.Query{Measure: "revenue", Filters: map[string]string{"dbo.orders[order_date.year]": "2026"}, Top: &model.Top{By: "dbo.orders[region]", N: 2}}
	got, _ := engine(t, Postgres).Compile(q)
	want := `SELECT "region" AS k, SUM(amount) AS v FROM "dbo"."orders" WHERE "order_date" >= DATE '2026-01-01' AND "order_date" < DATE '2027-01-01' AND "region" IS NOT NULL GROUP BY "region" ORDER BY v DESC NULLS LAST, k LIMIT 2`
	if got != want {
		t.Errorf("postgres\n%s\nwant\n%s", got, want)
	}
	got, _ = engine(t, BigQuery).Compile(model.Query{Measure: "revenue", Filters: map[string]string{"dbo.orders[region]": "it's"}})
	want = "SELECT SUM(amount) AS v FROM `dbo.orders` WHERE CAST(`region` AS STRING) = 'it\\'s'"
	if got != want {
		t.Errorf("bigquery\n%s\nwant\n%s", got, want)
	}
}

func TestCompileRefuses(t *testing.T) {
	e := engine(t, TSQL)
	for _, q := range []model.Query{
		{Measure: "profit"},
		{Measure: "refund_rate", Filters: map[string]string{"dbo.returns[returned_on.fiscal_year]": "2026"}},
		{Measure: "revenue", Filters: map[string]string{"dbo.orders[customer]": "Ana"}},
		{Measure: "revenue", Top: &model.Top{By: "dbo.orders[customer]", N: 3}},
		{Measure: "revenue", Filters: map[string]string{"dbo.orders[order_date.quarter]": "2"}},
		{Measure: "revenue", Filters: map[string]string{"dbo.returns[region]": "EMEA"}},
	} {
		if s, err := e.Compile(q); err == nil {
			t.Errorf("%+v compiled to %s, want an error", q, s)
		}
	}
}

func TestCompileTable(t *testing.T) {
	e := &Engine{D: TSQL, numeric: map[string]bool{"orders[qty]": true}}
	got, err := e.Compile(model.Query{Table: "orders", Agg: model.AggSum, Column: "amount", Filters: map[string]string{"orders[qty]": "2", "orders[region]": "EU"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT SUM(CAST([amount] AS float)) AS v FROM [orders] WHERE [qty] = 2 AND [region] = N'EU'"
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
	got, _ = e.Compile(model.Query{Table: "orders", Agg: model.AggCount})
	if got != "SELECT COUNT_BIG(*) AS v FROM [orders]" {
		t.Errorf("count: %s", got)
	}
}

func TestExecuteRefusesWrites(t *testing.T) {
	ran := false
	e := &Engine{D: TSQL, Run: func(context.Context, string) (*model.ResultTable, error) {
		ran = true
		return &model.ResultTable{}, nil
	}}
	for _, q := range []string{"DELETE FROM orders", "SELECT * INTO x FROM orders", "SELECT 1; DROP TABLE orders"} {
		var re *readonly.Error
		if _, err := e.Execute(context.Background(), q); !errors.As(err, &re) {
			t.Errorf("%s: %v", q, err)
		}
	}
	if ran {
		t.Error("a refused query was sent")
	}
	// A measure's own expression is checked as part of the query.
	e.Measures = []Measure{{Name: "x", Expr: "SUM(a) FROM t; DELETE FROM t; SELECT 1", Table: "t", DateColumn: "d"}}
	q, _ := e.Compile(model.Query{Measure: "x"})
	if _, err := e.Execute(context.Background(), q); err == nil || ran {
		t.Errorf("expression with a DELETE ran: %v", err)
	}
}

func TestSamplesAndDates(t *testing.T) {
	e := engine(t, Postgres)
	var sent []string
	e.Run = func(_ context.Context, text string) (*model.ResultTable, error) {
		sent = append(sent, text)
		if strings.HasPrefix(text, "SELECT MIN") {
			return &model.ResultTable{Columns: []string{"a", "b"}, Rows: [][]model.Value{{{Text: "2024-01-03T00:00:00"}, {Text: "2026-12-15"}}}}, nil
		}
		n := 12.0
		return &model.ResultTable{Columns: []string{"k", "v"}, Rows: [][]model.Value{{{Text: "EMEA"}, {Num: &n}}, {{Num: &n}, {Num: &n}}}}, nil
	}
	vals, err := e.SampleValues(context.Background(), model.Dimension{Table: "dbo.orders", Column: "region"}, 5)
	if err != nil || len(vals) != 2 || vals[0] != "EMEA" || vals[1] != "12" {
		t.Fatalf("samples %v %v", vals, err)
	}
	if !strings.Contains(sent[0], `ORDER BY v DESC NULLS LAST, k LIMIT 5`) {
		t.Errorf("sample query: %s", sent[0])
	}
	cats := e.Catalogs(context.Background(), Groups(e.Measures))
	if cats[0].Calendar.First.Format("2006-01-02") != "2024-01-03" || cats[0].Calendar.Last.Format("2006-01-02") != "2026-12-15" {
		t.Errorf("dates %v %v", cats[0].Calendar.First, cats[0].Calendar.Last)
	}
	if got := e.Probe(e.Measures[0]); got != `SELECT "order_date", "region", "channel" FROM "dbo"."orders" WHERE 1 = 0 LIMIT 1` {
		t.Errorf("probe: %s", got)
	}
}

func TestCompileFilterJoinsAndAlternatives(t *testing.T) {
	ms, err := ParseMeasures("postgres", []any{map[string]any{
		"name": "revenue", "expr": "SUM(net_amount)", "table": "sales.orders", "date_column": "order_date",
		"filter":     "status <> 'cancelled'",
		"dimensions": []any{"region", "customers.segment"},
		"joins":      []any{map[string]any{"table": "sales.customers", "on": []any{[]any{"customer_id", "customer_id"}}, "filter": "is_current = 1"}},
		"evidence":   "Found in 3 views", "grade": "B",
		"alternatives": []any{map[string]any{"label": "with no filter", "filter": ""},
			map[string]any{"label": "by ship_date", "filter": "status <> 'cancelled'", "date_column": "ship_date"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{D: Postgres, Measures: ms}
	got, err := e.Compile(model.Query{Measure: "revenue", Filters: map[string]string{"sales.orders[customers.segment]": "Business", "sales.orders[order_date.year]": "2025"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `SELECT SUM(net_amount) AS v FROM (SELECT f.*, j1."segment" AS "customers_segment" FROM "sales"."orders" f LEFT JOIN "sales"."customers" j1 ON f."customer_id" = j1."customer_id" AND (j1."is_current" = 1)) t WHERE (status <> 'cancelled') AND CAST("customers_segment" AS TEXT) = 'Business' AND "order_date" >= DATE '2025-01-01' AND "order_date" < DATE '2026-01-01'`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	alt, err := e.Compile(model.Query{Measure: "revenue~1", Filters: map[string]string{"sales.orders[order_date.year]": "2025"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(alt, "cancelled") {
		t.Errorf("the alternative with no filter has one: %s", alt)
	}
	alt2, err := e.Compile(model.Query{Measure: "revenue~2", Filters: map[string]string{"sales.orders[order_date.year]": "2025"}})
	if err != nil || !strings.Contains(alt2, `"ship_date" >= DATE '2025-01-01'`) {
		t.Errorf("by ship_date: %s %v", alt2, err)
	}
	if _, err := e.Compile(model.Query{Measure: "revenue~3"}); err == nil {
		t.Error("compiled an alternative that doesn't exist")
	}
	if g := Groups(ms); len(g) != 1 || g[0].Grade != model.GradeB {
		t.Errorf("groups: %+v", g)
	}
	found := false
	for _, d := range Groups(ms)[0].Catalog().Dimensions {
		if d.Column == "customers.segment" && d.Noun == "customer segment" {
			found = true
		}
	}
	if !found {
		t.Errorf("no customer segment: %+v", Groups(ms)[0].Catalog().Dimensions)
	}
}

func TestParseMeasuresRefusesDiscoverySettingsThatDontAddUp(t *testing.T) {
	base := func(extra map[string]any) []any {
		m := map[string]any{"name": "revenue", "expr": "SUM(a)", "table": "t", "date_column": "d"}
		for k, v := range extra {
			m[k] = v
		}
		return []any{m}
	}
	for _, tc := range []map[string]any{
		{"grade": "B"}, // B needs evidence
		{"grade": "Z"},
		{"dimensions": []any{"customers.segment"}}, // no join to customers
		{"joins": []any{map[string]any{"table": "c"}}},
		{"alternatives": []any{map[string]any{"filter": "x = 1"}}}, // no label
	} {
		if _, err := ParseMeasures("postgres", base(tc)); err == nil {
			t.Errorf("%v: no error", tc)
		}
	}
}
