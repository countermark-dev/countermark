// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pbir

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/engines/dax"
)

// colDAX writes a column as 'Table'[Column].
func colDAX(f Field) string { return dax.ColumnRef(f.Ref()) }

// valueDAX writes what a value field shows: a measure, or a column summed,
// averaged or counted the way the visual does.
func valueDAX(f Field) string {
	if f.Measure {
		return "[" + strings.ReplaceAll(f.Column, "]", "]]") + "]"
	}
	c := colDAX(f)
	switch f.Agg {
	case 0:
		return "SUM(" + c + ")"
	case 1:
		return "AVERAGE(" + c + ")"
	case 2:
		return "DISTINCTCOUNT(" + c + ")"
	case 3:
		return "MIN(" + c + ")"
	case 4:
		return "MAX(" + c + ")"
	case 5:
		return "COUNTA(" + c + ")"
	case 6:
		return "MEDIAN(" + c + ")"
	}
	return c
}

// litDAX writes a literal value.
func litDAX(l Lit) string {
	switch l.Kind {
	case LitInt:
		return strconv.FormatInt(int64(l.Num), 10)
	case LitNum:
		return strconv.FormatFloat(l.Num, 'f', -1, 64)
	case LitDate:
		t := l.Time
		d := fmt.Sprintf("DATE(%d, %d, %d)", t.Year(), int(t.Month()), t.Day())
		if t.Hour() != 0 || t.Minute() != 0 || t.Second() != 0 {
			d += fmt.Sprintf(" + TIME(%d, %d, %d)", t.Hour(), t.Minute(), t.Second())
		}
		return d
	case LitBool:
		if l.Bool {
			return "TRUE()"
		}
		return "FALSE()"
	case LitNull:
		return "BLANK()"
	}
	return `"` + strings.ReplaceAll(l.Text, `"`, `""`) + `"`
}

var cmpOps = map[int]string{0: "=", 1: ">", 2: ">=", 3: "<", 4: "<="}

// boolDAX writes a condition as a true or false DAX expression. ref writes
// each field: a column, or a measure's column in a table of members.
func boolDAX(c *Cond, ref func(Field) string) string {
	switch c.Op {
	case "and":
		return "(" + boolDAX(c.L, ref) + " && " + boolDAX(c.R, ref) + ")"
	case "or":
		return "(" + boolDAX(c.L, ref) + " || " + boolDAX(c.R, ref) + ")"
	case "not":
		return "NOT (" + boolDAX(c.L, ref) + ")"
	case "in":
		if len(c.Fields) == 1 {
			var vals []string
			for _, r := range c.Rows {
				vals = append(vals, litDAX(r[0]))
			}
			return ref(c.Fields[0]) + " IN {" + strings.Join(vals, ", ") + "}"
		}
		var cols, rows []string
		for _, f := range c.Fields {
			cols = append(cols, ref(f))
		}
		for _, r := range c.Rows {
			var vals []string
			for _, l := range r {
				vals = append(vals, litDAX(l))
			}
			rows = append(rows, "("+strings.Join(vals, ", ")+")")
		}
		return "(" + strings.Join(cols, ", ") + ") IN {" + strings.Join(rows, ", ") + "}"
	case "cmp":
		return ref(c.Fields[0]) + " " + cmpOps[c.Cmp] + " " + litDAX(c.Lit)
	case "contains":
		return "CONTAINSSTRING(" + ref(c.Fields[0]) + ", " + litDAX(c.Lit) + ")"
	case "starts":
		return "LEFT(" + ref(c.Fields[0]) + ", " + strconv.Itoa(len([]rune(c.Lit.Text))) + ") = " + litDAX(c.Lit)
	case "range":
		var parts []string
		col := ref(c.Fields[0])
		if c.Lo != nil {
			parts = append(parts, col+" >= "+litDAX(*c.Lo))
		}
		if c.Hi != nil {
			op := " <= "
			if c.HiOpen {
				op = " < "
			}
			parts = append(parts, col+op+litDAX(*c.Hi))
		}
		if len(parts) == 1 {
			return parts[0]
		}
		return "(" + strings.Join(parts, " && ") + ")"
	}
	return "TRUE()"
}

// filterArg writes a condition on columns as a CALCULATE filter argument:
// TREATAS for a plain list of values, FILTER over the column's values
// otherwise. The reason is set when it can't be written exactly.
func filterArg(c *Cond) (string, string) {
	if c.Op == "in" {
		var vals []string
		for _, r := range c.Rows {
			if len(r) == 1 {
				vals = append(vals, litDAX(r[0]))
				continue
			}
			var t []string
			for _, l := range r {
				t = append(t, litDAX(l))
			}
			vals = append(vals, "("+strings.Join(t, ", ")+")")
		}
		var cols []string
		for _, f := range c.Fields {
			cols = append(cols, colDAX(f))
		}
		return "TREATAS({" + strings.Join(vals, ", ") + "}, " + strings.Join(cols, ", ") + ")", ""
	}
	cols := map[string]Field{}
	for _, f := range c.fields() {
		cols[strings.ToLower(f.Ref())] = f
	}
	if len(cols) != 1 {
		return "", "one of its filters combines conditions on more than one column, which Countermark doesn't rebuild exactly"
	}
	if hasTuple(c) {
		return "", "one of its filters excludes combinations of values, which Countermark doesn't rebuild exactly"
	}
	var f Field
	for _, x := range cols {
		f = x
	}
	return "FILTER(ALL(" + colDAX(f) + "), " + boolDAX(c, colDAX) + ")", ""
}

func hasTuple(c *Cond) bool {
	if c == nil {
		return false
	}
	return (c.Op == "in" && len(c.Fields) > 1) || hasTuple(c.L) || hasTuple(c.R)
}

// calculate writes CALCULATE(expr, args...), or expr alone with no args.
func calculate(expr string, args []string) string {
	if len(args) == 0 {
		return expr
	}
	return "CALCULATE(" + expr + ",\n    " + strings.Join(args, ",\n    ") + ")"
}

// scalarQuery writes a query that returns one number in a column named v,
// the shape every engine batches.
func scalarQuery(expr string, args []string) string {
	return "EVALUATE ROW(\"v\",\n  " + calculate(expr, args) + ")"
}

// dayText writes a date the way questions do: 2 January 2026.
func dayText(t time.Time) string {
	if t.Hour() != 0 || t.Minute() != 0 || t.Second() != 0 {
		return t.Format("2 January 2006 15:04")
	}
	return t.Format("2 January 2006")
}
