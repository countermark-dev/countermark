// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package tsql compiles table-mode queries into T-SQL for SQL Server style
// engines, such as the Fabric SQL analytics endpoint and Fabric warehouses.
package tsql

import (
	"fmt"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// Options change how a query is written.
type Options struct {
	// Numeric marks Table[Column] refs that hold numbers, so their filter
	// values aren't quoted.
	Numeric map[string]bool
}

// Ident quotes one name: [Sales Order].
func Ident(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" }

// Table quotes a table name that may have a schema: dbo.Sales is [dbo].[Sales].
func Table(name string) string {
	parts := strings.Split(name, ".")
	for i, p := range parts {
		parts[i] = Ident(strings.Trim(p, "[]"))
	}
	return strings.Join(parts, ".")
}

// Literal quotes text: N'it”s'.
func Literal(v string) string { return "N'" + strings.ReplaceAll(v, "'", "''") + "'" }

// Compile writes a table-mode query as one SELECT returning a column named v.
func Compile(q model.Query, opt Options) (string, error) {
	if q.Table == "" {
		return "", fmt.Errorf("T-SQL here only answers table questions; measure %q needs the semantic model", q.Measure)
	}
	var expr string
	switch q.Agg {
	case model.AggCount:
		expr = "COUNT_BIG(*)"
	case model.AggSum:
		expr = "SUM(CAST(" + Ident(q.Column) + " AS float))"
	case model.AggDistinct:
		expr = "COUNT_BIG(DISTINCT " + Ident(q.Column) + ")"
	default:
		return "", fmt.Errorf("unknown aggregation %q", q.Agg)
	}
	s := "SELECT " + expr + " AS v FROM " + Table(q.Table)
	var where []string
	for _, k := range q.FilterKeys() {
		t, c, ok := model.ParseRef(k)
		if !ok || !strings.EqualFold(t, q.Table) {
			return "", fmt.Errorf("filter %s isn't a column of %s", k, q.Table)
		}
		v := Literal(q.Filters[k])
		if opt.Numeric[k] {
			v = q.Filters[k]
		}
		where = append(where, Ident(c)+" = "+v)
	}
	if len(where) > 0 {
		s += "\nWHERE " + strings.Join(where, "\n  AND ")
	}
	return s, nil
}
