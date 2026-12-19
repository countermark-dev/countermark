// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package dax

import (
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestCompile(t *testing.T) {
	cases := []struct {
		name string
		q    model.Query
		opt  Options
		want string
	}{
		{"measure only", model.Query{Measure: "Revenue"}, Options{}, `EVALUATE ROW("v", [Revenue])`},
		{"filtered, matches the design", model.Query{Measure: "Revenue", Filters: map[string]string{"Product[Category]": "Bikes", "Date[Year]": "2025"}}, Options{},
			"EVALUATE ROW(\"v\",\n  CALCULATE([Revenue],\n    'Product'[Category] = \"Bikes\",\n    'Date'[Year] = 2025))"},
		{"inline measure", model.Query{Measure: "Sales Amount", Filters: map[string]string{"Date[Year]": "2025"}}, Options{Inline: map[string]string{"Sales Amount": "SUM(Sales[SalesAmount])"}},
			"EVALUATE ROW(\"v\",\n  CALCULATE(SUM(Sales[SalesAmount]),\n    'Date'[Year] = 2025))"},
		{"drop a filter", model.Query{Measure: "Orders", Filters: map[string]string{"Date[Year]": "2025", "Customer[Country]": "Canada"}}, Options{DropFilters: map[string]bool{"Customer[Country]": true}},
			"EVALUATE ROW(\"v\",\n  CALCULATE([Orders],\n    'Date'[Year] = 2025))"},
		{"quotes in values", model.Query{Measure: "Orders", Filters: map[string]string{"Product[Category]": `Kids "Pro"`}}, Options{},
			"EVALUATE ROW(\"v\",\n  CALCULATE([Orders],\n    'Product'[Category] = \"Kids \"\"Pro\"\"\"))"},
		{"top", model.Query{Measure: "Units Sold", Filters: map[string]string{"Date[Year]": "2025"}, Top: &model.Top{By: "Product[Category]", N: 3}}, Options{},
			"EVALUATE TOPN(3,\n  CALCULATETABLE(\n    SUMMARIZECOLUMNS('Product'[Category], \"v\", [Units Sold]),\n    'Date'[Year] = 2025),\n  [v], DESC)\nORDER BY [v] DESC"},
		{"change", model.Query{Measure: "Revenue", Change: &model.Change{On: "Date[Year]", From: "2024", To: "2025"}}, Options{},
			"EVALUATE ROW(\"v\",\n  DIVIDE(\n    CALCULATE([Revenue], 'Date'[Year] = 2025)\n      - CALCULATE([Revenue], 'Date'[Year] = 2024),\n    CALCULATE([Revenue], 'Date'[Year] = 2024)))"},
		{"table count", model.Query{Table: "Sales", Agg: model.AggCount}, Options{}, `EVALUATE ROW("v", COUNTROWS('Sales'))`},
		{"table distinct", model.Query{Table: "Sales", Agg: model.AggDistinct, Column: "CustomerKey"}, Options{}, `EVALUATE ROW("v", DISTINCTCOUNT('Sales'[CustomerKey]))`},
		{"table sum", model.Query{Table: "Sales", Agg: model.AggSum, Column: "Quantity"}, Options{}, `EVALUATE ROW("v", SUM('Sales'[Quantity]))`},
	}
	for _, c := range cases {
		got, err := Compile(c.q, c.opt)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s:\ngot\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
}

func TestCompileErrors(t *testing.T) {
	bad := []model.Query{
		{},
		{Measure: "Revenue", Top: &model.Top{By: "Product[Category]", N: 0}},
		{Table: "Sales", Agg: "median"},
	}
	for _, q := range bad {
		if _, err := Compile(q, Options{}); err == nil {
			t.Errorf("Compile(%+v) gave no error", q)
		}
	}
}
