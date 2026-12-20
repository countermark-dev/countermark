// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import "testing"

func TestDashboardWording(t *testing.T) {
	west := DashFilter{Column: "region", Values: []string{"West"}}
	year := DashFilter{Column: "order_year", Values: []string{"2025"}}
	for _, c := range []struct{ got, want string }{
		{DashboardNumber("Total amount", false, []DashFilter{year, west}), "What was the total amount in West in 2025?"},
		{DashboardNumber("Revenue", false, nil), "What was revenue?"},
		{DashboardNumber("Open tickets", false, nil), "What were open tickets?"},
		{DashboardNumber("Number of orders", true, []DashFilter{west}), "How many orders were there in West?"},
		{DashboardNumber("Customers", true, nil), "How many customers were there?"},
		{DashboardNumber("Avg Order Value", false, nil), "What was the average order value?"},
		{DashboardNumber("Total amount", false, []DashFilter{{Column: "sales_channel", Values: []string{"Online"}}}), "What was the total amount for the Online sales channel?"},
		{DashboardNumber("Total amount", false, []DashFilter{{Column: "country", Values: []string{"United Kingdom", "France"}}}), "What was the total amount in United Kingdom or France?"},
		{DashboardNumber("Total amount", false, []DashFilter{{Column: "country", Values: []string{"United Kingdom"}}}), "What was the total amount in the United Kingdom?"},
		{DashboardTop(3, DashboardThings("product_category"), "Total amount", []DashFilter{west}), "Which 3 product categories had the highest total amount in West?"},
		{DashboardTop(3, "months", "Revenue", nil), "Which 3 months had the highest revenue?"},
	} {
		if c.got != c.want {
			t.Errorf("got  %q\nwant %q", c.got, c.want)
		}
	}
}

func TestSkipSummary(t *testing.T) {
	if SkipSummary(nil) != "" {
		t.Fatal("nothing skipped should say nothing")
	}
	got := SkipSummary([]Skipped{{What: "widget", Reason: "parameter with no saved value", Count: 1}, {What: "widget", Reason: "no number to ask about", Count: 2}})
	if want := "3 widgets skipped: no number to ask about (2), parameter with no saved value (1)"; got != want {
		t.Fatalf("%q", got)
	}
	if got := SkipSummary([]Skipped{{What: "widget", Reason: "no number to ask about", Count: 1}}); got != "1 widget skipped: no number to ask about (1)" {
		t.Fatalf("%q", got)
	}
}
