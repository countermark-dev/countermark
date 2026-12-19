// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlparse

import "strings"

// Render prints e back as SQL for one table: column names keep their case,
// lose any table or alias in front, and go through quote. String is for
// comparing; Render is for writing a measure.
func Render(e Expr, quote func(string) string) string {
	switch x := e.(type) {
	case nil:
		return ""
	case Col:
		if x.Name == "*" {
			return "*"
		}
		return quote(x.Name)
	case Lit:
		return x.String()
	case Agg:
		if x.Star {
			return x.Func + "(*)"
		}
		d := ""
		if x.Distinct {
			d = "DISTINCT "
		}
		return x.Func + "(" + d + Render(x.Arg, quote) + ")"
	case Call:
		parts := make([]string, len(x.Args))
		for i, a := range x.Args {
			parts[i] = Render(a, quote)
		}
		return strings.ToUpper(x.Name) + "(" + strings.Join(parts, ", ") + ")"
	case Bin:
		l, r := Render(x.L, quote), Render(x.R, quote)
		if b, ok := x.L.(Bin); ok && prec(b.Op) < prec(x.Op) {
			l = "(" + l + ")"
		}
		if b, ok := x.R.(Bin); ok && prec(b.Op) <= prec(x.Op) {
			r = "(" + r + ")"
		}
		return l + " " + x.Op + " " + r
	case Not:
		return "NOT (" + Render(x.X, quote) + ")"
	case Neg:
		return "-(" + Render(x.X, quote) + ")"
	case IsNull:
		if x.Not {
			return Render(x.X, quote) + " IS NOT NULL"
		}
		return Render(x.X, quote) + " IS NULL"
	case In:
		parts := make([]string, len(x.List))
		for i, a := range x.List {
			parts[i] = Render(a, quote)
		}
		not := ""
		if x.Not {
			not = "NOT "
		}
		return Render(x.X, quote) + " " + not + "IN (" + strings.Join(parts, ", ") + ")"
	case Between:
		not := ""
		if x.Not {
			not = "NOT "
		}
		return Render(x.X, quote) + " " + not + "BETWEEN " + Render(x.Lo, quote) + " AND " + Render(x.Hi, quote)
	case Case:
		var s strings.Builder
		s.WriteString("CASE")
		if x.Operand != nil {
			s.WriteString(" " + Render(x.Operand, quote))
		}
		for _, w := range x.Whens {
			s.WriteString(" WHEN " + Render(w[0], quote) + " THEN " + Render(w[1], quote))
		}
		if x.Else != nil {
			s.WriteString(" ELSE " + Render(x.Else, quote))
		}
		return s.String() + " END"
	case Cast:
		return "CAST(" + Render(x.X, quote) + " AS " + x.Type + ")"
	}
	return e.String()
}

func prec(op string) int {
	switch op {
	case "OR":
		return 1
	case "AND":
		return 2
	case "=", "<>", "<", ">", "<=", ">=", "LIKE", "NOT LIKE", "ILIKE", "NOT ILIKE":
		return 3
	case "+", "-", "||":
		return 4
	case "*", "/", "%":
		return 5
	}
	return 6
}
