// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package discover

import "github.com/countermark-dev/countermark/internal/discover/sqlparse"

// The rules other packages share with discovery, so that questions taken
// from query history refuse exactly what discovery refuses.

// PrivateColumn reports whether a column holds personal or secret data, or
// is a yes-or-no flag kept as a number. Discovery never makes such a column
// a dimension, and no question takes a value from it.
func PrivateColumn(name string) bool {
	return privateName.MatchString(name) || boolName.MatchString(name)
}

// OwnQuery reports whether a query from history is one Countermark sent.
func OwnQuery(sel *sqlparse.Select) bool { return ownQuery(sel) }

// Aggregate finds the aggregate in a select item the way discovery reads
// it: SUM(x), COALESCE(SUM(x), 0), and SUM(CASE WHEN c THEN x END) as
// SUM(x) where c. filter is that condition, or nil.
func Aggregate(e sqlparse.Expr) (agg sqlparse.Agg, filter sqlparse.Expr, ok bool) {
	return unwrapAgg(e)
}
