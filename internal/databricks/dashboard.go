// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/engines/dbsql"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// Why a dashboard widget gives no question. Each reads after a count:
// "2 widgets skipped: no number to ask about (2)".
const (
	SkipGuard     = "SQL fails the read-only check"
	SkipParam     = "parameter with no saved value"
	SkipCustom    = "calculation or filter that can't be reproduced exactly"
	SkipNoNumber  = "no number to ask about"
	SkipUnknown   = "field the dataset doesn't have"
	SkipFails     = "dataset query fails on the SQL warehouse"
	SkipCatalogOf = "dataset sets its own catalog or schema"
)

// TopN is how many names a ranked question asks for.
const TopN = 3

// DashboardRef is a dashboard named in sources:, and the pages and widgets
// to read. Empty lists mean all of them.
type DashboardRef struct {
	ID      string
	Pages   []string // display names or names
	Widgets []string // titles or names
}

// DashColumn is a column a dataset's query returns.
type DashColumn struct {
	Name string
	Type string // the Statement Execution API's type_name: STRING, DECIMAL, DATE, ...
}

// DashQuestion is one question made from a dashboard widget, with the SQL
// that works out its right answer.
type DashQuestion struct {
	Question string
	SQL      string
	Unit     model.Unit
	List     bool
	Page     string
	Widget   string
	Dataset  string
}

// DashSkip is a widget that gives no question, and why.
type DashSkip struct {
	Page   string `json:"page"`
	Widget string `json:"widget"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// DashPlan is what a dashboard gives: questions and skipped widgets.
type DashPlan struct {
	Name      string
	Widgets   int // widgets read, filters not counted
	Questions []DashQuestion
	Skips     []DashSkip
}

// Skipped counts the skipped widgets by reason.
func (p *DashPlan) Skipped(source string) []gen.Skipped {
	n := map[string]int{}
	for _, s := range p.Skips {
		n[s.Reason]++
	}
	var out []gen.Skipped
	for r, c := range n {
		out = append(out, gen.Skipped{Source: source, What: "widget", Reason: r, Count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}

// ColumnsFunc gives the columns a dataset's query returns. A *SQLError
// skips the widgets on that dataset; any other error stops the read.
type ColumnsFunc func(sql string) ([]DashColumn, error)

// ProbeSQL is the query that reads a dataset's columns without reading rows.
func ProbeSQL(dataset string) string {
	return "SELECT *\nFROM (\n" + dataset + "\n) AS d\nLIMIT 0"
}

// skipError is a reason to skip a widget.
type skipError struct{ reason, detail string }

func (e *skipError) Error() string {
	if e.detail != "" {
		return e.reason + ": " + e.detail
	}
	return e.reason
}

func skip(reason, detail string, args ...any) error {
	return &skipError{reason: reason, detail: fmt.Sprintf(detail, args...)}
}

// filterSet is the filters a page puts on one dataset.
type filterSet struct {
	where  []string
	words  []gen.DashFilter
	cols   []string
	err    error            // a filter that can't be reproduced, so every widget it touches is skipped
	params map[string]value // parameter values chosen in a filter widget, by keyword
}

type value struct {
	dataType string
	values   []string
	bad      string // why it can't be used
}

type planner struct {
	d        *lvDashboard
	datasets map[string]lvDataset
	cols     ColumnsFunc
	probed   map[string]probe
	// filters by page name ("" for the global filters page), then dataset.
	filters map[string]map[string]*filterSet
}

type probe struct {
	cols []DashColumn
	err  error
}

// PlanDashboard turns a dashboard's widgets into questions. Each answer is
// the widget's dataset SQL, wrapped in a SELECT that aggregates the
// widget's field with the dashboard's saved filters and parameters, checked
// by readonly.CheckSelect. Nothing is sent but the column probes, through
// cols, and only for SQL that passed the check.
func PlanDashboard(name, serialized string, ref DashboardRef, cols ColumnsFunc) (*DashPlan, error) {
	d, err := parseDashboard(serialized)
	if err != nil {
		return nil, err
	}
	p := &planner{d: d, datasets: map[string]lvDataset{}, cols: cols, probed: map[string]probe{},
		filters: map[string]map[string]*filterSet{}}
	for _, ds := range d.Datasets {
		p.datasets[ds.Name] = ds
	}
	for _, pg := range d.Pages {
		key := pg.Name
		if pg.global() {
			key = ""
		}
		for _, l := range pg.Layout {
			if l.Widget.Spec != nil && strings.HasPrefix(l.Widget.Spec.WidgetType, "filter") {
				p.addFilter(key, l.Widget)
			}
		}
	}
	plan := &DashPlan{Name: name}
	for _, pg := range d.Pages {
		if pg.global() {
			continue
		}
		if len(ref.Pages) > 0 && !nameIn(ref.Pages, pg.DisplayName, pg.Name) {
			continue
		}
		for _, l := range pg.Layout {
			w := l.Widget
			if w.Spec != nil && strings.HasPrefix(w.Spec.WidgetType, "filter") {
				continue
			}
			title := widgetTitle(w)
			if len(ref.Widgets) > 0 && !nameIn(ref.Widgets, title, w.Name) {
				continue
			}
			plan.Widgets++
			qs, err := p.widget(pg, w, title)
			var se *skipError
			switch {
			case errors.As(err, &se):
				plan.Skips = append(plan.Skips, DashSkip{Page: pg.label(), Widget: title, Reason: se.reason, Detail: se.detail})
			case err != nil:
				return nil, err
			default:
				plan.Questions = append(plan.Questions, qs...)
			}
		}
	}
	for _, want := range ref.Pages {
		found := false
		for _, pg := range d.Pages {
			if !pg.global() && nameIn([]string{want}, pg.DisplayName, pg.Name) {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("dashboard %q has no page called %q. Its pages: %s", name, want, strings.Join(pageNames(d), ", "))
		}
	}
	return plan, nil
}

func pageNames(d *lvDashboard) []string {
	var out []string
	for _, pg := range d.Pages {
		if !pg.global() {
			out = append(out, pg.label())
		}
	}
	return out
}

func nameIn(list []string, names ...string) bool {
	for _, want := range list {
		for _, n := range names {
			if n != "" && strings.EqualFold(strings.TrimSpace(want), strings.TrimSpace(n)) {
				return true
			}
		}
	}
	return false
}

func widgetTitle(w lvWidget) string {
	if w.Spec != nil {
		if t := strings.TrimSpace(w.Spec.Frame.Title); t != "" {
			return t
		}
		e := w.Spec.Encodings
		for _, enc := range []*lvEncoding{e.Value, e.Y, e.Angle} {
			if enc != nil && enc.DisplayName != "" {
				return enc.DisplayName
			}
		}
	}
	return w.Name
}

// addFilter records what a filter widget does at its saved value: a
// condition on a field, or a value for a dataset parameter.
func (p *planner) addFilter(page string, w lvWidget) {
	var def *lvSelection
	if w.Spec.Selection != nil {
		def = w.Spec.Selection.DefaultSelection
	}
	for _, enc := range w.Spec.Encodings.Fields {
		q, ok := widgetQuery(w, enc.QueryName)
		if !ok || q.DatasetName == "" {
			continue
		}
		fs := p.filterSet(page, q.DatasetName)
		if enc.ParameterName != "" {
			kw := enc.ParameterName
			for _, qp := range q.Parameters {
				if qp.Name == enc.ParameterName && qp.Keyword != "" {
					kw = qp.Keyword
				}
			}
			if def != nil {
				fs.params[kw] = selectionValue(def, "")
			}
			continue
		}
		if def == nil || (def.Values == nil && def.Range == nil) {
			continue // nothing saved: the filter keeps every row
		}
		expr, ok := q.field(enc.FieldName)
		if !ok {
			fs.err = skip(SkipUnknown, "the filter %q uses a field its query doesn't have", widgetTitle(w))
			continue
		}
		col, ok := bareColumn(expr)
		if !ok {
			fs.err = skip(SkipCustom, "the filter %q filters on %s", widgetTitle(w), expr)
			continue
		}
		v := selectionValue(def, "")
		if v.bad != "" {
			fs.err = skip(SkipCustom, "the filter %q is saved at %s", widgetTitle(w), v.bad)
			continue
		}
		if len(v.values) == 0 {
			continue
		}
		cond, err := condition(col, v)
		if err != nil {
			fs.err = skip(SkipCustom, "the filter %q: %v", widgetTitle(w), err)
			continue
		}
		// The filter's own name for the field, else the filter's title,
		// else the column.
		label := strings.TrimSpace(enc.DisplayName)
		if label == "" || label == enc.FieldName || label == col {
			label = strings.TrimSpace(w.Spec.Frame.Title)
		}
		if label == "" {
			label = col
		}
		fs.where = append(fs.where, cond)
		fs.words = append(fs.words, gen.DashFilter{Column: label, Values: shown(v)})
		fs.cols = append(fs.cols, col)
	}
}

func (p *planner) filterSet(page, dataset string) *filterSet {
	m := p.filters[page]
	if m == nil {
		m = map[string]*filterSet{}
		p.filters[page] = m
	}
	fs := m[dataset]
	if fs == nil {
		fs = &filterSet{params: map[string]value{}}
		m[dataset] = fs
	}
	return fs
}

func widgetQuery(w lvWidget, name string) (lvQuery, bool) {
	for _, q := range w.Queries {
		if q.Name == name {
			return q.Query, true
		}
	}
	if name == "" && len(w.Queries) == 1 {
		return w.Queries[0].Query, true
	}
	return lvQuery{}, false
}

// selectionValue reads a saved selection. A range only works when both
// ends are fixed values; "now-12M/M" depends on the day it's read.
func selectionValue(s *lvSelection, dataType string) value {
	v := value{dataType: dataType}
	switch {
	case s == nil:
	case s.Values != nil:
		if s.Values.DataType != "" {
			v.dataType = s.Values.DataType
		}
		for _, x := range s.Values.Values {
			v.values = append(v.values, x.Value)
		}
	case s.Range != nil:
		v.bad = "a range"
		if s.Range.Min != nil && s.Range.Max != nil {
			v.bad = fmt.Sprintf("a range from %s to %s", s.Range.Min.Value, s.Range.Max.Value)
		}
	}
	return v
}

// shown is how saved values read in a question: a date without its
// midnight time.
func shown(v value) []string {
	out := make([]string, len(v.values))
	for i, x := range v.values {
		out[i] = x
		t := strings.ToUpper(v.dataType)
		if (t == "DATE" || t == "DATETIME" || t == "TIMESTAMP") && len(x) > 10 && reDate.MatchString(x[:10]) {
			if rest := strings.TrimRight(x[11:], "0:.Z"); t == "DATE" || rest == "" {
				out[i] = x[:10]
			}
		}
	}
	return out
}

// condition is the SQL for a filter at its saved values.
func condition(col string, v value) (string, error) {
	var lits []string
	for _, x := range v.values {
		lit, err := literal(v.dataType, x)
		if err != nil {
			return "", err
		}
		lits = append(lits, lit)
	}
	if len(lits) == 1 {
		return dbsql.Ident(col) + " = " + lits[0], nil
	}
	return dbsql.Ident(col) + " IN (" + strings.Join(lits, ", ") + ")", nil
}

var (
	reDate     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	reDateTime = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([ T]\d{2}:\d{2}(:\d{2}(\.\d{1,9})?)?)?(Z|[+-]\d{2}:\d{2})?$`)
	reNumber   = regexp.MustCompile(`^-?\d+(\.\d+)?([eE][-+]?\d+)?$`)
	reInteger  = regexp.MustCompile(`^-?\d+$`)
)

// stringLiteral quotes text. A quote or a backslash in it is written as
// char(39) or char(92), joined with concat: Databricks SQL reads a
// backslash as an escape, standard SQL doesn't, and the read-only check
// reads a query both ways, so neither may be in a string.
func stringLiteral(v string) string {
	if !strings.ContainsAny(v, `'\`) {
		return "'" + v + "'"
	}
	var parts []string
	cur := strings.Builder{}
	flush := func() {
		if cur.Len() > 0 {
			parts = append(parts, "'"+cur.String()+"'")
			cur.Reset()
		}
	}
	for _, r := range v {
		switch r {
		case '\'':
			flush()
			parts = append(parts, "char(39)")
		case '\\':
			flush()
			parts = append(parts, "char(92)")
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	if len(parts) == 1 {
		return parts[0]
	}
	return "concat(" + strings.Join(parts, ", ") + ")"
}

// literal writes a saved value as SQL. Every value is checked against its
// type, so nothing but a quoted string or a plain number goes in the SQL.
func literal(dataType, v string) (string, error) {
	switch strings.ToUpper(dataType) {
	case "", "STRING":
		return stringLiteral(v), nil
	case "INTEGER", "INT", "BIGINT", "LONG", "SMALLINT", "TINYINT":
		if !reInteger.MatchString(v) {
			return "", fmt.Errorf("%q isn't a whole number", v)
		}
		return v, nil
	case "DECIMAL", "DOUBLE", "FLOAT", "NUMBER":
		if !reNumber.MatchString(v) {
			return "", fmt.Errorf("%q isn't a number", v)
		}
		return v, nil
	case "DATE":
		if reDateTime.MatchString(v) && len(v) >= 10 && reDate.MatchString(v[:10]) {
			return "DATE '" + v[:10] + "'", nil
		}
		return "", fmt.Errorf("%q isn't a date", v)
	case "DATETIME", "TIMESTAMP":
		if !reDateTime.MatchString(v) {
			return "", fmt.Errorf("%q isn't a date and time", v)
		}
		return "TIMESTAMP '" + v + "'", nil
	case "BOOLEAN":
		switch strings.ToLower(v) {
		case "true":
			return "TRUE", nil
		case "false":
			return "FALSE", nil
		}
		return "", fmt.Errorf("%q isn't true or false", v)
	}
	return "", fmt.Errorf("values of type %s aren't read yet", dataType)
}

// dataset is a dataset as one page sees it: its SQL with the parameters
// filled in, checked, and its columns.
type dataset struct {
	label string
	sql   string
	cols  []DashColumn
	words []gen.DashFilter
}

func (p *planner) dataset(page, name string) (*dataset, error) {
	ds, ok := p.datasets[name]
	if !ok {
		return nil, skip(SkipUnknown, "its dataset %q isn't in the dashboard", name)
	}
	if ds.Catalog != "" || ds.Schema != "" {
		return nil, skip(SkipCatalogOf, "the dataset %q names %s", ds.label(), strings.Trim(ds.Catalog+"."+ds.Schema, "."))
	}
	text := strings.TrimRight(strings.TrimSpace(ds.sql()), "; \t\r\n")
	if text == "" {
		return nil, skip(SkipCustom, "the dataset %q has no SQL", ds.label())
	}
	overrides := map[string]value{}
	for _, key := range []string{"", page} {
		if fs := p.filters[key][name]; fs != nil {
			for k, v := range fs.params {
				overrides[k] = v
			}
		}
	}
	out := &dataset{label: ds.label()}
	filled, err := fillParams(text, func(kw string) (string, error) {
		var prm *lvParam
		for i := range ds.Parameters {
			if ds.Parameters[i].Keyword == kw {
				prm = &ds.Parameters[i]
			}
		}
		if prm == nil {
			return "", skip(SkipParam, "the dataset %q uses :%s, which it doesn't define", ds.label(), kw)
		}
		multi := strings.EqualFold(prm.ComplexType, "MULTI")
		v, ok := overrides[kw]
		if !ok {
			v = selectionValue(prm.DefaultSelection, prm.DataType)
		}
		if prm.DataType != "" {
			v.dataType = prm.DataType
		}
		if v.bad != "" {
			return "", skip(SkipParam, "the parameter %s is saved at %s, not a fixed value", kw, v.bad)
		}
		if len(v.values) == 0 || (!multi && len(v.values) > 1) {
			return "", skip(SkipParam, "the parameter %s in the dataset %q has no saved value", kw, ds.label())
		}
		var lits []string
		for _, x := range v.values {
			lit, err := literal(v.dataType, x)
			if err != nil {
				return "", skip(SkipParam, "the parameter %s: %v", kw, err)
			}
			lits = append(lits, lit)
		}
		label := prm.DisplayName
		if label == "" {
			label = kw
		}
		if !seenWord(out.words, label) {
			out.words = append(out.words, gen.DashFilter{Column: label, Values: shown(v)})
		}
		if multi {
			return "ARRAY(" + strings.Join(lits, ", ") + ")", nil
		}
		return lits[0], nil
	})
	if err != nil {
		return nil, err
	}
	out.sql = filled
	probeSQL := ProbeSQL(filled)
	if err := readonly.CheckSelect(probeSQL); err != nil {
		return nil, skip(SkipGuard, "the dataset %q: %v", ds.label(), err)
	}
	pr, ok := p.probed[filled]
	if !ok {
		pr.cols, pr.err = p.cols(probeSQL)
		p.probed[filled] = pr
	}
	var sqlErr *SQLError
	var roErr *readonly.Error
	switch {
	case errors.As(pr.err, &roErr):
		return nil, skip(SkipGuard, "the dataset %q: %v", ds.label(), pr.err)
	case errors.As(pr.err, &sqlErr):
		return nil, skip(SkipFails, "the dataset %q: %v", ds.label(), pr.err)
	case pr.err != nil:
		return nil, pr.err
	}
	out.cols = pr.cols
	return out, nil
}

func seenWord(ws []gen.DashFilter, col string) bool {
	for _, w := range ws {
		if strings.EqualFold(w.Column, col) {
			return true
		}
	}
	return false
}

func (d *dataset) column(name string) (DashColumn, bool) {
	for _, c := range d.cols {
		if strings.EqualFold(c.Name, name) {
			return c, true
		}
	}
	return DashColumn{}, false
}

// fillParams puts a value in place of each :name parameter outside quotes
// and comments. A :: cast is left alone.
func fillParams(q string, value func(string) (string, error)) (string, error) {
	var b strings.Builder
	r := []rune(q)
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c == '-' && i+1 < len(r) && r[i+1] == '-':
			j := i
			for j < len(r) && r[j] != '\n' {
				j++
			}
			b.WriteString(string(r[i:j]))
			i = j - 1
		case c == '/' && i+1 < len(r) && r[i+1] == '*':
			end := strings.Index(string(r[i+2:]), "*/")
			if end < 0 {
				return "", skip(SkipGuard, "a comment isn't closed")
			}
			j := i + 2 + len([]rune(string(r[i+2:])[:end])) + 2
			b.WriteString(string(r[i:j]))
			i = j - 1
		case c == '\'' || c == '"' || c == '`':
			j := i + 1
			for ; j < len(r); j++ {
				if r[j] == '\\' && c != '`' {
					j++
					continue
				}
				if r[j] == c {
					break
				}
			}
			if j >= len(r) {
				return "", skip(SkipGuard, "a quote isn't closed")
			}
			b.WriteString(string(r[i : j+1]))
			i = j
		case c == ':' && i+1 < len(r) && isIdentStart(r[i+1]) && (i == 0 || r[i-1] != ':'):
			j := i + 1
			for j < len(r) && isIdentPart(r[j]) {
				j++
			}
			v, err := value(string(r[i+1 : j]))
			if err != nil {
				return "", err
			}
			b.WriteString(v)
			i = j - 1
		case c == ':' && i+1 < len(r) && r[i+1] == ':':
			b.WriteString("::")
			i++
		default:
			b.WriteRune(c)
		}
	}
	return b.String(), nil
}

func isIdentStart(c rune) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c rune) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

// agg is a field's aggregation: SUM(`amount`), COUNT(DISTINCT `id`).
type agg struct {
	fn       string // SUM, AVG, MIN, MAX, COUNT
	distinct bool
	col      string // empty for COUNT(*)
}

var (
	reAgg   = regexp.MustCompile("(?is)^\\s*(SUM|AVG|MIN|MAX|COUNT)\\s*\\(\\s*(DISTINCT\\s+)?(`(?:[^`]|``)+`|\\*)\\s*\\)\\s*$")
	reBare  = regexp.MustCompile("^\\s*`((?:[^`]|``)+)`\\s*$")
	reTrunc = regexp.MustCompile("(?is)^\\s*DATE_TRUNC\\s*\\(\\s*[\"']([A-Za-z]+)[\"']\\s*,\\s*`((?:[^`]|``)+)`\\s*\\)\\s*$")
)

func parseAgg(expr string) (agg, bool) {
	m := reAgg.FindStringSubmatch(expr)
	if m == nil {
		return agg{}, false
	}
	a := agg{fn: strings.ToUpper(m[1]), distinct: m[2] != ""}
	if c := m[3]; c != "*" && c != "`*`" {
		a.col = strings.ReplaceAll(c[1:len(c)-1], "``", "`")
	}
	if a.col == "" && (a.fn != "COUNT" || a.distinct) {
		return agg{}, false
	}
	return a, true
}

func bareColumn(expr string) (string, bool) {
	m := reBare.FindStringSubmatch(expr)
	if m == nil || m[1] == "*" {
		return "", false
	}
	return strings.ReplaceAll(m[1], "``", "`"), true
}

func (a agg) sql() string {
	if a.col == "" {
		return "COUNT(*)"
	}
	d := ""
	if a.distinct {
		d = "DISTINCT "
	}
	return a.fn + "(" + d + dbsql.Ident(a.col) + ")"
}

func (a agg) count() bool { return a.fn == "COUNT" }

// spoken names the number when the dashboard gives it no name.
func (a agg) spoken(datasetLabel string) string {
	col := gen.HumanLabel(a.col)
	switch {
	case a.col == "":
		return "number of " + datasetLabel
	case a.distinct:
		return "number of different " + col + " values"
	case a.fn == "COUNT":
		return "number of " + col + " values"
	case a.fn == "SUM" && strings.HasPrefix(col, "total "):
		return col // o_totalprice is "total price", not "total total price"
	case a.fn == "SUM":
		return "total " + col
	case a.fn == "AVG" && strings.HasPrefix(col, "average "):
		return col
	case a.fn == "AVG":
		return "average " + col
	case a.fn == "MIN":
		return "lowest " + col
	}
	return "highest " + col
}

// group is a chart's category: a column, or a date cut to a year, month or day.
type group struct {
	col    string
	name   string // the SQL that writes each member as text
	things string // the members in the plural: "regions", "months"
}

// label is the field's display name on the widget, if it has one; it
// names the members in the question.
func parseGroup(expr, label string, ds *dataset) (group, error) {
	if col, ok := bareColumn(expr); ok {
		c, ok := ds.column(col)
		if !ok {
			return group{}, skip(SkipUnknown, "%s isn't a column of %q", col, ds.label)
		}
		switch strings.ToUpper(c.Type) {
		case "DATE":
			return group{col: c.Name, name: "DATE_FORMAT(" + dbsql.Ident(c.Name) + ", 'yyyy-MM-dd')", things: "days"}, nil
		case "TIMESTAMP", "TIMESTAMP_NTZ":
			return group{}, skip(SkipCustom, "the chart groups by the time %s, not a day, month or year", c.Name)
		}
		if label == "" {
			label = c.Name
		}
		return group{col: c.Name, name: "CAST(" + dbsql.Ident(c.Name) + " AS STRING)", things: gen.DashboardThings(label)}, nil
	}
	if m := reTrunc.FindStringSubmatch(expr); m != nil {
		col := strings.ReplaceAll(m[2], "``", "`")
		c, ok := ds.column(col)
		if !ok {
			return group{}, skip(SkipUnknown, "%s isn't a column of %q", col, ds.label)
		}
		formats := map[string][2]string{"YEAR": {"yyyy", "years"}, "MONTH": {"yyyy-MM", "months"}, "DAY": {"yyyy-MM-dd", "days"}}
		f, ok := formats[strings.ToUpper(m[1])]
		if !ok {
			return group{}, skip(SkipCustom, "the chart groups dates by %s", strings.ToLower(m[1]))
		}
		return group{col: c.Name, name: fmt.Sprintf("DATE_FORMAT(DATE_TRUNC('%s', %s), '%s')", strings.ToUpper(m[1]), dbsql.Ident(c.Name), f[0]),
			things: f[1]}, nil
	}
	return group{}, skip(SkipCustom, "the chart groups by %s", expr)
}

// number is one aggregated field a widget shows.
type number struct {
	agg  agg
	name string
	unit model.Unit
}

func (p *planner) number(q lvQuery, enc *lvEncoding, ds *dataset, fallback string) (number, error) {
	expr, ok := q.field(enc.FieldName)
	if !ok {
		return number{}, skip(SkipUnknown, "the field %s isn't in the widget's query", enc.FieldName)
	}
	a, ok := parseAgg(expr)
	if !ok {
		return number{}, skip(SkipCustom, "the field is %s", strings.TrimSpace(expr))
	}
	if a.col != "" {
		c, ok := ds.column(a.col)
		if !ok {
			return number{}, skip(SkipUnknown, "%s isn't a column of %q", a.col, ds.label)
		}
		a.col = c.Name
	}
	// A counter's title names its number best; a chart's title names the
	// chart, so its field's display name is used.
	n := number{agg: a, name: strings.TrimSpace(fallback), unit: model.UnitNumber}
	if dn := strings.TrimSpace(enc.DisplayName); n.name == "" && dn != "" && dn != enc.FieldName {
		n.name = dn
	}
	if n.name == "" {
		n.name = a.spoken(ds.label)
	}
	switch {
	case enc.Format != nil && enc.Format.Type == "number-currency":
		n.unit = model.UnitCurrency
	case enc.Format != nil && enc.Format.Type == "number-percent":
		n.unit = model.UnitPercent
	case a.count():
		n.unit = model.UnitCount
	}
	return n, nil
}

var (
	reWhereEq = regexp.MustCompile("(?is)^\\s*`((?:[^`]|``)+)`\\s*=\\s*('(?:[^'\\\\]|\\\\.)*'|-?\\d+(?:\\.\\d+)?)\\s*$")
	reWhereIn = regexp.MustCompile("(?is)^\\s*`((?:[^`]|``)+)`\\s+IN\\s*\\(((?:\\s*(?:'(?:[^'\\\\]|\\\\.)*'|-?\\d+(?:\\.\\d+)?)\\s*,?)+)\\)\\s*$")
	reItem    = regexp.MustCompile(`'(?:[^'\\]|\\.)*'|-?\d+(?:\.\d+)?`)
)

// widgetFilters reads the filters set on the widget itself. Only a field
// equal to one value or in a list can be put in words; anything else is
// skipped rather than guessed at.
func widgetFilters(q lvQuery, ds *dataset) (where []string, words []gen.DashFilter, err error) {
	raw := strings.TrimSpace(string(q.Filters))
	if raw == "" || raw == "null" || raw == "[]" {
		return nil, nil, nil
	}
	var fs []struct {
		Expression string `json:"expression"`
	}
	if json.Unmarshal(q.Filters, &fs) != nil {
		return nil, nil, skip(SkipCustom, "the widget's own filters aren't in a form Countermark reads")
	}
	for _, f := range fs {
		var col string
		var items []string
		if m := reWhereEq.FindStringSubmatch(f.Expression); m != nil {
			col, items = m[1], []string{m[2]}
		} else if m := reWhereIn.FindStringSubmatch(f.Expression); m != nil {
			col, items = m[1], reItem.FindAllString(m[2], -1)
		} else {
			return nil, nil, skip(SkipCustom, "the widget filters on %s", strings.TrimSpace(f.Expression))
		}
		col = strings.ReplaceAll(col, "``", "`")
		c, ok := ds.column(col)
		if !ok {
			return nil, nil, skip(SkipUnknown, "the widget filters on %s, which isn't a column of %q", col, ds.label)
		}
		v := value{dataType: "DOUBLE"}
		for _, it := range items {
			if strings.HasPrefix(it, "'") {
				v.dataType = "STRING"
				s := it[1 : len(it)-1]
				s = strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(s)
				v.values = append(v.values, s)
				continue
			}
			v.values = append(v.values, it)
		}
		cond, err := condition(c.Name, v)
		if err != nil {
			return nil, nil, skip(SkipCustom, "%v", err)
		}
		where = append(where, cond)
		words = append(words, gen.DashFilter{Column: c.Name, Values: v.values})
	}
	return where, words, nil
}

// widget turns one widget into its questions.
func (p *planner) widget(pg lvPage, w lvWidget, title string) ([]DashQuestion, error) {
	if w.Spec == nil || len(w.Queries) == 0 {
		return nil, skip(SkipNoNumber, "")
	}
	kind := w.Spec.WidgetType
	switch kind {
	case "counter", "bar", "line", "area", "pie", "table":
	default:
		return nil, skip(SkipNoNumber, "a %s widget", kind)
	}
	q := w.Queries[0].Query
	ds, err := p.dataset(pg.Name, q.DatasetName)
	if err != nil {
		return nil, err
	}
	where, words := []string{}, append([]gen.DashFilter(nil), ds.words...)
	for _, key := range []string{"", pg.Name} {
		fs := p.filters[key][q.DatasetName]
		if fs == nil {
			continue
		}
		if fs.err != nil {
			return nil, fs.err
		}
		for _, col := range fs.cols {
			if _, ok := ds.column(col); !ok {
				return nil, skip(SkipUnknown, "a filter uses %s, which isn't a column of %q", col, ds.label)
			}
		}
		where = append(where, fs.where...)
		words = append(words, fs.words...)
	}
	ww, wwords, err := widgetFilters(q, ds)
	if err != nil {
		return nil, err
	}
	where, words = append(where, ww...), append(words, wwords...)

	enc := w.Spec.Encodings
	var out []DashQuestion
	add := func(n number, g *group) {
		dq := DashQuestion{Page: pg.label(), Widget: title, Dataset: ds.label, Unit: n.unit}
		if g == nil {
			dq.Question = gen.DashboardNumber(n.name, n.agg.count(), words)
			dq.SQL = "SELECT " + n.agg.sql() + " AS v\nFROM (\n" + ds.sql + "\n) AS d" + whereSQL(where)
		} else {
			dq.Question = gen.DashboardTop(TopN, g.things, n.name, words)
			dq.SQL = "SELECT " + g.name + " AS name, " + n.agg.sql() + " AS v\nFROM (\n" + ds.sql + "\n) AS d" +
				whereSQL(append([]string{g.name + " IS NOT NULL"}, where...)) +
				fmt.Sprintf("\nGROUP BY 1\nORDER BY v DESC, name\nLIMIT %d", TopN)
			dq.Unit, dq.List = model.UnitList, true
		}
		out = append(out, dq)
	}
	switch kind {
	case "counter":
		if enc.Value == nil {
			return nil, skip(SkipNoNumber, "the counter shows no field")
		}
		n, err := p.number(q, enc.Value, ds, w.Spec.Frame.Title)
		if err != nil {
			return nil, err
		}
		add(n, nil)
	case "bar", "line", "area", "pie":
		val, cat := enc.Y, enc.X
		if kind == "pie" {
			val, cat = enc.Angle, enc.Color
		}
		if val == nil || cat == nil {
			return nil, skip(SkipNoNumber, "the chart has no value and category fields")
		}
		// A horizontal bar chart has its numbers on x.
		if e, ok := q.field(cat.FieldName); ok && len(val.Fields) == 0 {
			if _, isAgg := parseAgg(e); isAgg {
				val, cat = cat, val
			}
		}
		ce, ok := q.field(cat.FieldName)
		if !ok {
			return nil, skip(SkipUnknown, "the field %s isn't in the widget's query", cat.FieldName)
		}
		g, err := parseGroup(ce, displayName(cat), ds)
		if err != nil {
			return nil, err
		}
		vals := val.Fields
		if len(vals) == 0 {
			vals = []lvEncoding{*val}
		}
		var nums []number
		for i := range vals {
			n, err := p.number(q, &vals[i], ds, "")
			if err != nil {
				return nil, err
			}
			nums = append(nums, n)
		}
		for _, n := range nums {
			add(n, &g)
		}
	case "table":
		if q.Disaggregated {
			return nil, skip(SkipNoNumber, "the table lists rows, not totals")
		}
		var nums []number
		var groups []group
		for i := range enc.Columns {
			c := &enc.Columns[i]
			e, ok := q.field(c.FieldName)
			if !ok {
				return nil, skip(SkipUnknown, "the field %s isn't in the widget's query", c.FieldName)
			}
			if _, isAgg := parseAgg(e); isAgg {
				n, err := p.number(q, c, ds, "")
				if err != nil {
					return nil, err
				}
				nums = append(nums, n)
				continue
			}
			g, err := parseGroup(e, displayName(c), ds)
			if err != nil {
				return nil, err
			}
			groups = append(groups, g)
		}
		switch {
		case len(nums) == 0:
			return nil, skip(SkipNoNumber, "the table has no totals")
		case len(groups) > 1:
			return nil, skip(SkipCustom, "the table groups by more than one field")
		}
		for _, n := range nums {
			if len(groups) == 1 {
				add(n, &groups[0])
			} else {
				add(n, nil)
			}
		}
	}
	for _, dq := range out {
		if err := readonly.CheckSelect(dq.SQL); err != nil {
			return nil, skip(SkipGuard, "%v", err)
		}
	}
	return out, nil
}

// displayName is a field's name on the widget, when someone gave it one.
func displayName(e *lvEncoding) string {
	dn := strings.TrimSpace(e.DisplayName)
	if dn == e.FieldName {
		return ""
	}
	return dn
}

func whereSQL(w []string) string {
	if len(w) == 0 {
		return ""
	}
	return "\nWHERE " + strings.Join(w, "\n  AND ")
}

// Evidence says where a dashboard question comes from.
func (q DashQuestion) Evidence(dashboard string) string {
	return fmt.Sprintf("Dashboard %q, page %q, widget %q", dashboard, q.Page, q.Widget)
}
