// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package readonly

import (
	"strings"
	"testing"
)

// outsidePlugins are plugins that reach outside the database. A query the
// guard allows never calls one.
var outsidePlugins = []string{"http_request", "http_request_post", "sql_request", "cosmosdb_sql_request", "mysql_request",
	"postgresql_request", "azure_digital_twins_query_request", "python", "r", "externaldata"}

// FuzzCheckKQL: the guard never panics, and never allows a query that
// starts with a dot, has a statement that starts with a dot, or calls a
// plugin that reaches outside. Seeds are in testdata/fuzz/FuzzCheckKQL.
func FuzzCheckKQL(f *testing.F) {
	for _, s := range []string{
		"Orders | summarize v = sum(Amount)",
		".drop table Orders",
		"Orders | count; .drop table Orders",
		"Orders | evaluate http_request('x')",
		"let x = 1; Orders | take x",
		"Orders | where n == '.drop' | count",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, q string) {
		if CheckKQL(q) != nil {
			return
		}
		// An independent, cruder reading: drop comments when there are no
		// quotes to hide a // in, then look at each statement's start.
		if strings.HasPrefix(strings.TrimLeft(q, " \t\r\n"), ".") {
			t.Fatalf("allowed a query that starts with a dot: %q", q)
		}
		if strings.ContainsAny(q, "'\"`[@") {
			return
		}
		plain := q
		var lines []string
		for _, l := range strings.Split(plain, "\n") {
			if i := strings.Index(l, "//"); i >= 0 {
				l = l[:i]
			}
			lines = append(lines, l)
		}
		plain = strings.Join(lines, "\n")
		for _, st := range strings.Split(plain, ";") {
			if strings.HasPrefix(strings.TrimLeft(st, " \t\r\n"), ".") {
				t.Fatalf("allowed a statement that starts with a dot: %q", q)
			}
		}
		fields := strings.FieldsFunc(strings.ToLower(plain), func(r rune) bool {
			return !(r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
		})
		for i, w := range fields {
			if w == "externaldata" {
				t.Fatalf("allowed externaldata: %q", q)
			}
			if w != "evaluate" || i+1 >= len(fields) {
				continue
			}
			next := fields[i+1]
			if next == "hint" {
				continue // the plugin comes later; the guard reads hints exactly
			}
			for _, p := range outsidePlugins {
				if next == p {
					t.Fatalf("allowed evaluate %s: %q", p, q)
				}
			}
		}
	})
}
