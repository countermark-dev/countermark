// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package snowflake

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/engines/sfsql"
	"github.com/countermark-dev/countermark/internal/model"
)

// Model is the part of a semantic view's YAML (or a semantic model file)
// that Countermark reads. Keys follow Snowflake's semantic view YAML
// specification; measures and default_aggregation are the older file
// format's names.
type Model struct {
	Name            string          `yaml:"name"`
	Description     string          `yaml:"description"`
	Tables          []ModelTable    `yaml:"tables"`
	Relationships   []Relationship  `yaml:"relationships"`
	Metrics         []Field         `yaml:"metrics"` // derived metrics, across tables
	VerifiedQueries []VerifiedQuery `yaml:"verified_queries"`
}

// ModelTable is one logical table.
type ModelTable struct {
	Name      string `yaml:"name"`
	BaseTable struct {
		Database string `yaml:"database"`
		Schema   string `yaml:"schema"`
		Table    string `yaml:"table"`
	} `yaml:"base_table"`
	Dimensions     []Field `yaml:"dimensions"`
	TimeDimensions []Field `yaml:"time_dimensions"`
	Facts          []Field `yaml:"facts"`
	Measures       []Field `yaml:"measures"`
	Metrics        []Field `yaml:"metrics"`
}

// Field is a dimension, fact or metric.
type Field struct {
	Name               string   `yaml:"name"`
	Description        string   `yaml:"description"`
	Expr               string   `yaml:"expr"`
	DataType           string   `yaml:"data_type"`
	AccessModifier     string   `yaml:"access_modifier"`
	Synonyms           []string `yaml:"synonyms"`
	DefaultAggregation string   `yaml:"default_aggregation"`
}

func (f Field) private() bool { return strings.EqualFold(f.AccessModifier, "private_access") }

// Relationship joins two logical tables: rows of the left table point to
// one row of the right one.
type Relationship struct {
	Name                string `yaml:"name"`
	LeftTable           string `yaml:"left_table"`
	RightTable          string `yaml:"right_table"`
	RelationshipColumns []struct {
		LeftColumn  string `yaml:"left_column"`
		RightColumn string `yaml:"right_column"`
	} `yaml:"relationship_columns"`
}

// VerifiedQuery is a question with SQL someone checked.
type VerifiedQuery struct {
	Name       string `yaml:"name"`
	Question   string `yaml:"question"`
	SQL        string `yaml:"sql"`
	VerifiedBy string `yaml:"verified_by"`
	VerifiedAt int64  `yaml:"verified_at"`
}

// ParseModel reads semantic view or semantic model YAML.
func ParseModel(text string) (*Model, error) {
	var m Model
	if err := yaml.Unmarshal([]byte(text), &m); err != nil {
		return nil, fmt.Errorf("can't read the semantic model YAML: %w", err)
	}
	return &m, nil
}

// ViewInfo is what Countermark makes of one semantic view.
type ViewInfo struct {
	Catalog *model.Catalog
	View    *sfsql.View
	// Skipped lists metrics that can't be split by the date dimension, so
	// no questions are written about them.
	Skipped []string
}

// SemanticView reads a semantic view's YAML into a catalog, and says how to
// query it with the SEMANTIC_VIEW clause.
//
// A dimension can split a metric only when its table is the metric's own
// table or one the metric's table points to. So the catalog keeps the
// metrics that can be split by the date, and the dimensions that every one
// of those metrics can be split by.
func SemanticView(name string, m *Model, fiscalStart int) (*ViewInfo, error) {
	return readModel(name, m, fiscalStart, false)
}

// SemanticModel reads a semantic model file, which has no object to query:
// its logical tables become WITH clauses over the base tables, joined along
// its relationships. Derived metrics name other metrics, so they're left
// out. Older files' measures are aggregated with their
// default_aggregation.
func SemanticModel(name string, m *Model, fiscalStart int) (*ViewInfo, error) {
	return readModel(name, m, fiscalStart, true)
}

func readModel(name string, m *Model, fiscalStart int, plain bool) (*ViewInfo, error) {
	view := &sfsql.View{Name: name, FiscalStart: fiscalStart, Refs: map[string]sfsql.Ref{}}
	exprs := map[string]string{}
	info := &ViewInfo{View: view}
	tables := map[string]bool{}
	for _, t := range m.Tables {
		tables[strings.ToLower(t.Name)] = true
	}
	reach := reachFunc(m)

	// Names must be unique in the catalog; a name two tables share gets
	// its table in front.
	count := map[string]int{}
	for _, t := range m.Tables {
		for _, f := range concat(t.Dimensions, t.TimeDimensions) {
			count["d:"+strings.ToLower(f.Name)]++
		}
		for _, f := range t.Metrics {
			count["m:"+strings.ToLower(f.Name)]++
		}
		if plain {
			for _, f := range t.Measures {
				count["m:"+strings.ToLower(f.Name)]++
			}
		}
	}
	for _, f := range m.Metrics {
		count["m:"+strings.ToLower(f.Name)]++
	}
	unique := func(kind, table, n string) string {
		if count[kind+strings.ToLower(n)] > 1 && table != "" {
			return table + "_" + n
		}
		return n
	}

	type dim struct {
		name, table string
		date        bool
		numeric     bool
	}
	var dims []dim
	for _, t := range m.Tables {
		for _, f := range t.TimeDimensions {
			if f.private() {
				continue
			}
			n := unique("d:", t.Name, f.Name)
			view.Refs[n] = sfsql.Ref{Table: t.Name, Name: f.Name}
			dims = append(dims, dim{name: n, table: t.Name, date: true})
		}
		for _, f := range t.Dimensions {
			if f.private() {
				continue
			}
			n := unique("d:", t.Name, f.Name)
			view.Refs[n] = sfsql.Ref{Table: t.Name, Name: f.Name}
			typ := strings.ToUpper(f.DataType)
			dims = append(dims, dim{name: n, table: t.Name, date: isDateType(typ), numeric: isNumberType(typ)})
		}
	}
	var date *dim
	for i := range dims {
		if dims[i].date {
			date = &dims[i]
			break
		}
	}

	type metric struct {
		m     model.Measure
		reach map[string]bool
	}
	var metrics []metric
	addMetric := func(table string, f Field, r map[string]bool) {
		if f.private() {
			return
		}
		n := unique("m:", table, f.Name)
		if plain && table == "" {
			info.Skipped = append(info.Skipped, n)
			return
		}
		view.Refs[n] = sfsql.Ref{Table: table, Name: f.Name}
		exprs[n] = f.Expr
		metrics = append(metrics, metric{model.Measure{Name: n, Table: name, Expression: f.Expr, Unit: unitOf(f), Description: f.Description}, r})
	}
	for _, t := range m.Tables {
		for _, f := range t.Metrics {
			addMetric(t.Name, f, reach(t.Name))
		}
		if plain {
			for _, f := range t.Measures {
				if e := aggregate(t.Name, f); e != "" {
					f.Expr = e
					addMetric(t.Name, f, reach(t.Name))
				}
			}
		}
	}
	for _, f := range m.Metrics {
		// A derived metric can be split by what all of its tables can.
		var r map[string]bool
		for _, tn := range tablesIn(f.Expr, tables) {
			r = intersect(r, reach(tn))
		}
		if r == nil {
			r = tables
		}
		addMetric("", f, r)
	}

	cat := &model.Catalog{Name: lastPart(name)}
	if strings.HasPrefix(name, "@") {
		cat.Name = strings.TrimSuffix(strings.TrimSuffix(path.Base(name), ".yaml"), ".yml")
	}
	var allowed map[string]bool
	for _, mt := range metrics {
		if date != nil && !mt.reach[strings.ToLower(date.table)] {
			info.Skipped = append(info.Skipped, mt.m.Name)
			continue
		}
		cat.Measures = append(cat.Measures, mt.m)
		allowed = intersect(allowed, mt.reach)
	}
	if len(cat.Measures) == 0 {
		if len(metrics) == 0 {
			return nil, fmt.Errorf("%s has no public metrics", name)
		}
		return nil, fmt.Errorf("none of the metrics of %s can be split by its date dimension %s", name, date.name)
	}
	for _, d := range dims {
		if d.date || !allowed[strings.ToLower(d.table)] || looksLikeKey(d.name) {
			continue
		}
		if d.numeric {
			continue // numbers make poor filters for questions
		}
		cat.Dimensions = append(cat.Dimensions, model.Dimension{Table: name, Column: d.name})
	}
	if date != nil {
		view.DateField = date.name
		cal := &model.Calendar{Table: name, DateColumn: date.name,
			Year: sfsql.YearField, Quarter: sfsql.QuarterField, Month: sfsql.MonthField,
			QuarterFormat: "%d", MonthFormat: "2006-01"}
		if fiscalStart > 1 {
			cal.FiscalYear, cal.FiscalQtr, cal.FiscalStart = sfsql.FiscalYearField, sfsql.FiscalQtrField, fiscalStart
			cal.FiscalYearFormat, cal.FiscalQtrFormat = "%d", "%d"
		}
		cat.Calendar = cal
	}
	info.Catalog = cat
	if plain {
		p := &sfsql.Plain{Names: map[string]string{}, CTEs: map[string]string{}, Edges: map[string][]sfsql.Join{}, Exprs: exprs}
		for _, t := range m.Tables {
			k := strings.ToLower(t.Name)
			p.Names[k] = t.Name
			p.CTEs[k] = tableCTE(sfsql.Ident("__"+t.Name), t)
		}
		for _, r := range m.Relationships {
			var on []string
			for _, c := range r.RelationshipColumns {
				on = append(on, sfsql.Ref{Table: r.LeftTable, Name: c.LeftColumn}.String()+" = "+sfsql.Ref{Table: r.RightTable, Name: c.RightColumn}.String())
			}
			if len(on) == 0 {
				continue
			}
			l := strings.ToLower(r.LeftTable)
			p.Edges[l] = append(p.Edges[l], sfsql.Join{Left: r.LeftTable, Right: r.RightTable, On: strings.Join(on, " AND ")})
		}
		view.Plain = p
	}
	return info, nil
}

// aggregate writes an older semantic model's measure as an aggregate of its
// logical column, by its default_aggregation (sum when it has none).
func aggregate(table string, f Field) string {
	col := sfsql.Ref{Table: table, Name: f.Name}.String()
	switch strings.ToLower(strings.TrimSpace(f.DefaultAggregation)) {
	case "", "sum":
		return "SUM(" + col + ")"
	case "avg":
		return "AVG(" + col + ")"
	case "min":
		return "MIN(" + col + ")"
	case "max":
		return "MAX(" + col + ")"
	case "median":
		return "MEDIAN(" + col + ")"
	case "count":
		return "COUNT(" + col + ")"
	case "count_distinct":
		return "COUNT(DISTINCT " + col + ")"
	}
	return ""
}

// reachFunc returns the tables each table can be split by: itself and
// every table it points to, directly or through others.
func reachFunc(m *Model) func(string) map[string]bool {
	next := map[string][]string{}
	for _, r := range m.Relationships {
		l := strings.ToLower(r.LeftTable)
		next[l] = append(next[l], strings.ToLower(r.RightTable))
	}
	return func(t string) map[string]bool {
		seen := map[string]bool{}
		stack := []string{strings.ToLower(t)}
		for len(stack) > 0 {
			c := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[c] {
				continue
			}
			seen[c] = true
			stack = append(stack, next[c]...)
		}
		return seen
	}
}

// intersect keeps what's in both; nil is everything.
func intersect(a, b map[string]bool) map[string]bool {
	if a == nil {
		out := map[string]bool{}
		for k := range b {
			out[k] = true
		}
		return out
	}
	for k := range a {
		if !b[k] {
			delete(a, k)
		}
	}
	return a
}

var qualified = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_$]*)\s*\.`)

// tablesIn finds the logical tables an expression names, like orders in
// orders.total_revenue.
func tablesIn(expr string, tables map[string]bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range qualified.FindAllStringSubmatch(expr, -1) {
		t := strings.ToLower(m[1])
		if tables[t] && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

func concat(a, b []Field) []Field { return append(append([]Field{}, a...), b...) }

func isDateType(t string) bool {
	return t == "DATE" || strings.HasPrefix(t, "TIMESTAMP") || strings.HasPrefix(t, "DATETIME")
}

func isNumberType(t string) bool {
	for _, p := range []string{"NUMBER", "DECIMAL", "NUMERIC", "INT", "BIGINT", "SMALLINT", "TINYINT", "BYTEINT", "FLOAT", "DOUBLE", "REAL"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

func unitOf(f Field) model.Unit {
	e := strings.ToUpper(strings.TrimSpace(f.Expr))
	if strings.HasPrefix(e, "COUNT(") || strings.HasPrefix(strings.ToUpper(f.DefaultAggregation), "COUNT") {
		return model.UnitCount
	}
	return model.UnitNumber
}

func lastPart(name string) string {
	parts := sfsql.SplitName(name)
	return sfsql.Unquote(parts[len(parts)-1])
}

func looksLikeKey(n string) bool {
	l := strings.ToLower(n)
	return strings.HasSuffix(l, "key") || strings.HasSuffix(l, "_id") || l == "id" || strings.HasSuffix(l, "_sk")
}

var logicalRef = regexp.MustCompile(`(?i)\b__([A-Za-z_][A-Za-z0-9_$]*)\b`)

// Examples turns the verified queries into example queries Countermark can
// run. Verified SQL names logical tables with two underscores in front
// (FROM __orders) and logical column names; each one it names becomes a
// WITH clause that selects the logical columns from the base table, the
// same mapping the semantic model sets out. SQL that names no logical
// table runs as it is.
func (m *Model) Examples() []model.ExampleQuery {
	byName := map[string]ModelTable{}
	for _, t := range m.Tables {
		byName[strings.ToLower(t.Name)] = t
	}
	var out []model.ExampleQuery
	for _, vq := range m.VerifiedQueries {
		if strings.TrimSpace(vq.Question) == "" || strings.TrimSpace(vq.SQL) == "" {
			continue
		}
		sql := strings.TrimRight(strings.TrimSpace(vq.SQL), ";")
		var ctes []string
		seen := map[string]bool{}
		for _, ref := range logicalRef.FindAllStringSubmatch(sql, -1) {
			t, ok := byName[strings.ToLower(ref[1])]
			if !ok || seen[strings.ToLower(t.Name)] {
				continue
			}
			seen[strings.ToLower(t.Name)] = true
			ctes = append(ctes, tableCTE(ref[0], t))
		}
		if len(ctes) > 0 {
			with := "WITH " + strings.Join(ctes, ",\n")
			if rest, ok := cutWith(sql); ok {
				sql = with + ",\n" + rest
			} else {
				sql = with + "\n" + sql
			}
		}
		out = append(out, model.ExampleQuery{Number: len(out) + 1, Question: strings.TrimSpace(vq.Question), Dialect: "snowflake-sql", Text: sql})
	}
	return out
}

func cutWith(sql string) (string, bool) {
	if len(sql) > 5 && strings.EqualFold(sql[:5], "WITH ") {
		return strings.TrimSpace(sql[5:]), true
	}
	return "", false
}

func tableCTE(alias string, t ModelTable) string {
	var cols []string
	for _, f := range concat(concat(t.Dimensions, t.TimeDimensions), concat(t.Facts, t.Measures)) {
		e := strings.TrimSpace(f.Expr)
		if e == "" {
			e = sfsql.Ident(f.Name)
		}
		cols = append(cols, e+" AS "+sfsql.Ident(f.Name))
	}
	if len(cols) == 0 {
		cols = []string{"*"}
	}
	b := t.BaseTable
	base := sfsql.Table(strings.Join(nonEmpty(b.Database, b.Schema, b.Table), "."))
	return fmt.Sprintf("%s AS (\n  SELECT %s\n  FROM %s AS %s\n)", alias, strings.Join(cols, ",\n    "), base, sfsql.Ident(t.Name))
}

func nonEmpty(s ...string) []string {
	var out []string
	for _, v := range s {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
