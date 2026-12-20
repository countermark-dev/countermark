// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package dbsql

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func opts() Options {
	v := &View{Name: "main.sales.revenue_mv", DateField: "Order Date", FiscalStart: 7}
	return Options{MeasureView: map[string]*View{"Revenue": v}, Numeric: map[string]bool{"main.sales.orders[qty]": true}}
}

func TestCompile(t *testing.T) {
	mv := "main.sales.revenue_mv"
	for _, c := range []struct {
		q    model.Query
		want string
	}{
		{model.Query{Measure: "Revenue", Filters: map[string]string{mv + "[" + YearField + "]": "2025"}},
			"SELECT MEASURE(`Revenue`) AS v\nFROM `main`.`sales`.`revenue_mv`\nWHERE YEAR(`Order Date`) = 2025"},
		{model.Query{Measure: "Revenue", Filters: map[string]string{mv + "[Country]": "O'Brien", mv + "[" + FiscalYearField + "]": "2026", mv + "[" + FiscalQtrField + "]": "1"}},
			"SELECT MEASURE(`Revenue`) AS v\nFROM `main`.`sales`.`revenue_mv`\nWHERE `Country` = 'O\\'Brien'\n  AND QUARTER(ADD_MONTHS(`Order Date`, 6)) = 1\n  AND YEAR(ADD_MONTHS(`Order Date`, 6)) = 2026"},
		{model.Query{Measure: "Revenue", Filters: map[string]string{mv + "[" + MonthField + "]": "2025-03"}},
			"SELECT MEASURE(`Revenue`) AS v\nFROM `main`.`sales`.`revenue_mv`\nWHERE DATE_FORMAT(`Order Date`, 'yyyy-MM') = '2025-03'"},
		{model.Query{Measure: "Revenue", Filters: map[string]string{mv + "[" + YearField + "]": "2025"}, Top: &model.Top{By: mv + "[Category]", N: 3}},
			"SELECT `Category` AS name, MEASURE(`Revenue`) AS v\nFROM `main`.`sales`.`revenue_mv`\nWHERE YEAR(`Order Date`) = 2025\nGROUP BY ALL\nORDER BY v DESC\nLIMIT 3"},
		{model.Query{Table: "main.sales.orders", Agg: model.AggSum, Column: "amount", Filters: map[string]string{"main.sales.orders[qty]": "2"}},
			"SELECT SUM(CAST(`amount` AS DOUBLE)) AS v\nFROM `main`.`sales`.`orders`\nWHERE `qty` = 2"},
	} {
		got, err := Compile(c.q, opts())
		if err != nil || got != c.want {
			t.Errorf("got %v\n%s\nwant\n%s", err, got, c.want)
		}
	}
	got, err := Compile(model.Query{Measure: "Revenue", Change: &model.Change{On: mv + "[" + YearField + "]", From: "2024", To: "2025"}}, opts())
	if err != nil || !strings.HasPrefix(got, "SELECT try_divide(t.v - f.v, f.v) AS v") || !strings.Contains(got, "YEAR(`Order Date`) = 2025") || !IsScalar(got) {
		t.Fatalf("change: %v\n%s", err, got)
	}
	if _, err := Compile(model.Query{Measure: "Orders"}, opts()); err == nil {
		t.Fatal("a measure in no view compiled")
	}
	if _, err := Compile(model.Query{Measure: "Revenue", Filters: map[string]string{"other.view[x]": "1"}}, opts()); err == nil {
		t.Fatal("a filter on another view compiled")
	}
}

func TestNames(t *testing.T) {
	if got := Table("main.`my.schema`.t"); got != "`main`.`my.schema`.`t`" {
		t.Fatal(got)
	}
	if got := Ident("a`b"); got != "`a``b`" {
		t.Fatal(got)
	}
	b := Batch([]string{"SELECT COUNT(*) AS v\nFROM `t`", "SELECT MEASURE(`R`) AS v\nFROM `mv`"})
	if !strings.Contains(b, ") AS v0,") || !strings.HasSuffix(b, ") AS v1") {
		t.Fatal(b)
	}
}
