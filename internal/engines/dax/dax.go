// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package dax compiles structured queries into DAX.
package dax

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// Options change how a query is written.
type Options struct {
	// Inline maps a measure name to an expression written in its place,
	// for example "Sales Amount" to "SUM(Sales[SalesAmount])".
	Inline map[string]string
	// DropFilters leaves these Table[Column] filters out.
	DropFilters map[string]bool
	// Text marks Table[Column] refs that hold text, so "2025" is quoted.
	// DAX won't compare a text column with a number.
	Text map[string]bool
}

func (o Options) filter(ref, value string) string {
	if o.Text[ref] {
		return ColumnRef(ref) + " = " + quote(value)
	}
	return Filter(ref, value)
}

func quote(v string) string { return `"` + strings.ReplaceAll(v, `"`, `""`) + `"` }

// Compile writes one query as a DAX EVALUATE statement that returns a column named "v".
func Compile(q model.Query, opt Options) (string, error) {
	if q.Table != "" {
		return compileTable(q, opt)
	}
	if q.Measure == "" {
		return "", fmt.Errorf("the query has no measure and no table")
	}
	m := measureRef(q.Measure, opt)
	filters := filterList(q, opt)
	switch {
	case q.Top != nil:
		return compileTop(q, m, filters)
	case q.Change != nil:
		return compileChange(q, m, filters, opt)
	}
	if len(filters) == 0 {
		return fmt.Sprintf("EVALUATE ROW(\"v\", %s)", m), nil
	}
	var b strings.Builder
	b.WriteString("EVALUATE ROW(\"v\",\n  CALCULATE(" + m)
	for _, f := range filters {
		b.WriteString(",\n    " + f)
	}
	b.WriteString("))")
	return b.String(), nil
}

func measureRef(name string, opt Options) string {
	if e, ok := opt.Inline[name]; ok {
		return e
	}
	return "[" + name + "]"
}

func filterList(q model.Query, opt Options) []string {
	var out []string
	for _, k := range q.FilterKeys() {
		if opt.DropFilters[k] {
			continue
		}
		out = append(out, opt.filter(k, q.Filters[k]))
	}
	return out
}

// Filter writes 'Table'[Column] = "value". Whole numbers are written without quotes.
func Filter(ref, value string) string {
	return ColumnRef(ref) + " = " + Literal(value)
}

// ColumnRef writes Table[Column] as 'Table'[Column].
func ColumnRef(ref string) string {
	t, c, ok := model.ParseRef(ref)
	if !ok {
		return ref
	}
	return "'" + strings.ReplaceAll(t, "'", "''") + "'[" + c + "]"
}

// Literal quotes text and leaves whole numbers bare.
func Literal(v string) string {
	if _, err := strconv.Atoi(v); err == nil {
		return v
	}
	return quote(v)
}

func compileTop(q model.Query, m string, filters []string) (string, error) {
	if q.Top.N <= 0 {
		return "", fmt.Errorf("top needs a positive N")
	}
	inner := fmt.Sprintf("SUMMARIZECOLUMNS(%s, \"v\", %s)", ColumnRef(q.Top.By), m)
	if len(filters) > 0 {
		inner = "CALCULATETABLE(\n    " + inner + ",\n    " + strings.Join(filters, ",\n    ") + ")"
	}
	return fmt.Sprintf("EVALUATE TOPN(%d,\n  %s,\n  [v], DESC)\nORDER BY [v] DESC", q.Top.N, inner), nil
}

func compileChange(q model.Query, m string, filters []string, opt Options) (string, error) {
	period := func(v string) string {
		parts := append([]string{m}, filters...)
		parts = append(parts, opt.filter(q.Change.On, v))
		return "CALCULATE(" + strings.Join(parts, ", ") + ")"
	}
	from, to := period(q.Change.From), period(q.Change.To)
	return fmt.Sprintf("EVALUATE ROW(\"v\",\n  DIVIDE(\n    %s\n      - %s,\n    %s))", to, from, from), nil
}

func compileTable(q model.Query, opt Options) (string, error) {
	t := "'" + strings.ReplaceAll(q.Table, "'", "''") + "'"
	var expr string
	switch q.Agg {
	case model.AggCount:
		expr = "COUNTROWS(" + t + ")"
	case model.AggSum:
		expr = "SUM(" + t + "[" + q.Column + "])"
	case model.AggDistinct:
		expr = "DISTINCTCOUNT(" + t + "[" + q.Column + "])"
	default:
		return "", fmt.Errorf("unknown aggregation %q", q.Agg)
	}
	filters := filterList(q, opt)
	if len(filters) == 0 {
		return fmt.Sprintf("EVALUATE ROW(\"v\", %s)", expr), nil
	}
	return fmt.Sprintf("EVALUATE ROW(\"v\",\n  CALCULATE(%s,\n    %s))", expr, strings.Join(filters, ",\n    ")), nil
}
