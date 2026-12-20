// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// retailCatalog is a 4-4-5 calendar from 2023-07-02: FY2024 and FY2026 of
// 52 weeks, FY2025 of 53 with the extra week in period 12, and data from
// 2023-07-02 to 2026-06-27.
func retailCatalog() *model.Catalog {
	d := time.Date(2023, 7, 2, 0, 0, 0, 0, time.UTC)
	rc := &model.RetailCalendar{Pattern: "4-4-5", Periods: 12}
	for y := 2024; y <= 2026; y++ {
		yr := model.RetailYear{Year: y, Start: d}
		for i, w := range []int{4, 4, 5, 4, 4, 5, 4, 4, 5, 4, 4, 5} {
			if y == 2025 && i == 11 {
				w++
			}
			yr.Periods = append(yr.Periods, model.RetailPeriod{Number: i + 1, Quarter: i/3 + 1, Start: d, End: d.AddDate(0, 0, 7*w-1), Weeks: w})
			yr.Weeks += w
			d = d.AddDate(0, 0, 7*w)
		}
		yr.End = d.AddDate(0, 0, -1)
		rc.Years = append(rc.Years, yr)
	}
	return &model.Catalog{Name: "orders",
		Measures: []model.Measure{{Name: "revenue", Table: "orders", Unit: model.UnitCurrency, Spoken: "revenue"}},
		Calendar: &model.Calendar{Table: "orders", DateColumn: "order_date", Year: "order_date.year", Quarter: "order_date.quarter",
			Month: "order_date.month", QuarterFormat: "%d", MonthFormat: "2006-01",
			FiscalYear: "order_date.fiscal_year", FiscalQtr: "order_date.fiscal_quarter", FiscalPeriod: "order_date.fiscal_period",
			FiscalWeek: "order_date.fiscal_week", FiscalYearFormat: "%d", FiscalQtrFormat: "%d",
			First: time.Date(2023, 7, 2, 0, 0, 0, 0, time.UTC), Last: rc.Years[2].End, Retail: rc}}
}

func retailTests(t *testing.T, cat *model.Catalog) map[string]model.Test {
	t.Helper()
	tests := ModelQuestions(cat, "test", model.GenOptions{Plan: map[string]int{KindFiscal: 1000, KindSingle: 100}, Phrasings: 3, Seed: 1}, map[string]bool{})
	out := map[string]model.Test{}
	for _, x := range tests {
		out[x.Question] = x
	}
	return out
}

func TestRetailQuestionWording(t *testing.T) {
	tests := retailTests(t, retailCatalog())
	for q, want := range map[string]struct {
		filters map[string]string
		short   string
		agent   string
	}{
		"What was revenue in fiscal period 3 of FY2025?": {map[string]string{"orders[order_date.fiscal_year]": "2025", "orders[order_date.fiscal_period]": "3"},
			"Revenue FY2025 period 3?", "calendar September 2024"},
		"What was revenue in Q1 of fiscal 2025?": {map[string]string{"orders[order_date.fiscal_year]": "2025", "orders[order_date.fiscal_quarter]": "1"},
			"Revenue fiscal Q1 2025?", "calendar Q3 2024"},
		"What was revenue in the 53rd week of fiscal 2025?": {map[string]string{"orders[order_date.fiscal_year]": "2025", "orders[order_date.fiscal_week]": "53"},
			"Revenue week 53 of fiscal 2025?", ""},
	} {
		x, ok := tests[q]
		if !ok {
			t.Errorf("no test asks %q", q)
			continue
		}
		if x.Kind != KindFiscal || len(x.Query.Filters) != len(want.filters) {
			t.Errorf("%s: %+v", q, x.Query)
		}
		for k, v := range want.filters {
			if x.Query.Filters[k] != v {
				t.Errorf("%s: %s is %q, want %q", q, k, x.Query.Filters[k], v)
			}
		}
		if len(x.Phrasings) == 0 || x.Phrasings[0] != want.short {
			t.Errorf("%s: phrasings %v", q, x.Phrasings)
		}
		var agents []string
		for _, a := range x.Alternates {
			agents = append(agents, a.Agent)
			if a.Cause != score.CauseFiscal {
				t.Errorf("%s: cause %s", q, a.Cause)
			}
		}
		if got := strings.Join(agents, ","); got != want.agent {
			t.Errorf("%s: alternates %q, want %q", q, got, want.agent)
		}
	}
	// Only the 53-week year has a 53rd week.
	for q := range tests {
		if strings.Contains(q, "53rd week") && !strings.Contains(q, "fiscal 2025") {
			t.Errorf("asked %q", q)
		}
	}
	// A calendar year says calendar, and its alternate is the fiscal year
	// with the same number, as the calendar table names it.
	x, ok := tests["What was revenue in calendar year 2024?"]
	if !ok {
		t.Fatal("no calendar year question")
	}
	if len(x.Alternates) != 1 || x.Alternates[0].Query.Filters["orders[order_date.fiscal_year]"] != "2024" {
		t.Errorf("calendar 2024 alternates: %+v", x.Alternates)
	}
}

func TestRetailQuestionsOnlyForFullPeriods(t *testing.T) {
	cat := retailCatalog()
	// Data from the middle of FY2025 period 2.
	cat.Calendar.First = time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC)
	tests := retailTests(t, cat)
	for q := range tests {
		for _, bad := range []string{"FY2024", "fiscal 2024", "fiscal period 1 of FY2025", "fiscal period 2 of FY2025", "Q1 of fiscal 2025"} {
			if strings.Contains(q, bad) {
				t.Errorf("asked %q, with no data for all of it", q)
			}
		}
	}
	if _, ok := tests["What was revenue in fiscal period 3 of FY2025?"]; !ok {
		t.Error("no question about period 3")
	}
}

func TestNoRetailQuestionsWithoutTheCalendar(t *testing.T) {
	cat := retailCatalog()
	cat.Calendar.Retail = nil
	for q, x := range retailTests(t, cat) {
		if x.Kind == KindFiscal || strings.Contains(q, "calendar year") {
			t.Errorf("asked %q", q)
		}
	}
	if PlanFor(10, false)[KindFiscal] != 0 || PlanFor(10, hasFiscal(retailCatalog().Calendar))[KindFiscal] == 0 {
		t.Error("the plan doesn't follow the calendar")
	}
}
