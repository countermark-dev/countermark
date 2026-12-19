// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestIsPluralMeasure(t *testing.T) {
	for _, c := range []struct {
		m    string
		want bool
	}{
		{"cancellations", true},
		{"sales", true},
		{"cancellations in Mexico", true},
		{"revenue", false},
		{"average order value", false},
		{"cancellation rate", false},
		{"gross", false},
		{"status", false},
		{"bonus", false},
		{"transaction amount in NA", false},
		{"", false},
	} {
		if got := isPluralMeasure(c.m); got != c.want {
			t.Errorf("isPluralMeasure(%q) = %v, want %v", c.m, got, c.want)
		}
	}
}

func TestTwoValues(t *testing.T) {
	for _, c := range []struct {
		vals []string
		yes  string
		ok   bool
	}{
		{[]string{"Quick Buy", "Not Quick Buy"}, "Quick Buy", true},
		{[]string{"not online", "Online"}, "Online", true},
		{[]string{"Member", "Non-Member"}, "Member", true},
		{[]string{"Discount", "No Discount"}, "Discount", true},
		{[]string{"US", "CA"}, "", false},
		{[]string{"Quick Buy", "Not Quick Buy", "Other"}, "", false},
		{[]string{"Quick Buy"}, "", false},
	} {
		yes, ok := twoValues(c.vals)
		if yes != c.yes || ok != c.ok {
			t.Errorf("twoValues(%v) = %q, %v; want %q, %v", c.vals, yes, ok, c.yes, c.ok)
		}
	}
}

func TestTwoValueFilter(t *testing.T) {
	d := model.Dimension{Table: "dbt", Column: "transaction__quick_buy_transaction", Noun: "quick buy transaction"}
	if f := twoValueFilter(d, "Quick Buy", "Not Quick Buy"); f.long != "for transactions that weren't Quick Buy" || f.value != "non-Quick Buy" {
		t.Errorf("no: %+v", f)
	}
	if f := twoValueFilter(d, "Quick Buy", "Quick Buy"); f.long != "for Quick Buy transactions" {
		t.Errorf("yes: %+v", f)
	}
	// With no noun left, the table names the rows.
	o := model.Dimension{Table: "Orders", Column: "Online", Noun: "online"}
	if f := twoValueFilter(o, "Online", "Not Online"); f.long != "for orders that weren't Online" {
		t.Errorf("table: %+v", f)
	}
}

func TestTwoValueFilterNonValue(t *testing.T) {
	// "customer type" describes customers, and "Non-Member" reads well in
	// front of them.
	d := model.Dimension{Table: "sales.orders", Column: "customer_type", Noun: "customer type"}
	if f := twoValueFilter(d, "Member", "Non-Member"); f.long != "for Non-Member customers" || f.value != "non-Member" {
		t.Errorf("no: %+v", f)
	}
	if f := twoValueFilter(d, "Member", "Member"); f.long != "for Member customers" {
		t.Errorf("yes: %+v", f)
	}
}

func TestFilterForLabels(t *testing.T) {
	for _, c := range []struct {
		d    model.Dimension
		v    string
		want string
	}{
		{model.Dimension{Column: "channel", Noun: "channel"}, "Partner", "for the Partner channel"},
		{model.Dimension{Column: "sales_channel", Noun: "sales channel"}, "Online", "for the Online sales channel"},
		{model.Dimension{Column: "category", Noun: "category"}, "Bikes", "for Bikes"},
		{model.Dimension{Column: "region", Noun: "region"}, "Europe", "in Europe"},
		{model.Dimension{Column: "country", Noun: "country"}, "Netherlands", "in the Netherlands"},
	} {
		if got := filterFor(c.d, c.v); got != c.want {
			t.Errorf("filterFor(%s, %s) = %q, want %q", c.d.Noun, c.v, got, c.want)
		}
	}
}

func TestDoublesPlace(t *testing.T) {
	country := model.Dimension{Table: "dbt", Column: "customer__customer_country", Noun: "customer country"}
	category := model.Dimension{Table: "Product", Column: "Category", Noun: "category"}
	mx := model.Measure{Name: "cancellations_mx", Spoken: "cancellations in Mexico"}
	if !doublesPlace(mx, country) {
		t.Error("cancellations in Mexico by country should be left out")
	}
	if doublesPlace(mx, category) {
		t.Error("cancellations in Mexico for a category reads fine")
	}
	if doublesPlace(model.Measure{Name: "Revenue"}, country) {
		t.Error("revenue by country reads fine")
	}
}

func TestFilteredWording(t *testing.T) {
	country := &filterPhrase{value: "CA", long: "in CA"}
	p := period{long: "in 2025", short: "2025", bare: "in 2025"}
	for _, c := range []struct {
		m    model.Measure
		f    *filterPhrase
		want string
	}{
		{model.Measure{Name: "Cancellations", Unit: model.UnitCurrency}, country, "What were cancellations in CA in 2025?"},
		{model.Measure{Name: "Transactions", Unit: model.UnitCount}, country, "How many transactions were there in CA in 2025?"},
		{model.Measure{Name: "Number of Orders", Unit: model.UnitCount}, country, "How many orders were there in CA in 2025?"},
		{model.Measure{Name: "Units Sold", Unit: model.UnitCount}, country, "How many units did we sell in CA in 2025?"},
		{model.Measure{Name: "Revenue", Unit: model.UnitCurrency}, country, "What was revenue in CA in 2025?"},
		{model.Measure{Name: "Avg Order Value", Unit: model.UnitCurrency}, country, "What was the average order value in CA in 2025?"},
		{model.Measure{Name: "revenue_usd", Spoken: "revenue", Unit: model.UnitCurrency},
			&filterPhrase{value: "non-Quick Buy", long: "for transactions that weren't Quick Buy"},
			"What was revenue for transactions that weren't Quick Buy in 2025?"},
	} {
		got := candidate{kind: KindFiltered, measure: c.m, period: p, filter: c.f}.phrasings()[0]
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.m.Name, got, c.want)
		}
	}
}

func TestSingleWording(t *testing.T) {
	p := period{long: "in 2025", short: "2025", bare: "in 2025"}
	for _, c := range []struct {
		m    model.Measure
		want string
	}{
		{model.Measure{Name: "Cancellations", Unit: model.UnitCurrency}, "What were cancellations in 2025?"},
		{model.Measure{Name: "Orders", Unit: model.UnitCount}, "How many orders did we have in 2025?"},
		{model.Measure{Name: "Gross Margin", Unit: model.UnitPercent}, "What was the gross margin in 2025?"},
	} {
		if got := (candidate{kind: KindSingle, measure: c.m, period: p}).phrasings()[0]; got != c.want {
			t.Errorf("%s: got %q, want %q", c.m.Name, got, c.want)
		}
	}
}
