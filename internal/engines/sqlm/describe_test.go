// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlm

import "testing"

// TestDescribeNamesTheDateColumn: when another definition counts periods
// by another date column, the report says which one countermark.yaml uses.
func TestDescribeNamesTheDateColumn(t *testing.T) {
	m := Measure{Name: "rentals", Expr: "COUNT(*)", Table: "public.rental", DateColumn: "rental_date"}
	if got, want := Describe(m), "rentals in countermark.yaml: COUNT(*) on public.rental"; got != want {
		t.Errorf("Describe = %q, want %q", got, want)
	}
	m.Alts = []Alt{{Label: "by return_date", DateColumn: "return_date"}}
	if got, want := Describe(m), "rentals in countermark.yaml: COUNT(*) on public.rental by rental_date"; got != want {
		t.Errorf("Describe = %q, want %q", got, want)
	}
	m.Alts = []Alt{{Label: "with no filter", Filter: ""}}
	m.Filter = "active = 1"
	if got, want := Describe(m), "rentals in countermark.yaml: COUNT(*) on public.rental where active = 1"; got != want {
		t.Errorf("Describe = %q, want %q", got, want)
	}
}
