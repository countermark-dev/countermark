// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sources

import (
	"regexp"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// LearnFormats sets how a calendar writes its years, quarters and months,
// from a few real values of each column. Values it can't read leave that
// column out of the calendar, so gen never asks a question it would filter
// with a value that doesn't exist.
func LearnFormats(cal *model.Calendar, values map[string][]string) {
	if cal == nil {
		return
	}
	if cal.FiscalYear != "" {
		if f, ok := yearFormat(values[cal.FiscalYear]); ok {
			cal.FiscalYearFormat = f
		} else {
			cal.FiscalYear, cal.FiscalQtr, cal.FiscalStart = "", "", 0
		}
	}
	if cal.FiscalQtr != "" {
		if f, ok := numberFormat(values[cal.FiscalQtr], 4); ok {
			cal.FiscalQtrFormat = f
		} else {
			cal.FiscalYear, cal.FiscalQtr, cal.FiscalStart = "", "", 0
		}
	}
	if cal.Quarter != "" {
		if f, ok := numberFormat(values[cal.Quarter], 4); ok {
			cal.QuarterFormat = f
		} else {
			cal.Quarter = ""
		}
	}
	if cal.Month != "" {
		if f, ok := monthFormat(values[cal.Month]); ok {
			cal.MonthFormat = f
		} else {
			cal.Month = ""
		}
	}
}

var (
	fourDigits = regexp.MustCompile(`(19|20)\d\d`)
	twoDigits  = regexp.MustCompile(`\d\d`)
	oneNumber  = regexp.MustCompile(`\d+`)
)

// yearFormat turns "FY2026" into "FY%d", "2026" into "%d" and "FY26" into "FY%02d".
// Every value must give the same format.
func yearFormat(vals []string) (string, bool) {
	f := ""
	for _, v := range vals {
		v = strings.TrimSpace(v)
		var g string
		switch {
		case len(fourDigits.FindAllString(v, -1)) == 1 && len(oneNumber.FindAllString(v, -1)) == 1:
			g = strings.Replace(v, fourDigits.FindString(v), "%d", 1)
		case len(oneNumber.FindAllString(v, -1)) == 1 && len(oneNumber.FindString(v)) == 2:
			g = strings.Replace(v, twoDigits.FindString(v), "%02d", 1)
		default:
			return "", false
		}
		if strings.Contains(g, "%%") || (f != "" && g != f) {
			return "", false
		}
		f = g
	}
	return f, f != ""
}

// numberFormat turns "Q1" into "Q%d" and "3" into "%d", for numbers 1 to max.
func numberFormat(vals []string, max int) (string, bool) {
	f := ""
	for _, v := range vals {
		v = strings.TrimSpace(v)
		ns := oneNumber.FindAllString(v, -1)
		if len(ns) != 1 || len(ns[0]) != 1 || ns[0] < "1" || ns[0] > string(rune('0'+max)) {
			return "", false
		}
		g := strings.Replace(v, ns[0], "%d", 1)
		if f != "" && g != f {
			return "", false
		}
		f = g
	}
	return f, f != ""
}

var monthLayouts = []string{"2006-01", "2006-1", "2006/01", "200601", "Jan 2006", "January 2006", "Jan-2006", "Jan-06",
	"2006-Jan", "01/2006", "1/2006", "2006 Jan", "2006 January", "Jan", "January", "01", "1"}

// monthFormat finds the one Go time layout that reads every value back the same.
func monthFormat(vals []string) (string, bool) {
	if len(vals) == 0 {
		return "", false
	}
	for _, l := range monthLayouts {
		ok := true
		for _, v := range vals {
			v = strings.TrimSpace(v)
			t, err := time.Parse(l, v)
			if err != nil || t.Format(l) != v {
				ok = false
				break
			}
		}
		if ok {
			return l, true
		}
	}
	return "", false
}
