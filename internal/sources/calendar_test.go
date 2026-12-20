// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sources

import (
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestLearnFormats(t *testing.T) {
	cal := &model.Calendar{Table: "Date", Year: "Year", FiscalYear: "FY", FiscalQtr: "FQ", Quarter: "Q", Month: "M", FiscalStart: 7}
	LearnFormats(cal, map[string][]string{
		"FY": {"FY25", "FY26"}, "FQ": {"Q1", "Q2", "Q3", "Q4"}, "Q": {"1", "2", "3", "4"}, "M": {"Jan 2025", "Feb 2025"},
	})
	if cal.FiscalYearValue(2026) != "FY26" || cal.FiscalQtrValue(3) != "Q3" || cal.QuarterValue(2) != "2" {
		t.Fatalf("%+v", cal)
	}
	if cal.MonthValue(time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)) != "Mar 2025" || !cal.MonthHasYear() {
		t.Fatalf("month %q", cal.MonthFormat)
	}

	cal = &model.Calendar{FiscalYear: "FY", FiscalQtr: "FQ", Month: "M", Quarter: "Q", FiscalStart: 4}
	LearnFormats(cal, map[string][]string{"FY": {"2025-26"}, "FQ": {"FQ1"}, "M": {"January", "February"}, "Q": {"Quarter 5"}})
	// A two-year fiscal label can't be written, so fiscal questions are dropped.
	if cal.FiscalYear != "" || cal.FiscalStart != 0 || cal.Quarter != "" {
		t.Fatalf("%+v", cal)
	}
	if cal.MonthFormat != "January" || cal.MonthHasYear() {
		t.Fatalf("month %q", cal.MonthFormat)
	}

	cal = &model.Calendar{FiscalYear: "FY", FiscalQtr: "FQ", FiscalStart: 4}
	LearnFormats(cal, map[string][]string{"FY": {"2026", "2027"}, "FQ": {"1", "2"}})
	if cal.FiscalYearValue(2026) != "2026" || cal.FiscalQtrValue(1) != "1" {
		t.Fatalf("%+v", cal)
	}
	LearnFormats(nil, nil)
	// Defaults: the sample's formats.
	d := &model.Calendar{}
	if d.FiscalYearValue(2026) != "FY2026" || d.FiscalQtrValue(1) != "FQ1" || d.QuarterValue(4) != "Q4" || d.MonthValue(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)) != "2025-01" {
		t.Fatal("defaults changed")
	}
	d.FiscalNamedByStart = true
	if d.FiscalYearValue(2026) != "FY2025" {
		t.Fatal("named by start")
	}
}
