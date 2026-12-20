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
		// Codes name their field; the field's name is said the way people say it.
		{DashboardNumber("Finished orders", true, []DashFilter{{Column: "o_orderstatus", Values: []string{"F"}}}),
			"How many finished orders were there with order status F?"},
		{DashboardNumber("Finished orders", true, []DashFilter{{Column: "Order status", Values: []string{"F", "O"}}}),
			"How many finished orders were there with order status F or O?"},
		{DashboardNumber("Total amount", false, []DashFilter{{Column: "priority_code", Values: []string{"P1"}}}),
			"What was the total amount with priority code P1?"},
		// A word isn't a code, and a place keeps "in".
		{DashboardNumber("Total amount", false, []DashFilter{{Column: "o_orderstatus", Values: []string{"Finished"}}}),
			"What was the total amount for Finished?"},
		{DashboardNumber("Total amount", false, []DashFilter{{Column: "region", Values: []string{"EU"}}}),
			"What was the total amount in EU?"},
		{DashboardTop(3, DashboardThings("o_orderpriority"), "Total price", nil), "Which 3 order priorities had the highest total price?"},
		{DashboardTop(3, DashboardThings("Priority"), "Total price", nil), "Which 3 priorities had the highest total price?"},
		{DashboardTop(3, DashboardThings("Sales region"), "Total price", nil), "Which 3 sales regions had the highest total price?"},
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

func TestHumanLabel(t *testing.T) {
	for in, want := range map[string]string{
		"o_orderpriority": "order priority",
		"o_totalprice":    "total price",
		"o_orderstatus":   "order status",
		"o_custkey":       "customer key",
		"c_name":          "name",
		"l_extendedprice": "extended price",
		"ps_supplycost":   "supply cost",
		"customer_id":     "customer id",
		"sales_channel":   "sales channel",
		"is_active":       "is active",
		"orderPriority":   "order priority",
		"customerID":      "customer id",
		"amount":          "amount",
		"Region":          "region",
		"qty":             "quantity",
		"zzyzx":           "zzyzx",        // not known words: kept whole
		"ordertotalx":     "ordertotalx",  // only splits when every part is known
		"Sales region":    "Sales region", // a display name is kept
		"x":               "x",
	} {
		if got := HumanLabel(in); got != want {
			t.Errorf("HumanLabel(%q) = %q, want %q", in, got, want)
		}
	}
	// The same name gives the same words every time.
	for i := 0; i < 20; i++ {
		if HumanLabel("o_orderpriority") != "order priority" {
			t.Fatal("not the same every time")
		}
	}
}

func TestIsCode(t *testing.T) {
	for v, want := range map[string]bool{"F": true, "P1": true, "42": true, "N/A": true, "West": false, "2025": false, "1-URGENT": false, "": false, "a": false} {
		if isCode(v) != want {
			t.Errorf("isCode(%q) = %v", v, !want)
		}
	}
}
