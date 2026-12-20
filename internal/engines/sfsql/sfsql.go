// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package sfsql compiles structured queries into Snowflake SQL: metrics on
// semantic views with the SEMANTIC_VIEW clause, and table-mode counts and
// sums on plain tables.
package sfsql

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// Calendar fields that aren't dimensions of a semantic view. Countermark
// writes them as functions of the view's date dimension, so a view needs
// only a date.
const (
	YearField       = "__year"
	QuarterField    = "__quarter"
	MonthField      = "__month"
	FiscalYearField = "__fiscal_year"
	FiscalQtrField  = "__fiscal_quarter"
)

// Ref is a name inside a semantic view: the logical table and the name of
// a metric or dimension in it. Derived metrics have no table.
type Ref struct {
	Table string
	Name  string
}

// String writes the ref as SQL: orders.order_date.
func (r Ref) String() string {
	if r.Table == "" {
		return Ident(r.Name)
	}
	return Ident(r.Table) + "." + Ident(r.Name)
}

// View is a semantic view the compiler knows.
type View struct {
	Name string // DB.SCHEMA.VIEW
	// DateField is the catalog name of the date dimension the calendar
	// fields are made from.
	DateField   string
	FiscalStart int // 1 to 12; 0 or 1 means the calendar year
	// Refs maps a measure or dimension name, as the catalog has it, to its
	// place in the view.
	Refs map[string]Ref
	// Plain is set for a semantic model file, which has no object to query.
	Plain *Plain
}

// Plain says how to query a semantic model file: each logical table is a
// WITH clause over its base table, and tables are joined along the model's
// relationships.
type Plain struct {
	Names map[string]string // logical table, lower case, to its name
	CTEs  map[string]string // logical table, lower case, to its WITH clause
	Edges map[string][]Join // left table, lower case, to the tables it points to
	Exprs map[string]string // measure to its aggregate expression
}

// Join is one relationship: Left's rows point to one row of Right.
type Join struct {
	Left, Right string
	On          string
}

// from writes the FROM clause for a metric on root that names columns of
// the tables in need, and lists the tables it uses.
func (p *Plain) from(root string, need []string) (string, []string, error) {
	root = strings.ToLower(root)
	parent := map[string]Join{}
	order := []string{root}
	seen := map[string]bool{root: true}
	for i := 0; i < len(order); i++ {
		for _, j := range p.Edges[order[i]] {
			r := strings.ToLower(j.Right)
			if !seen[r] {
				seen[r] = true
				parent[r] = j
				order = append(order, r)
			}
		}
	}
	use := map[string]bool{root: true}
	for _, n := range need {
		n = strings.ToLower(n)
		if !seen[n] {
			return "", nil, fmt.Errorf("%s can't be split by columns of %s: no relationship leads there", p.Names[root], p.Names[n])
		}
		for n != root && !use[n] {
			use[n] = true
			n = strings.ToLower(parent[n].Left)
		}
	}
	alias := func(t string) string { return Ident("__"+p.Names[t]) + " AS " + Ident(p.Names[t]) }
	b := "FROM " + alias(root)
	tables := []string{root}
	for _, t := range order[1:] {
		if use[t] {
			b += "\nLEFT JOIN " + alias(t) + " ON " + parent[t].On
			tables = append(tables, t)
		}
	}
	return b, tables, nil
}

// Select writes "SELECT what FROM one logical table", with its WITH clause
// in front and rest after.
func (p *Plain) Select(table, what, rest string) string {
	t := strings.ToLower(table)
	q := p.with([]string{t}) + "SELECT " + what + "\nFROM " + Ident("__"+p.Names[t]) + " AS " + Ident(p.Names[t])
	if rest != "" {
		q += "\n" + rest
	}
	return q
}

func (p *Plain) with(tables []string) string {
	ctes := make([]string, 0, len(tables))
	for _, t := range tables {
		ctes = append(ctes, p.CTEs[t])
	}
	return "WITH " + strings.Join(ctes, ",\n") + "\n"
}

// compilePlain writes a query on a semantic model file's tables.
func compilePlain(q model.Query, v *View, m Ref, where []string) (string, error) {
	p := v.Plain
	expr, ok := p.Exprs[q.Measure]
	if !ok {
		return "", fmt.Errorf("measure %q has no expression", q.Measure)
	}
	var need []string
	add := func(ref string) {
		if _, col, ok := model.ParseRef(ref); ok {
			if strings.HasPrefix(col, "__") {
				col = v.DateField
			}
			if r, ok := v.Refs[col]; ok && r.Table != "" {
				need = append(need, r.Table)
			}
		}
	}
	for _, k := range q.FilterKeys() {
		add(k)
	}
	if q.Top != nil {
		add(q.Top.By)
	}
	if q.Change != nil {
		add(q.Change.On)
	}
	from, tables, err := p.from(m.Table, need)
	if err != nil {
		return "", err
	}
	w := func(conds []string) string {
		if len(conds) == 0 {
			return ""
		}
		return "\nWHERE " + strings.Join(conds, "\n  AND ")
	}
	with := p.with(tables)
	switch {
	case q.Top != nil:
		if q.Top.N <= 0 {
			return "", fmt.Errorf("top needs a positive N")
		}
		_, col, _ := model.ParseRef(q.Top.By)
		d, ok := v.Refs[col]
		if !ok {
			return "", fmt.Errorf("%s isn't a dimension of %s", col, v.Name)
		}
		return fmt.Sprintf("%sSELECT %s AS name, %s AS v\n%s%s\nGROUP BY 1\nORDER BY v DESC NULLS LAST\nLIMIT %d", with, d, expr, from, w(where), q.Top.N), nil
	case q.Change != nil:
		period := func(val string) (string, error) {
			f, err := filter(q.Change.On, val, v, Options{})
			if err != nil {
				return "", err
			}
			return "SELECT " + expr + " AS v\n" + from + w(append(append([]string{}, where...), f)), nil
		}
		to, err := period(q.Change.To)
		if err != nil {
			return "", err
		}
		fr, err := period(q.Change.From)
		if err != nil {
			return "", err
		}
		return with + "SELECT (t.v - f.v) / NULLIF(f.v, 0) AS v\nFROM (" + indent(to) + ") t\nCROSS JOIN (" + indent(fr) + ") f", nil
	}
	return with + "SELECT " + expr + " AS v\n" + from + w(where), nil
}

// Options say where measures live and how values are written.
type Options struct {
	// Views are the semantic views read so far, by upper-case name.
	Views map[string]*View
	// MeasureView maps a measure name to a view, for a query that names no
	// dimension.
	MeasureView map[string]*View
	// Numeric marks Table[Column] refs that hold numbers, so their values
	// aren't quoted.
	Numeric map[string]bool
}

var simple = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*$`)

// Ident writes a logical name. A plain name is left bare, so Snowflake
// matches it in any case; anything else is put in double quotes.
func Ident(s string) string {
	if simple.MatchString(s) {
		return s
	}
	return Quote(s)
}

// Quote puts a name in double quotes, which keeps its case.
func Quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

var upper = regexp.MustCompile(`^[A-Z_][A-Z0-9_$]*$`)

// Exact writes a stored name, as SHOW and INFORMATION_SCHEMA give it. An
// upper-case name stays bare; any other is quoted so its case is kept.
func Exact(s string) string {
	if upper.MatchString(s) {
		return s
	}
	return Quote(s)
}

// Table writes DB.SCHEMA.NAME, quoting the parts that need it. Parts
// already in double quotes are kept as they are.
func Table(name string) string {
	parts := SplitName(name)
	for i, p := range parts {
		if strings.HasPrefix(p, `"`) {
			continue
		}
		parts[i] = Ident(p)
	}
	return strings.Join(parts, ".")
}

// SplitName splits DB.SCHEMA.NAME, keeping dots inside double quotes. Quoted
// parts keep their quotes.
func SplitName(name string) []string {
	var parts []string
	var cur strings.Builder
	quoted := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '"':
			cur.WriteByte(c)
			if quoted && i+1 < len(name) && name[i+1] == '"' {
				cur.WriteByte('"')
				i++
				continue
			}
			quoted = !quoted
		case c == '.' && !quoted:
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(parts, cur.String())
}

// Unquote takes the quotes off one part of a name.
func Unquote(p string) string {
	if len(p) >= 2 && strings.HasPrefix(p, `"`) && strings.HasSuffix(p, `"`) {
		return strings.ReplaceAll(p[1:len(p)-1], `""`, `"`)
	}
	return p
}

// Literal quotes text. Snowflake reads backslash escapes in string
// literals, so backslashes are doubled as well as quotes.
func Literal(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}

// Compile writes one query. Single answers come back in a column named v;
// lists put the names first.
func Compile(q model.Query, opt Options) (string, error) {
	if q.Table != "" {
		return compileTable(q, opt)
	}
	if q.Measure == "" {
		return "", fmt.Errorf("the query has no measure and no table")
	}
	v := viewOf(q, opt)
	if v == nil {
		return "", fmt.Errorf("measure %q isn't in any semantic view Countermark has read", q.Measure)
	}
	m, ok := v.Refs[q.Measure]
	if !ok {
		return "", fmt.Errorf("measure %q isn't in %s", q.Measure, v.Name)
	}
	where, err := filters(q, v, opt)
	if err != nil {
		return "", err
	}
	if v.Plain != nil {
		return compilePlain(q, v, m, where)
	}
	switch {
	case q.Top != nil:
		if q.Top.N <= 0 {
			return "", fmt.Errorf("top needs a positive N")
		}
		_, col, ok := model.ParseRef(q.Top.By)
		if !ok {
			return "", fmt.Errorf("can't read %q", q.Top.By)
		}
		d, ok := v.Refs[col]
		if !ok {
			return "", fmt.Errorf("%s isn't a dimension of %s", col, v.Name)
		}
		return fmt.Sprintf("SELECT name, v\nFROM SEMANTIC_VIEW(\n  %s\n  DIMENSIONS %s AS name\n  METRICS %s AS v%s\n)\nORDER BY v DESC NULLS LAST\nLIMIT %d",
			Table(v.Name), d, m, whereClause(where), q.Top.N), nil
	case q.Change != nil:
		period := func(val string) (string, error) {
			f, err := filter(q.Change.On, val, v, opt)
			if err != nil {
				return "", err
			}
			return scalar(v, m, append(append([]string{}, where...), f)), nil
		}
		to, err := period(q.Change.To)
		if err != nil {
			return "", err
		}
		fr, err := period(q.Change.From)
		if err != nil {
			return "", err
		}
		return "SELECT (t.v - f.v) / NULLIF(f.v, 0) AS v\nFROM (" + indent(to) + ") t\nCROSS JOIN (" + indent(fr) + ") f", nil
	}
	return scalar(v, m, where), nil
}

func scalar(v *View, m Ref, where []string) string {
	return fmt.Sprintf("SELECT v\nFROM SEMANTIC_VIEW(\n  %s\n  METRICS %s AS v%s\n)", Table(v.Name), m, whereClause(where))
}

// viewOf finds the query's semantic view from the dimensions it names.
func viewOf(q model.Query, opt Options) *View {
	refs := q.FilterKeys()
	if q.Top != nil {
		refs = append(refs, q.Top.By)
	}
	if q.Change != nil {
		refs = append(refs, q.Change.On)
	}
	for _, r := range refs {
		if t, _, ok := model.ParseRef(r); ok {
			if v := opt.Views[strings.ToUpper(t)]; v != nil {
				return v
			}
		}
	}
	return opt.MeasureView[q.Measure]
}

func indent(s string) string { return "\n  " + strings.ReplaceAll(s, "\n", "\n  ") + "\n" }

func whereClause(w []string) string {
	if len(w) == 0 {
		return ""
	}
	return "\n  WHERE " + strings.Join(w, "\n    AND ")
}

func filters(q model.Query, v *View, opt Options) ([]string, error) {
	var out []string
	for _, k := range q.FilterKeys() {
		f, err := filter(k, q.Filters[k], v, opt)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// filter writes one condition on a dimension. Calendar fields become
// functions of the date dimension.
func filter(ref, value string, v *View, opt Options) (string, error) {
	t, col, ok := model.ParseRef(ref)
	if !ok {
		return "", fmt.Errorf("can't read %q", ref)
	}
	if !strings.EqualFold(t, v.Name) {
		return "", fmt.Errorf("filter %s isn't a dimension of %s", ref, v.Name)
	}
	num := func(expr string) (string, error) {
		n, err := strconv.Atoi(value)
		if err != nil {
			return "", fmt.Errorf("%s needs a number, not %q", col, value)
		}
		return fmt.Sprintf("%s = %d", expr, n), nil
	}
	if strings.HasPrefix(col, "__") {
		dr, ok := v.Refs[v.DateField]
		if !ok {
			return "", fmt.Errorf("%s has no date dimension", v.Name)
		}
		d := dr.String()
		shift := 0
		if v.FiscalStart > 1 {
			shift = 13 - v.FiscalStart
		}
		fiscal := fmt.Sprintf("DATEADD(month, %d, %s)", shift, d)
		switch col {
		case YearField:
			return num("YEAR(" + d + ")")
		case QuarterField:
			return num("QUARTER(" + d + ")")
		case MonthField:
			return "TO_CHAR(" + d + ", 'YYYY-MM') = " + Literal(value), nil
		case FiscalYearField:
			return num("YEAR(" + fiscal + ")")
		case FiscalQtrField:
			return num("QUARTER(" + fiscal + ")")
		}
	}
	d, ok := v.Refs[col]
	if !ok {
		return "", fmt.Errorf("%s isn't a dimension of %s", col, v.Name)
	}
	if opt.Numeric[ref] {
		if _, err := strconv.ParseFloat(value, 64); err == nil {
			return d.String() + " = " + value, nil
		}
	}
	return d.String() + " = " + Literal(value), nil
}

func compileTable(q model.Query, opt Options) (string, error) {
	var expr string
	switch q.Agg {
	case model.AggCount:
		expr = "COUNT(*)"
	case model.AggSum:
		expr = "SUM(CAST(" + Exact(q.Column) + " AS DOUBLE))"
	case model.AggDistinct:
		expr = "COUNT(DISTINCT " + Exact(q.Column) + ")"
	default:
		return "", fmt.Errorf("unknown aggregation %q", q.Agg)
	}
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
		where = append(where, Exact(c)+" = "+v)
	}
	w := ""
	if len(where) > 0 {
		w = "\nWHERE " + strings.Join(where, "\n  AND ")
	}
	return "SELECT " + expr + " AS v\nFROM " + exactTable(q.Table) + w, nil
}

// exactTable writes a stored table name, part by part.
func exactTable(name string) string {
	parts := SplitName(name)
	for i, p := range parts {
		if !strings.HasPrefix(p, `"`) {
			parts[i] = Exact(p)
		}
	}
	return strings.Join(parts, ".")
}

// IsScalar reports whether a compiled query returns one value in column v,
// so it can be put in a batch as a scalar subquery.
func IsScalar(text string) bool {
	return strings.HasPrefix(text, "SELECT v\nFROM SEMANTIC_VIEW(") || strings.HasPrefix(text, "SELECT (t.v - f.v)") ||
		strings.HasPrefix(text, "SELECT COUNT(") || strings.HasPrefix(text, "SELECT SUM(")
}

// Batch puts scalar queries in one SELECT: one column v0, v1, ... each.
func Batch(texts []string) string {
	var b strings.Builder
	b.WriteString("SELECT")
	for i, t := range texts {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "\n  (%s) AS v%d", indent(t), i)
	}
	return b.String()
}
