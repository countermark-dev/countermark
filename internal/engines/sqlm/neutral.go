// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlm

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// The engine-neutral part of a measure question, for engines that don't
// write SQL, like KQL: which measure or alternative it asks about, and its
// filters as dimension values and one range of days.

// Lookup finds a measure by name, or one of its alternatives written
// name~N, with the alternative's definition in place.
func Lookup(ms []Measure, name string) (Measure, bool) {
	e := &Engine{Measures: ms}
	return e.measure(name)
}

// KeyDate is the date column a measure's period filters name: its own, or
// the main definition's when an alternative counts periods by another.
func KeyDate(m Measure) string {
	if m.keyDate != "" {
		return m.keyDate
	}
	return m.DateColumn
}

// DimFilter is one dimension a question filters on, and its value.
type DimFilter struct{ Column, Value string }

// Slice is a question's filters: dimension values, and the range of days
// [From, To) its calendar fields name. HasRange is false when they name
// no period.
type Slice struct {
	Dims     []DimFilter
	From, To time.Time
	HasRange bool
}

// Resolve splits a question's filters into dimension values and one range
// of days, the same way the SQL engine does. skip, when set, names calendar
// fields another part of the query handles, like fiscal fields a calendar
// table answers; they are left out here.
func Resolve(m Measure, f map[string]string, skip func(col string) bool) (Slice, error) {
	var out Slice
	var year, qtr, fy, fq int
	var month string
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	num := func(col, v string) (int, error) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("%s needs a number, not %q", col, v)
		}
		return n, nil
	}
	key := KeyDate(m)
	for _, k := range keys {
		v := f[k]
		t, col, ok := model.ParseRef(k)
		if !ok || !strings.EqualFold(t, m.Table) {
			return Slice{}, fmt.Errorf("filter %s isn't a column of %s", k, m.Table)
		}
		if skip != nil && skip(col) {
			continue
		}
		var err error
		switch col {
		case key + yearField:
			year, err = num(col, v)
		case key + quarterField:
			qtr, err = num(col, v)
		case key + monthField:
			month = v
		case key + fiscalYearField:
			fy, err = num(col, v)
		case key + fiscalQtrField:
			fq, err = num(col, v)
		default:
			if !hasDim(m, col) {
				return Slice{}, fmt.Errorf("%s isn't one of the dimensions of %s", col, m.Name)
			}
			out.Dims = append(out.Dims, DimFilter{Column: col, Value: v})
		}
		if err != nil {
			return Slice{}, err
		}
	}
	date := func(y, mo int) time.Time {
		return time.Date(y, time.January, 1, 0, 0, 0, 0, time.UTC).AddDate(0, mo-1, 0)
	}
	set := func(from, to time.Time) { out.From, out.To, out.HasRange = from, to, true }
	switch {
	case month != "":
		t, err := time.Parse("2006-01", month)
		if err != nil {
			return Slice{}, fmt.Errorf("month needs the form 2006-01, not %q", month)
		}
		set(t, t.AddDate(0, 1, 0))
	case year != 0 && qtr != 0:
		s := date(year, 3*(qtr-1)+1)
		set(s, s.AddDate(0, 3, 0))
	case year != 0:
		set(date(year, 1), date(year+1, 1))
	case fy != 0:
		if fiscalOf(m.FiscalStart) == 0 {
			return Slice{}, fmt.Errorf("a fiscal period needs fiscal_start_month on %s", m.Name)
		}
		// Fiscal year N ends in calendar year N.
		s := date(fy-1, m.FiscalStart)
		if fq != 0 {
			s = s.AddDate(0, 3*(fq-1), 0)
			set(s, s.AddDate(0, 3, 0))
		} else {
			set(s, s.AddDate(1, 0, 0))
		}
	case qtr != 0 || fq != 0:
		return Slice{}, errors.New("a quarter needs a year")
	}
	return out, nil
}

// HasDim reports whether the measure lists the dimension.
func HasDim(m Measure, col string) bool { return hasDim(m, col) }

// IsCalendarField reports whether col is a calendar field of the measure's
// date column, like order_date.year, rather than a dimension.
func IsCalendarField(m Measure, col string) bool {
	key := KeyDate(m)
	for _, f := range []string{yearField, quarterField, monthField, fiscalYearField, fiscalQtrField} {
		if col == key+f {
			return true
		}
	}
	return strings.HasPrefix(col, key+".fiscal_")
}
