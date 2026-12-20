// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pbir

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// Options say what's known beyond the report definition.
type Options struct {
	// ReportName goes in each test's evidence.
	ReportName string
	// Now resolves relative date filters, as of the run.
	Now time.Time
	// Level finds the column of a hierarchy level. It's nil when the
	// semantic model's definition wasn't read.
	Level func(table, hierarchy, level string) (string, bool)
	// CalcGroup reports whether a table is a calculation group. It's nil
	// when the semantic model's definition wasn't read.
	CalcGroup func(table string) bool
	// Unit gives a measure's unit from the model, when known.
	Unit func(table, measure string) (model.Unit, bool)
	// ColumnType gives a column's data type from the model (string, int64,
	// double, decimal, dateTime, boolean), or "" when it isn't known.
	ColumnType func(table, column string) string
}

// Most measures and members one visual gives questions for.
const (
	MaxMeasures = 2
	MaxMembers  = 3
)

// Measure is a number a visual shows.
type Measure struct {
	Name string // as the visual names it
	DAX  string
	Unit model.Unit
}

// Plan is what one visual becomes: its numbers, what they're grouped by,
// and the filters that apply to it.
type Plan struct {
	Page     string // page display name
	Visual   string // the visual's name in the definition
	Title    string // its title, or a description when it has none
	Type     string
	Evidence string
	Measures []Measure
	Groups   []Field
	// Args are the filters as CALCULATE arguments.
	Args []string
	// phrases and clauses word the filters for questions.
	phrases []phrase
	clauses []string
	// Notes say which filters apply, in words.
	Notes []string
	// member holds conditions on measures, which pick the visual's rows.
	member []*Cond
	// Trend is set for a KPI: it shows the last point of its trend axis.
	Trend bool
	opt   Options
}

type phrase struct {
	text string
	date bool
}

// Skip is a visual that gives no questions, and why.
type Skip struct {
	Page   string
	Visual string
	Reason string
}

// Kinds of visual.
var (
	numberVisuals = map[string]string{
		"card": "card", "multiRowCard": "multi-row card", "cardVisual": "card", "kpi": "KPI",
		"tableEx": "table", "pivotTable": "matrix",
		"barChart": "stacked bar chart", "clusteredBarChart": "bar chart",
		"columnChart": "stacked column chart", "clusteredColumnChart": "column chart",
		"lineChart": "line chart", "lineClusteredColumnComboChart": "line and column chart",
		"lineStackedColumnComboChart": "line and stacked column chart",
	}
	slicerVisuals = map[string]bool{"slicer": true, "advancedSlicerVisual": true, "listSlicer": true, "textSlicer": true}
	// Visuals that show no numbers from the model.
	quietVisuals = map[string]bool{"textbox": true, "image": true, "shape": true, "basicShape": true, "actionButton": true,
		"pageNavigator": true, "bookmarkNavigator": true, "button": true}
	scriptVisuals  = map[string]bool{"scriptVisual": true, "pythonVisual": true}
	percentOfTotal = map[string]bool{"hundredPercentStackedBarChart": true, "hundredPercentStackedColumnChart": true,
		"hundredPercentStackedAreaChart": true}
	builtIn = map[string]string{"pieChart": "pie chart", "donutChart": "donut chart", "map": "map", "filledMap": "filled map",
		"shapeMap": "shape map", "azureMap": "Azure map", "scatterChart": "scatter chart", "gauge": "gauge",
		"waterfallChart": "waterfall chart", "treemap": "treemap", "funnel": "funnel", "ribbonChart": "ribbon chart",
		"areaChart": "area chart", "stackedAreaChart": "stacked area chart", "decompositionTreeVisual": "decomposition tree",
		"keyDriversVisual": "key influencers visual", "qnaVisual": "Q&A visual", "scorecard": "metrics visual",
		"rdlVisual": "paginated report visual", "aiNarratives": "narrative visual"}
	reCustom = regexp.MustCompile(`[0-9]{8,}$|^PBI_CV_`)
)

// TypeLabel names a visual type in words.
func TypeLabel(t string) string {
	if l, ok := numberVisuals[t]; ok {
		return l
	}
	if l, ok := builtIn[t]; ok {
		return l
	}
	if slicerVisuals[t] {
		return "slicer"
	}
	return t + " visual"
}

// Roles that don't hold the numbers a visual shows.
var otherRoles = map[string]bool{"Tooltips": true, "Goal": true, "Goals": true, "TargetValue": true, "MinValue": true,
	"MaxValue": true, "Target": true}

var roleRank = map[string]int{"Rows": 0, "Category": 1, "Columns": 2, "Series": 3, "Legend": 4, "Values": 5, "Y": 6, "Y2": 7,
	"Data": 8, "Indicator": 9, "TrendLine": 10}

// Build turns every visual that shows a number into a plan, and lists every
// other data visual as skipped with the reason.
func Build(r *Report, opt Options) ([]*Plan, []Skip) {
	var plans []*Plan
	var skips []Skip
	for _, pg := range r.Pages {
		for _, v := range pg.Visuals {
			if v.Group || slicerVisuals[v.Type] || quietVisuals[v.Type] {
				continue
			}
			p, why := plan(r, pg, v, opt)
			if why != "" {
				skips = append(skips, Skip{Page: pg.DisplayName, Visual: describe(v, p), Reason: why})
				continue
			}
			plans = append(plans, p)
		}
	}
	return plans, skips
}

func describe(v *Visual, p *Plan) string {
	if v.Title != "" {
		return v.Title
	}
	if p != nil && p.Title != "" {
		return p.Title
	}
	return "an untitled " + TypeLabel(v.Type)
}

func plan(r *Report, pg *Page, v *Visual, opt Options) (*Plan, string) {
	switch {
	case pg.Type == "Drillthrough":
		return nil, "it's on a drillthrough page, which shows numbers only for the item someone drills through from"
	case pg.Type == "Tooltip":
		return nil, "it's on a tooltip page, which shows numbers only for the data point someone points at"
	case scriptVisuals[v.Type]:
		return nil, "it's an R or Python visual: a script works out what it shows"
	case r.CustomVisuals[v.Type] || reCustom.MatchString(v.Type):
		return nil, "it's a custom visual, so how it works out its numbers isn't known"
	case percentOfTotal[v.Type]:
		return nil, "it shows each value as a percent of its total, which the visual works out itself"
	}
	label, ok := numberVisuals[v.Type]
	if !ok {
		if _, known := builtIn[v.Type]; known {
			return nil, "Countermark doesn't turn " + TypeLabel(v.Type) + "s into questions yet"
		}
		return nil, "its type, " + v.Type + ", isn't one Countermark knows, so it may be a custom visual"
	}
	if v.Hidden {
		return nil, "it's hidden on the page"
	}
	if v.FieldParameters {
		return nil, "it uses a field parameter, so the fields it shows change when someone picks another"
	}
	p := &Plan{Page: pg.DisplayName, Visual: v.Name, Type: v.Type, opt: opt}
	roles := append([]Role(nil), v.Roles...)
	sort.SliceStable(roles, func(i, j int) bool { return rank(roles[i].Name) < rank(roles[j].Name) })
	seen := map[string]bool{}
	var trend []Field
	for _, role := range roles {
		if otherRoles[role.Name] {
			continue
		}
		for _, pr := range role.Fields {
			if !pr.Active || pr.Hidden {
				continue
			}
			f, why := field(pr.Field, nil)
			if why == "" {
				f, why = resolve(f, opt)
			}
			if why != "" {
				return nil, why
			}
			if f.Measure && r.ReportMeasures[strings.ToLower(f.Table+"|"+f.Column)] {
				return nil, "it uses " + f.Column + ", a measure defined in the report itself, not in the semantic model"
			}
			if why := calcGroup(f, opt); why != "" {
				return nil, why
			}
			if f.IsValue() {
				d := valueDAX(f)
				if seen[d] {
					continue
				}
				seen[d] = true
				p.Measures = append(p.Measures, Measure{Name: valueName(f, pr.Display), DAX: d, Unit: unitOf(f, opt)})
				continue
			}
			if seen[f.Ref()] {
				continue
			}
			seen[f.Ref()] = true
			if role.Name == "TrendLine" && v.Type == "kpi" {
				trend = append(trend, f)
				continue
			}
			p.Groups = append(p.Groups, f)
		}
	}
	if len(p.Measures) == 0 {
		return nil, "it shows no measure or summarized number"
	}
	switch v.Type {
	case "card":
		if len(p.Groups) > 0 {
			return nil, "it shows a column's value rather than a number"
		}
	case "kpi":
		if len(p.Groups) > 0 || len(trend) > 1 {
			return nil, "its fields aren't the ones a KPI uses"
		}
		if len(trend) == 1 {
			p.Groups, p.Trend = trend, true
			p.Measures = p.Measures[:1]
		}
	}
	if len(p.Measures) > MaxMeasures {
		p.Measures = p.Measures[:MaxMeasures]
	}
	p.Title = v.Title
	if p.Title == "" {
		p.Title = "an untitled " + label + " of " + p.subject()
	}
	report := opt.ReportName
	if report == "" {
		report = "(no name)"
	}
	p.Evidence = fmt.Sprintf("Report %s, page %s, visual %s", report, pg.DisplayName, p.Title)
	if v.Title != "" {
		p.Evidence += " (" + label + ")"
	}
	grouped := len(p.Groups) > 0
	for _, f := range r.Filters {
		if why := p.apply(f, "report filter", grouped); why != "" {
			return nil, why
		}
	}
	for _, f := range pg.Filters {
		if why := p.apply(f, "page filter", grouped); why != "" {
			return nil, why
		}
	}
	for _, s := range pg.Visuals {
		if !slicerVisuals[s.Type] || s.Selection == nil || !pg.Applies(s.Name, v.Name) {
			continue
		}
		name := "slicer"
		if s.Title != "" {
			name = "slicer " + s.Title
		}
		if why := p.apply(Filter{Name: s.Name, Type: "Categorical", Def: s.Selection}, name, grouped); why != "" {
			return nil, why
		}
	}
	for _, f := range v.Filters {
		if why := p.apply(f, "visual filter", grouped); why != "" {
			return nil, why
		}
	}
	return p, ""
}

func rank(role string) int {
	if r, ok := roleRank[role]; ok {
		return r
	}
	return 20
}

// subject describes a visual by its fields: "Net Sales by City".
func (p *Plan) subject() string {
	var ms, gs []string
	for _, m := range p.Measures {
		ms = append(ms, m.Name)
	}
	for _, g := range p.Groups {
		gs = append(gs, g.Column)
	}
	s := joinWith(ms, "and")
	if len(gs) > 0 {
		s += " by " + joinWith(gs, "and")
	}
	return s
}

func valueName(f Field, display string) string {
	if display != "" {
		return display
	}
	if f.Measure {
		return f.Column
	}
	return aggNames[f.Agg] + " of " + f.Column
}

func unitOf(f Field, opt Options) model.Unit {
	if f.Agg == 2 || f.Agg == 5 {
		return model.UnitCount
	}
	if !f.Measure {
		return model.UnitNumber
	}
	if opt.Unit != nil {
		if u, ok := opt.Unit(f.Table, f.Column); ok {
			return u
		}
	}
	return unitFromName(f.Column)
}

// unitFromName guesses a unit from a measure's name, as the model source
// does when there's no format string.
func unitFromName(name string) model.Unit {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, "%") || strings.Contains(n, " rate") || strings.Contains(n, "pct") || strings.Contains(n, "percent"):
		return model.UnitPercent
	case strings.HasPrefix(n, "#") || strings.HasPrefix(n, "number of") || strings.HasPrefix(n, "count") ||
		strings.HasSuffix(n, "count") || strings.HasSuffix(n, " sold"):
		return model.UnitCount
	}
	return model.UnitNumber
}

// resolve matches a hierarchy level to its column.
func resolve(f Field, opt Options) (Field, string) {
	if f.Level == "" {
		return f, ""
	}
	if opt.Level == nil {
		return Field{}, fmt.Sprintf("it uses the hierarchy level %s of %s, and which column that is isn't known without reading the semantic model's definition", f.Level, f.Hierarchy)
	}
	col, ok := opt.Level(f.Table, f.Hierarchy, f.Level)
	if !ok {
		return Field{}, fmt.Sprintf("it uses the hierarchy level %s of %s, which isn't in the semantic model's definition", f.Level, f.Hierarchy)
	}
	f.Column, f.Hierarchy, f.Level = col, "", ""
	return f, ""
}

func calcGroup(f Field, opt Options) string {
	if opt.CalcGroup != nil && !f.IsValue() && opt.CalcGroup(f.Table) {
		return "it uses " + f.Table + ", a calculation group, which changes what each measure means"
	}
	return ""
}

func resolveCond(c *Cond, opt Options) string {
	if c == nil {
		return ""
	}
	for i := range c.Fields {
		f, why := resolve(c.Fields[i], opt)
		if why != "" {
			return why
		}
		if why := calcGroup(f, opt); why != "" {
			return why
		}
		c.Fields[i] = f
	}
	if why := resolveCond(c.L, opt); why != "" {
		return why
	}
	return resolveCond(c.R, opt)
}

// Filter types the conditions of which are read as they are.
var plainTypes = map[string]bool{"Categorical": true, "Advanced": true, "Include": true, "Exclude": true, "Tuple": true,
	"Range": true, "Passthrough": true, "RelativeDate": true, "": true}

// apply adds one filter. The reason is set when it can't be rebuilt.
func (p *Plan) apply(f Filter, level string, grouped bool) string {
	switch {
	case f.Type == "TopN" || f.Type == "VisualTopN":
		return "a " + level + " keeps only the top or bottom items, and which items that is depends on how Power BI orders it against the other filters, so Countermark doesn't rebuild it"
	case f.Type == "RelativeTime":
		return "a " + level + " is a relative time filter in hours or minutes, whose answer changes during the day"
	case !plainTypes[f.Type]:
		return "a " + level + " is of type " + f.Type + ", which Countermark doesn't rebuild"
	}
	if f.Def == nil || len(f.Def.Where) == 0 {
		return "" // nothing selected: the filter keeps everything
	}
	alias := map[string]string{}
	for _, s := range f.Def.From {
		if s.Type != 0 || s.Expression != nil {
			return "a " + level + " uses a query inside the filter, which Countermark doesn't rebuild exactly"
		}
		alias[s.Name] = s.Entity
	}
	for _, w := range f.Def.Where {
		c, why := toCond(w.Condition, alias, p.opt.Now)
		if why == "" {
			why = resolveCond(c, p.opt)
		}
		if why != "" {
			return "a " + level + " can't be rebuilt: " + why
		}
		values, cols := 0, 0
		for _, x := range c.fields() {
			if x.IsValue() {
				values++
			} else {
				cols++
			}
		}
		if values > 0 {
			switch {
			case cols > 0:
				return "a " + level + " mixes a measure and a column in one condition"
			case !grouped:
				return "a " + level + " is on a measure, which picks a visual's rows, and this visual has no rows"
			}
			text, wh, why := condWords(c)
			if why == "" {
				p.Notes = append(p.Notes, level+": "+strings.TrimPrefix(asClause(text, wh), "where "))
			}
			p.member = append(p.member, c)
			continue
		}
		arg, why := filterArg(c)
		if why != "" {
			return "a " + level + " can't be rebuilt: " + why
		}
		text, wh, why := condWords(c)
		if why != "" {
			return "a " + level + " can't be put in a question: " + why
		}
		p.Args = append(p.Args, arg)
		if wh {
			p.clauses = append(p.clauses, strings.TrimPrefix(text, "where "))
		} else {
			p.phrases = append(p.phrases, phrase{text: text, date: c.Relative || isDateField(c.fields())})
		}
		p.Notes = append(p.Notes, level+": "+strings.TrimPrefix(asClause(text, wh), "where "))
	}
	return ""
}

func isDateField(fs []Field) bool {
	for _, f := range fs {
		c := strings.ToLower(f.Column + " " + f.Table)
		for _, w := range []string{"year", "quarter", "month", "date", "period", "calendar"} {
			if strings.Contains(c, w) {
				return true
			}
		}
	}
	return false
}

// MembersQuery is the DAX that lists the rows a grouped visual shows, the
// ones with the highest value of its first number first. It's empty for a
// visual with no rows.
func (p *Plan) MembersQuery() string {
	if len(p.Groups) == 0 {
		return ""
	}
	var cols []string
	for _, g := range p.Groups {
		cols = append(cols, colDAX(g))
	}
	parts := append([]string(nil), cols...)
	parts = append(parts, `"@v"`, p.Measures[0].DAX)
	extra := map[string]string{}
	var order []string
	for _, c := range p.member {
		for _, f := range c.fields() {
			d := valueDAX(f)
			if _, ok := extra[d]; ok {
				continue
			}
			name := "[@f" + strconv.Itoa(len(order)) + "]"
			extra[d] = name
			order = append(order, d)
			parts = append(parts, `"`+strings.Trim(name, "[]")+`"`, d)
		}
	}
	table := "SUMMARIZECOLUMNS(" + strings.Join(parts, ", ") + ")"
	if len(p.Args) > 0 {
		table = "CALCULATETABLE(\n      " + table + ",\n      " + strings.Join(p.Args, ",\n      ") + ")"
	}
	keep := "NOT ISBLANK([@v])"
	for _, c := range p.member {
		keep += " && " + boolDAX(c, func(f Field) string { return extra[valueDAX(f)] })
	}
	table = "FILTER(\n    " + table + ",\n    " + keep + ")"
	var by, orderBy []string
	n := MaxMembers
	if p.Trend {
		n = 1
		by, orderBy = []string{cols[0] + ", DESC"}, []string{cols[0] + " DESC"}
	} else {
		by, orderBy = []string{"[@v], DESC"}, []string{"[@v] DESC"}
		for _, c := range cols {
			by, orderBy = append(by, c+", ASC"), append(orderBy, c+" ASC")
		}
	}
	return fmt.Sprintf("EVALUATE\nTOPN(%d,\n  %s,\n  %s)\nORDER BY %s", n, table, strings.Join(by, ", "), strings.Join(orderBy, ", "))
}

// Question is one question from a visual, with the DAX for its right answer.
type Question struct {
	Phrasings []string
	DAX       string
	Unit      model.Unit
	Measure   string
	Evidence  string
	Notes     string
}

var reISODate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}`)

// memberLit reads one cell of the members query as a literal of the
// column's type.
func (p *Plan) memberLit(g Field, v model.Value) Lit {
	typ := ""
	if p.opt.ColumnType != nil {
		typ = p.opt.ColumnType(g.Table, g.Column)
	}
	switch {
	case v.Num != nil:
		if *v.Num == float64(int64(*v.Num)) && typ != "double" && typ != "decimal" {
			return Lit{Kind: LitInt, Num: *v.Num}
		}
		return Lit{Kind: LitNum, Num: *v.Num}
	case v.Text == "":
		return Lit{Kind: LitNull}
	case typ == "boolean" && (v.Text == "true" || v.Text == "false"):
		return Lit{Kind: LitBool, Bool: v.Text == "true"}
	case (typ == "dateTime" || typ == "") && reISODate.MatchString(v.Text):
		for _, l := range []string{"2006-01-02T15:04:05", time.RFC3339, "2006-01-02T15:04:05.000"} {
			if t, err := time.Parse(l, v.Text); err == nil {
				return Lit{Kind: LitDate, Time: t.UTC()}
			}
		}
	}
	return Lit{Kind: LitText, Text: v.Text}
}

// Questions writes the visual's questions. rows is what MembersQuery
// returned, for a visual with rows; nil otherwise. The reason is set when a
// visual with rows gives no questions.
func (p *Plan) Questions(rows [][]model.Value) ([]Question, string) {
	notes := "No filters apply."
	if len(p.Notes) > 0 {
		notes = "Filters: " + strings.Join(p.Notes, "; ") + "."
	}
	if len(p.Groups) == 0 {
		var out []Question
		for _, m := range p.Measures {
			out = append(out, p.question(m, nil, nil, notes))
		}
		return out, ""
	}
	var out []Question
	used := 0
	for _, row := range rows {
		if used == MaxMembers || (p.Trend && used == 1) {
			break
		}
		if len(row) < len(p.Groups) {
			continue
		}
		var args []string
		var phr []phrase
		ok := true
		for i, g := range p.Groups {
			l := p.memberLit(g, row[i])
			if l.Kind == LitNull {
				ok = false
				break
			}
			if p.Trend && l.Kind == LitText {
				return nil, "its trend axis holds text, so its last point depends on a sort order that isn't in the report definition"
			}
			args = append(args, "TREATAS({"+litDAX(l)+"}, "+colDAX(g)+")")
			text := gen.FilterWords(dimOf(g), litText(l))
			if l.Kind == LitDate {
				text = "on " + litText(l)
			}
			phr = append(phr, phrase{text: text, date: l.Kind == LitDate || isDateField([]Field{g})})
		}
		if !ok {
			continue
		}
		used++
		for _, m := range p.Measures {
			out = append(out, p.question(m, args, phr, notes))
		}
	}
	if len(out) == 0 {
		return nil, "its rows have no values with the filters it has, so there's nothing to ask"
	}
	return out, ""
}

func (p *Plan) question(m Measure, member []string, memberPhrases []phrase, notes string) Question {
	all := append(append([]phrase(nil), memberPhrases...), p.phrases...)
	var words []string
	for _, date := range []bool{false, true} {
		for _, ph := range all {
			if ph.date == date {
				words = append(words, ph.text)
			}
		}
	}
	words = dropImpliedYears(words)
	if len(p.clauses) > 0 {
		words = append(words, "where "+strings.Join(p.clauses, " and "))
	}
	args := append(append([]string(nil), p.Args...), member...)
	return Question{
		Phrasings: gen.MeasureQuestion(model.Measure{Name: m.Name, Unit: m.Unit}, words),
		DAX:       scalarQuery(m.DAX, args),
		Unit:      m.Unit,
		Measure:   m.Name,
		Evidence:  p.Evidence,
		Notes:     notes,
	}
}
