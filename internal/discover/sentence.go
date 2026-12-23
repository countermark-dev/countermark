// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package discover

import (
	"fmt"
	"strings"

	"github.com/countermark-dev/countermark/internal/discover/sqlparse"
)

// Title is a measure's name as people read it: "net_revenue" is "Net revenue".
func Title(name string) string {
	s := strings.ReplaceAll(name, "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Sentence says what a proposal is in one plain sentence, then where it was
// found:
//
//	Revenue: the sum of net_amount on orders, leaving out orders where status is cancelled. Found in 3 views and 412 of your team's queries.
func Sentence(p Proposal) string {
	short := p.Table
	if i := strings.LastIndex(short, "."); i >= 0 {
		short = short[i+1:]
	}
	var what string
	switch {
	case p.agg == "COUNT" && p.argPlain == "rows":
		what = "the number of rows in " + short
	case p.agg == "COUNT" && p.distinct:
		what = "the number of different " + p.argPlain + " values in " + short
	case p.agg == "COUNT":
		what = "the number of " + p.argPlain + " values in " + short
	case p.agg == "AVG":
		what = "the average of " + p.argPlain + " on " + short
	default:
		what = "the sum of " + p.argPlain + " on " + short
	}
	if f := filterPlain(p.filterSQL, &Table{Name: p.Table}); f != "" {
		what += ", " + f
	}
	if len(p.Dims) > 0 {
		what += ", by " + dimsPlain(p.Dims)
	}
	return Title(p.Name) + ": " + what + ". " + EvidenceText(p.Evidence) + "."
}

// Explain says how a proposal is worked out, in a few words, naming the
// date column its periods count by:
//
//	Sales = sum of SalesAmount, dated by OrderDate
func Explain(p Proposal) string {
	short := p.Table
	if i := strings.LastIndex(short, "."); i >= 0 {
		short = short[i+1:]
	}
	var what string
	switch {
	case p.agg == "COUNT" && p.argPlain == "rows":
		what = "count of rows in " + short
	case p.agg == "COUNT" && p.distinct:
		what = "count of different " + p.argPlain
	case p.agg == "COUNT":
		what = "count of " + p.argPlain
	case p.agg == "AVG":
		what = "average of " + p.argPlain
	default:
		what = "sum of " + p.argPlain
	}
	s := Title(p.Name) + " = " + what
	if f := filterPlain(p.filterSQL, &Table{Name: p.Table}); f != "" {
		s += ", " + f
	}
	return s + ", dated by " + p.DateColumn
}

// dimsPlain lists dimensions as people say them: "status, region or
// customer segment".
func dimsPlain(ds []Dim) string {
	var out []string
	for _, d := range ds {
		n := strings.ReplaceAll(d.Name, "_", " ")
		if i := strings.Index(n, "."); i > 0 {
			t := n[:i]
			if strings.HasSuffix(t, "ies") {
				t = strings.TrimSuffix(t, "ies") + "y"
			} else if strings.HasSuffix(t, "s") && !strings.HasSuffix(t, "ss") {
				t = strings.TrimSuffix(t, "s")
			}
			n = t + " " + n[i+1:]
		}
		out = append(out, n)
	}
	if len(out) == 1 {
		return out[0]
	}
	return strings.Join(out[:len(out)-1], ", ") + " or " + out[len(out)-1]
}

// EvidenceText says where a definition was found, in words.
func EvidenceText(ev []Evidence) string {
	if len(ev) == 0 {
		return "From the table's columns only: no view or query uses it yet, so it's shown but not scored"
	}
	var views, routines []string
	var runs int64
	hist := false
	examples := 0
	for _, e := range ev {
		switch e.Kind {
		case "example":
			examples++
		case "view":
			views = append(views, e.Name)
		case "routine":
			routines = append(routines, e.Name)
		case "history":
			hist = true
			runs += e.Runs
		}
	}
	var parts []string
	switch {
	case examples == 1:
		parts = append(parts, "your agent's examples (1 example query)")
	case examples > 1:
		parts = append(parts, fmt.Sprintf("your agent's examples (%d example queries)", examples))
	}
	if len(views) == 1 {
		parts = append(parts, "the view "+views[0])
	} else if len(views) > 1 {
		parts = append(parts, fmt.Sprintf("%d views", len(views)))
	}
	if len(routines) == 1 {
		parts = append(parts, "the routine "+routines[0])
	} else if len(routines) > 1 {
		parts = append(parts, fmt.Sprintf("%d routines", len(routines)))
	}
	if hist {
		if runs == 1 {
			parts = append(parts, "1 of your team's queries")
		} else {
			parts = append(parts, fmt.Sprintf("%s of your team's queries", commas(runs)))
		}
	}
	switch len(parts) {
	case 1:
		return "Found in " + parts[0]
	case 2:
		return "Found in " + parts[0] + " and " + parts[1]
	}
	return "Found in " + strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func commas(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// filterPlain says a filter in words: "leaving out orders where status is
// cancelled".
func filterPlain(fs []sqlparse.Expr, t *Table) string {
	if len(fs) == 0 {
		return ""
	}
	rows := t.Short()
	var keep, drop []string
	for _, f := range fs {
		k, d := onePlain(f)
		if k != "" {
			keep = append(keep, k)
		}
		if d != "" {
			drop = append(drop, d)
		}
	}
	var parts []string
	if len(drop) > 0 {
		parts = append(parts, "leaving out "+rows+" where "+strings.Join(drop, " or "))
	}
	if len(keep) > 0 {
		parts = append(parts, "only "+rows+" where "+strings.Join(keep, " and "))
	}
	return strings.Join(parts, ", and ")
}

// onePlain says one condition in words, as what to keep or what to leave out.
func onePlain(f sqlparse.Expr) (keep, drop string) {
	lit := func(e sqlparse.Expr) string {
		if l, ok := e.(sqlparse.Lit); ok {
			if l.Kind == "string" {
				return l.Text
			}
			return strings.ToLower(l.String())
		}
		return sqlparse.Render(e, func(s string) string { return s })
	}
	col := func(e sqlparse.Expr) string { return sqlparse.Render(e, func(s string) string { return s }) }
	switch x := f.(type) {
	case sqlparse.IsNull:
		if x.Not {
			return col(x.X) + " has a value", ""
		}
		return "", col(x.X) + " has a value"
	case sqlparse.In:
		vals := make([]string, len(x.List))
		for i, v := range x.List {
			vals[i] = lit(v)
		}
		s := col(x.X) + " is " + strings.Join(vals, " or ")
		if x.Not {
			return "", s
		}
		return s, ""
	case sqlparse.Bin:
		switch x.Op {
		case "=":
			return col(x.L) + " is " + lit(x.R), ""
		case "<>":
			return "", col(x.L) + " is " + lit(x.R)
		case ">":
			return col(x.L) + " is more than " + lit(x.R), ""
		case ">=":
			return col(x.L) + " is " + lit(x.R) + " or more", ""
		case "<":
			return col(x.L) + " is less than " + lit(x.R), ""
		case "<=":
			return col(x.L) + " is " + lit(x.R) + " or less", ""
		}
	}
	return sqlparse.Render(f, func(s string) string { return s }), ""
}
