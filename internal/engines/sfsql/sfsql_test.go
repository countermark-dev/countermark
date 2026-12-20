// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sfsql

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestCompile(t *testing.T) {
	const name = "SALES.PUBLIC.ORDERS_SV"
	v := &View{Name: name, DateField: "order_date", FiscalStart: 7, Refs: map[string]Ref{
		"revenue": {"orders", "revenue"}, "order_date": {"orders", "order_date"},
		"country": {"customers", "country"}, "Ship Mode": {"orders", "Ship Mode"}, "average_order": {"", "average_order"},
	}}
	opt := Options{Views: map[string]*View{name: v}, MeasureView: map[string]*View{"revenue": v, "average_order": v}}
	ref := func(c string) string { return name + "[" + c + "]" }
	for _, tc := range []struct {
		q    model.Query
		want string
	}{
		{model.Query{Measure: "revenue"}, "SELECT v\nFROM SEMANTIC_VIEW(\n  SALES.PUBLIC.ORDERS_SV\n  METRICS orders.revenue AS v\n)"},
		{model.Query{Measure: "revenue", Filters: map[string]string{ref("country"): "O'Brien's", ref(YearField): "2025"}},
			"SELECT v\nFROM SEMANTIC_VIEW(\n  SALES.PUBLIC.ORDERS_SV\n  METRICS orders.revenue AS v\n  WHERE YEAR(orders.order_date) = 2025\n    AND customers.country = 'O''Brien''s'\n)"},
		{model.Query{Measure: "average_order", Filters: map[string]string{ref(FiscalYearField): "2026", ref(MonthField): "2025-03"}},
			"  METRICS average_order AS v\n  WHERE YEAR(DATEADD(month, 6, orders.order_date)) = 2026\n    AND TO_CHAR(orders.order_date, 'YYYY-MM') = '2025-03'"},
		{model.Query{Measure: "revenue", Top: &model.Top{By: ref("Ship Mode"), N: 3}},
			"SELECT name, v\nFROM SEMANTIC_VIEW(\n  SALES.PUBLIC.ORDERS_SV\n  DIMENSIONS orders.\"Ship Mode\" AS name\n  METRICS orders.revenue AS v\n)\nORDER BY v DESC NULLS LAST\nLIMIT 3"},
		{model.Query{Measure: "revenue", Change: &model.Change{On: ref(YearField), From: "2024", To: "2025"}},
			"SELECT (t.v - f.v) / NULLIF(f.v, 0) AS v\nFROM (\n  SELECT v"},
		{model.Query{Table: "SALES.RAW.RETURNS", Agg: model.AggSum, Column: "amount", Filters: map[string]string{"SALES.RAW.RETURNS[REASON]": `a\b`}},
			"SELECT SUM(CAST(\"amount\" AS DOUBLE)) AS v\nFROM SALES.RAW.RETURNS\nWHERE REASON = 'a\\\\b'"},
	} {
		got, err := Compile(tc.q, opt)
		if err != nil {
			t.Fatalf("%+v: %v", tc.q, err)
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("got:\n%s\nwant it to contain:\n%s", got, tc.want)
		}
	}
	if _, err := Compile(model.Query{Measure: "missing"}, opt); err == nil {
		t.Fatal("unknown measure compiled")
	}
	if _, err := Compile(model.Query{Measure: "revenue", Filters: map[string]string{ref("nope"): "x"}}, opt); err == nil {
		t.Fatal("unknown dimension compiled")
	}
}

func TestNames(t *testing.T) {
	if got := Table(`db."My Schema".view`); got != `db."My Schema".view` {
		t.Fatal(got)
	}
	if Exact("ORDERS") != "ORDERS" || Exact("orders") != `"orders"` || Ident("order date") != `"order date"` {
		t.Fatal("quoting")
	}
	if !IsScalar("SELECT v\nFROM SEMANTIC_VIEW(\n  x\n  METRICS a AS v\n)") || IsScalar("SELECT name, v\nFROM SEMANTIC_VIEW(") {
		t.Fatal("IsScalar")
	}
}
