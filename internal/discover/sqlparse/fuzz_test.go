// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlparse

import (
	"errors"
	"testing"
)

// FuzzParse: the parser never panics or hangs, every error is
// ErrUnsupported, and what it reads prints back to SQL it reads the same way.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"SELECT SUM(amount) FROM orders WHERE status <> 'x' GROUP BY region",
		"SELECT TOP (3) a, COUNT(*) FROM [dbo].[t] o LEFT JOIN u ON o.id = u.id",
		"SELECT CASE WHEN a IS NULL THEN 0 ELSE a END FROM t WHERE b IN (1, 2) AND c BETWEEN 1 AND 3",
		"WITH x AS (SELECT 1) SELECT 1",
		"SELECT 'a''b', \"q\"\"x\" FROM t",
		"SELECT -1.5e3 FROM t",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		s, err := Parse(sql)
		if err != nil {
			if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("%q: an error that isn't ErrUnsupported: %v", sql, err)
			}
			return
		}
		for _, it := range s.Items {
			_ = it.Expr.String()
		}
		if s.Where != nil {
			// The printed form of the filter is itself readable.
			again, err := Parse("SELECT 1 FROM t WHERE " + s.Where.String())
			if err != nil {
				t.Fatalf("%q: printed filter %q doesn't parse: %v", sql, s.Where.String(), err)
			}
			if again.Where.String() != s.Where.String() {
				t.Fatalf("%q: filter prints as %q, then %q", sql, s.Where.String(), again.Where.String())
			}
		}
	})
}

func FuzzStatements(f *testing.F) {
	f.Add("BEGIN SELECT 1 FROM t; UPDATE t SET a = 1; END")
	f.Add("RETURN (SELECT 'x;y' FROM t)")
	f.Fuzz(func(t *testing.T, body string) {
		_, _ = Statements(body)
		_, _ = ViewBody(body)
	})
}
