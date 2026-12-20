// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlparse

import (
	"errors"
	"regexp"
	"testing"
)

// plainName is a column name KQL takes without quotes.
var plainName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// fuzzQuote writes a column name the way the KQL engine does: as it is
// when it's plain, else in ['...'].
func fuzzQuote(s string) string {
	if plainName.MatchString(s) {
		return s
	}
	return "['" + s + "']"
}

// FuzzParseKQL: the KQL parser never panics or hangs, every error is
// ErrUnsupported, and a filter it reads, written back by RenderKQL, reads
// the same again whenever the parser reads it at all. Seeds are in
// testdata/fuzz/FuzzParseKQL.
func FuzzParseKQL(f *testing.F) {
	for _, s := range []string{
		`Orders | where Channel == "Web" | summarize v = sum(Amount) by Region`,
		`let d = datetime(2025-01-01); Orders | where OrderDate >= d | count`,
		`Orders | lookup (Customers | where IsCurrent == true) on $left.CustomerId == $right.Id | summarize sum(Amount) by Segment`,
		`Orders | where Status !in ("Cancelled", "Returned") and Amount > 0 | summarize countif(Amount > 100), sumif(Amount, Region == 'EU')`,
		`['Order Lines'] | summarize dcount(CustomerId) by bin(OrderDate, 1d) | sort by dcount_CustomerId desc | take 5`,
		`Orders | where Note == 'it''s' | summarize count()`,
		`Orders | where Name has "x" | count`,
		".drop table Orders",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, q string) {
		s, err := ParseKQL(q)
		if err != nil {
			if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("%q: an error that isn't ErrUnsupported: %v", q, err)
			}
			return
		}
		for _, it := range s.Items {
			_ = it.Expr.String()
			_, _ = RenderKQL(it.Expr, fuzzQuote)
		}
		for _, g := range s.GroupBy {
			_ = g.String()
		}
		if s.Where == nil || len(s.Joins) > 0 {
			return
		}
		text, err := RenderKQL(s.Where, fuzzQuote)
		if err != nil {
			return
		}
		again, err := ParseKQL("T | where " + text + " | count")
		if err != nil {
			if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("%q: rendered filter %q: an error that isn't ErrUnsupported: %v", q, text, err)
			}
			return
		}
		if again.Where == nil || again.Where.String() != s.Where.String() {
			got := "nothing"
			if again.Where != nil {
				got = again.Where.String()
			}
			t.Fatalf("%q: filter reads as %s, is written as %q, then reads as %s", q, s.Where.String(), text, got)
		}
	})
}
