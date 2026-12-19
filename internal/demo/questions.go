// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"github.com/countermark-dev/countermark/internal/model"
)

// fileQuestion is one row of the sample question file, with what it means.
// The CSV in sample/ is written from this list (see TestQuestionFile).
type fileQuestion struct {
	Question string
	Query    model.Query
	Unit     model.Unit
}

// FileName is the sample question file's name.
const FileName = "finance-questions.csv"

var fileQuestions = []fileQuestion{
	{"Total revenue for Canada in fiscal 2026", model.Query{Measure: "Revenue", Filters: map[string]string{"Customer[Country]": "Canada", "Date[Fiscal Year]": "FY2026"}}, model.UnitCurrency},
	{"Bikes units sold in 2025", model.Query{Measure: "Units Sold", Filters: map[string]string{"Product[Category]": "Bikes", "Date[Year]": "2025"}}, model.UnitCount},
	{"Gross margin for the United States in 2026", model.Query{Measure: "Gross Margin %", Filters: map[string]string{"Customer[Country]": "United States", "Date[Year]": "2026"}}, model.UnitPercent},
	{"Orders from France in 2024", model.Query{Measure: "Orders", Filters: map[string]string{"Customer[Country]": "France", "Date[Year]": "2024"}}, model.UnitCount},
	{"Returns rate for helmets in 2025", model.Query{Measure: "Returns Rate", Filters: map[string]string{"Product[Category]": "Helmets", "Date[Year]": "2025"}}, model.UnitPercent},
	{"Average order value in Q4 2026", model.Query{Measure: "Avg Order Value", Filters: map[string]string{"Date[Year]": "2026", "Date[Quarter]": "Q4"}}, model.UnitCurrency},
	{"Customers in the United Kingdom in 2026", model.Query{Measure: "Customers", Filters: map[string]string{"Customer[Country]": "United Kingdom", "Date[Year]": "2026"}}, model.UnitCount},
	{"Revenue from accessories in 2024", model.Query{Measure: "Revenue", Filters: map[string]string{"Product[Category]": "Accessories", "Date[Year]": "2024"}}, model.UnitCurrency},
	{"Units of gloves sold in fiscal 2025", model.Query{Measure: "Units Sold", Filters: map[string]string{"Product[Category]": "Gloves", "Date[Fiscal Year]": "FY2025"}}, model.UnitCount},
	{"Sales amount before discounts for Australia in 2026", model.Query{Measure: "Sales Amount", Filters: map[string]string{"Customer[Country]": "Australia", "Date[Year]": "2026"}}, model.UnitCurrency},
}
