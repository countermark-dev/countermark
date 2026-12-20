// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// A semantic model definition in TMDL (the default format of getDefinition)
// has definition/model.tmdl, definition/relationships.tmdl and one
// definition/tables/<name>.tmdl per table. Each object starts with a keyword
// and a name ("table Sales", "measure 'Sales Amount' = SUM(...)") and its
// properties are indented one level below it, as "key: value" or a bare flag
// ("isHidden"). An expression either follows "=" on the same line, or sits two
// levels below the object, or is fenced with ```.

// TMDLModel is what Countermark reads from a model definition.
type TMDLModel struct {
	Tables        []TMDLTable
	Relationships []TMDLRelationship
}

// TMDLTable is one table.
type TMDLTable struct {
	Name         string
	DataCategory string // "Time" marks a date table
	Hidden       bool
	Description  string
	Columns      []TMDLColumn
	Measures     []TMDLMeasure
	// CalcGroup is set for a calculation group table.
	CalcGroup   bool
	Hierarchies []TMDLHierarchy
}

// TMDLHierarchy is a hierarchy and its levels, top first.
type TMDLHierarchy struct {
	Name   string
	Levels []TMDLLevel
}

// TMDLLevel is one hierarchy level and the column it shows.
type TMDLLevel struct {
	Name   string
	Column string
}

// TMDLColumn is one column.
type TMDLColumn struct {
	Name         string
	DataType     string // string, int64, double, decimal, dateTime, boolean
	Expression   string // set for calculated columns
	Hidden       bool
	IsKey        bool
	FormatString string
	SummarizeBy  string
	DataCategory string
	SortByColumn string
}

// TMDLMeasure is one measure.
type TMDLMeasure struct {
	Name          string
	Expression    string
	FormatString  string
	Hidden        bool
	Description   string
	DisplayFolder string
}

// TMDLRelationship links two columns.
type TMDLRelationship struct {
	FromTable, FromColumn string
	ToTable, ToColumn     string
	Active                bool
}

// ParseTMDL reads the parts of a semantic model definition.
func ParseTMDL(parts []Part) (*TMDLModel, error) {
	m := &TMDLModel{}
	sort.Slice(parts, func(i, j int) bool { return parts[i].Path < parts[j].Path })
	found := false
	for _, p := range parts {
		lp := strings.ToLower(p.Path)
		if !strings.HasSuffix(lp, ".tmdl") {
			continue
		}
		found = true
		text, err := p.Text()
		if err != nil {
			return nil, err
		}
		switch {
		case strings.Contains(lp, "/tables/"):
			t, err := parseTable(text)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path.Base(p.Path), err)
			}
			if t != nil {
				m.Tables = append(m.Tables, *t)
			}
		case strings.HasSuffix(lp, "relationships.tmdl"):
			m.Relationships = append(m.Relationships, parseRelationships(text)...)
		}
	}
	if !found {
		return nil, fmt.Errorf("the definition has no TMDL files")
	}
	return m, nil
}

type tline struct {
	indent int
	text   string
}

func splitLines(text string) []tline {
	var out []tline
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		ind, i := 0, 0
		spaces := 0
		for i < len(raw) {
			switch raw[i] {
			case '\t':
				ind++
				spaces = 0
			case ' ':
				spaces++
				if spaces == 4 {
					ind++
					spaces = 0
				}
			default:
				goto done
			}
			i++
		}
	done:
		out = append(out, tline{ind, strings.TrimRight(raw[i:], " \t")})
	}
	return out
}

// name reads a TMDL name: 'Quoted Name' (with ” for a quote) or a bare word.
// It returns the name and what follows it.
func name(s string) (string, string) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "'") {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				return b.String(), strings.TrimSpace(s[i+1:])
			}
			b.WriteByte(s[i])
		}
		return b.String(), ""
	}
	end := strings.IndexAny(s, " =:\t")
	if end < 0 {
		return s, ""
	}
	return s[:end], strings.TrimSpace(s[end:])
}

// object is one parsed object: keyword, name, expression and properties.
type object struct {
	keyword string
	name    string
	expr    string
	props   map[string]string
	flags   map[string]bool
	desc    string
	indent  int
}

var keywords = map[string]bool{"table": true, "column": true, "measure": true, "partition": true, "hierarchy": true,
	"level": true, "relationship": true, "annotation": true, "extendedProperty": true, "calculationGroup": true,
	"calculationItem": true, "variation": true, "changedProperty": true, "role": true, "perspective": true,
	"model": true, "database": true, "culture": true, "expression": true, "dataSource": true, "ref": true,
	"tablePermission": true, "columnPermission": true, "linguisticMetadata": true, "formatStringDefinition": true,
	"detailRowsDefinition": true, "calendar": true, "timeUnitColumnAssociation": true}

// parseObjects reads objects at every depth in document order.
func parseObjects(text string) []object {
	lines := splitLines(text)
	var out []object
	var desc []string
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if l.text == "" {
			continue
		}
		if strings.HasPrefix(l.text, "///") {
			desc = append(desc, strings.TrimSpace(strings.TrimPrefix(l.text, "///")))
			continue
		}
		kw, rest, _ := strings.Cut(l.text, " ")
		if !keywords[kw] {
			desc = nil
			continue
		}
		o := object{keyword: kw, indent: l.indent, props: map[string]string{}, flags: map[string]bool{}, desc: strings.Join(desc, " ")}
		desc = nil
		var after string
		o.name, after = name(rest)
		if strings.HasPrefix(after, "=") {
			expr := strings.TrimSpace(strings.TrimPrefix(after, "="))
			switch {
			case strings.HasPrefix(expr, "```"):
				var b []string
				if s := strings.TrimSpace(strings.TrimPrefix(expr, "```")); s != "" {
					b = append(b, s)
				}
				for i+1 < len(lines) {
					i++
					t := strings.TrimSpace(lines[i].text)
					if strings.HasPrefix(t, "```") {
						break
					}
					b = append(b, t)
				}
				o.expr = strings.Join(b, "\n")
			case expr == "":
				var b []string
				for i+1 < len(lines) && (lines[i+1].text == "" || lines[i+1].indent >= l.indent+2) {
					i++
					if lines[i].text != "" {
						b = append(b, strings.TrimSpace(lines[i].text))
					}
				}
				o.expr = strings.Join(b, "\n")
			default:
				o.expr = expr
			}
		}
		// Properties: lines one level deeper that aren't objects.
		for i+1 < len(lines) {
			n := lines[i+1]
			if n.text == "" {
				i++
				continue
			}
			if n.indent != l.indent+1 {
				break
			}
			k, _, _ := strings.Cut(n.text, " ")
			if keywords[k] || strings.HasPrefix(n.text, "///") {
				break
			}
			i++
			key, val, ok := strings.Cut(n.text, ":")
			if ok && !strings.ContainsAny(key, " '\"=") {
				o.props[strings.TrimSpace(key)] = strings.TrimSpace(val)
			} else if key, val, ok := strings.Cut(n.text, "="); ok && !strings.ContainsAny(strings.TrimSpace(key), " '") {
				// A property holding an expression, like "source =" in a partition: skip its block.
				o.props[strings.TrimSpace(key)] = strings.TrimSpace(val)
				for i+1 < len(lines) && (lines[i+1].text == "" || lines[i+1].indent > l.indent+1) {
					i++
				}
			} else {
				o.flags[strings.TrimSpace(n.text)] = true
			}
		}
		out = append(out, o)
	}
	return out
}

func parseTable(text string) (*TMDLTable, error) {
	objs := parseObjects(text)
	var t *TMDLTable
	for _, o := range objs {
		switch o.keyword {
		case "table":
			if t != nil {
				return nil, fmt.Errorf("more than one table in a file")
			}
			t = &TMDLTable{Name: o.name, DataCategory: o.props["dataCategory"], Hidden: o.flags["isHidden"] || o.props["isHidden"] == "true", Description: o.desc}
		case "column":
			if t == nil || o.indent != 1 {
				continue
			}
			t.Columns = append(t.Columns, TMDLColumn{Name: o.name, DataType: o.props["dataType"], Expression: o.expr,
				Hidden: o.flags["isHidden"] || o.props["isHidden"] == "true", IsKey: o.flags["isKey"] || o.props["isKey"] == "true",
				FormatString: unquote(o.props["formatString"]), SummarizeBy: o.props["summarizeBy"], DataCategory: o.props["dataCategory"],
				SortByColumn: o.props["sortByColumn"]})
		case "calculationGroup":
			if t != nil {
				t.CalcGroup = true
			}
		case "hierarchy":
			if t != nil && o.indent == 1 {
				t.Hierarchies = append(t.Hierarchies, TMDLHierarchy{Name: o.name})
			}
		case "level":
			if t != nil && o.indent == 2 && len(t.Hierarchies) > 0 {
				h := &t.Hierarchies[len(t.Hierarchies)-1]
				col, _ := name(o.props["column"])
				h.Levels = append(h.Levels, TMDLLevel{Name: o.name, Column: col})
			}
		case "measure":
			if t == nil || o.indent != 1 {
				continue
			}
			t.Measures = append(t.Measures, TMDLMeasure{Name: o.name, Expression: o.expr, FormatString: unquote(o.props["formatString"]),
				Hidden: o.flags["isHidden"] || o.props["isHidden"] == "true", Description: o.desc, DisplayFolder: o.props["displayFolder"]})
		}
	}
	return t, nil
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return s
}

func parseRelationships(text string) []TMDLRelationship {
	var out []TMDLRelationship
	for _, o := range parseObjects(text) {
		if o.keyword != "relationship" {
			continue
		}
		ft, fc := splitColumnRef(o.props["fromColumn"])
		tt, tc := splitColumnRef(o.props["toColumn"])
		if ft == "" || tt == "" {
			continue
		}
		out = append(out, TMDLRelationship{FromTable: ft, FromColumn: fc, ToTable: tt, ToColumn: tc, Active: o.props["isActive"] != "false"})
	}
	return out
}

// splitColumnRef reads Table.Column, either part possibly quoted.
func splitColumnRef(s string) (string, string) {
	t, rest := name(strings.TrimSpace(s))
	if strings.HasPrefix(strings.TrimSpace(s), "'") {
		rest = strings.TrimPrefix(rest, ".")
	} else if i := strings.Index(s, "."); i >= 0 {
		t, rest = s[:i], s[i+1:]
	}
	c, _ := name(rest)
	return t, c
}

// Catalog turns the model into what gen writes questions from. fiscalStart
// overrides the fiscal start month when it isn't in an expression (0 to detect).
func (m *TMDLModel) Catalog(modelName string, fiscalStart int) *model.Catalog {
	cat := &model.Catalog{Name: modelName}
	byName := map[string]*TMDLTable{}
	for i := range m.Tables {
		byName[strings.ToLower(m.Tables[i].Name)] = &m.Tables[i]
	}
	cal := m.calendar(fiscalStart)
	cat.Calendar = cal
	dimTables := map[string]bool{}
	for _, r := range m.Relationships {
		if r.Active {
			dimTables[strings.ToLower(r.ToTable)] = true
		}
	}
	for _, t := range m.Tables {
		for _, ms := range t.Measures {
			if ms.Hidden {
				continue
			}
			cat.Measures = append(cat.Measures, model.Measure{Name: ms.Name, Table: t.Name, Expression: ms.Expression,
				Unit: MeasureUnit(ms), Description: ms.Description})
		}
	}
	for _, t := range m.Tables {
		if t.Hidden || (cal != nil && strings.EqualFold(t.Name, cal.Table)) || !dimTables[strings.ToLower(t.Name)] {
			continue
		}
		for _, c := range t.Columns {
			if c.Hidden || c.IsKey || !strings.EqualFold(c.DataType, "string") || looksLikeKey(c.Name) {
				continue
			}
			d := model.Dimension{Table: t.Name, Column: c.Name}
			if g := strings.ToLower(c.Name); g == "name" || g == "description" {
				d.Noun = strings.ToLower(t.Name)
			}
			cat.Dimensions = append(cat.Dimensions, d)
		}
	}
	return cat
}

// TextColumns lists Table[Column] refs that hold text.
func (m *TMDLModel) TextColumns() map[string]bool {
	out := map[string]bool{}
	for _, t := range m.Tables {
		for _, c := range t.Columns {
			if strings.EqualFold(c.DataType, "string") {
				out[t.Name+"["+c.Name+"]"] = true
			}
		}
	}
	return out
}

// FactDateColumn is the column whose dates bound the data: the "from" side
// of the active relationship to the date table, or the date column itself.
func (m *TMDLModel) FactDateColumn(cal *model.Calendar) string {
	if cal == nil {
		return ""
	}
	for _, r := range m.Relationships {
		if r.Active && strings.EqualFold(r.ToTable, cal.Table) && strings.EqualFold(r.ToColumn, cal.DateColumn) {
			return r.FromTable + "[" + r.FromColumn + "]"
		}
	}
	return cal.Table + "[" + cal.DateColumn + "]"
}

func looksLikeKey(n string) bool {
	l := strings.ToLower(n)
	return strings.HasSuffix(l, "key") || strings.HasSuffix(l, " id") || strings.HasSuffix(l, "_id") || l == "id" ||
		(strings.HasSuffix(n, "ID") && len(n) > 2)
}

// calendar finds the date table: one marked as a date table (dataCategory
// Time), or else the table that the most relationships point at through a
// dateTime column.
func (m *TMDLModel) calendar(fiscalStart int) *model.Calendar {
	var t *TMDLTable
	for i := range m.Tables {
		if strings.EqualFold(m.Tables[i].DataCategory, "Time") {
			t = &m.Tables[i]
			break
		}
	}
	if t == nil {
		count := map[string]int{}
		for _, r := range m.Relationships {
			if !r.Active {
				continue
			}
			for i := range m.Tables {
				tt := &m.Tables[i]
				if !strings.EqualFold(tt.Name, r.ToTable) {
					continue
				}
				for _, c := range tt.Columns {
					if strings.EqualFold(c.Name, r.ToColumn) && strings.EqualFold(c.DataType, "dateTime") {
						count[tt.Name]++
					}
				}
			}
		}
		best := 0
		for i := range m.Tables {
			if n := count[m.Tables[i].Name]; n > best {
				best, t = n, &m.Tables[i]
			}
		}
	}
	if t == nil {
		return nil
	}
	cal := &model.Calendar{Table: t.Name}
	for _, c := range t.Columns {
		if strings.EqualFold(c.DataType, "dateTime") && (c.IsKey || cal.DateColumn == "") {
			cal.DateColumn = c.Name
		}
	}
	if cal.DateColumn == "" {
		return nil
	}
	var fyCol *TMDLColumn
	for i := range t.Columns {
		c := &t.Columns[i]
		n := strings.ToLower(strings.NewReplacer("_", " ", "-", " ").Replace(c.Name))
		fiscal := strings.Contains(n, "fiscal") || strings.HasPrefix(n, "fy") || strings.HasPrefix(n, "fq") || strings.HasPrefix(n, "fin ")
		switch {
		case fiscal && (strings.Contains(n, "quarter") || strings.Contains(n, "qtr") || strings.HasPrefix(n, "fq")) && !strings.Contains(n, "year"):
			cal.FiscalQtr = c.Name
		case fiscal && (strings.Contains(n, "year") || n == "fy") && !strings.Contains(n, "quarter") && !strings.Contains(n, "month"):
			if cal.FiscalYear == "" {
				cal.FiscalYear, fyCol = c.Name, c
			}
		case fiscal:
		case n == "year" || n == "calendar year" || n == "cal year":
			cal.Year = c.Name
		case n == "quarter" || n == "calendar quarter" || n == "qtr":
			cal.Quarter = c.Name
		case n == "month" || n == "year month" || n == "yearmonth" || n == "month year" || n == "calendar month":
			if cal.Month == "" || strings.Contains(n, "year") {
				cal.Month = c.Name
			}
		}
	}
	if cal.FiscalYear != "" {
		start, byStart := FiscalStart(fyCol.Expression)
		if fiscalStart > 0 {
			start = fiscalStart
		}
		cal.FiscalStart, cal.FiscalNamedByStart = start, byStart
	}
	if cal.FiscalStart == 0 {
		cal.FiscalYear, cal.FiscalQtr = "", ""
	}
	return cal
}

var (
	monthCmp = regexp.MustCompile(`(?i)MONTH\s*\([^()]*\)\s*(>=|>)\s*(\d{1,2})`)
	edate    = regexp.MustCompile(`(?i)YEAR\s*\(\s*EDATE\s*\([^,]*,\s*(-?\d{1,2})\s*\)\s*\)`)
	// YEAR(x) + 1 after a month test names the year by its end.
	plusOne = regexp.MustCompile(`(?i)YEAR\s*\([^()]*\)\s*\+\s*1`)
)

// FiscalStart reads the fiscal start month from a fiscal year column's DAX.
// It understands the two common forms:
//
//	IF(MONTH([Date]) >= 4, YEAR([Date]) + 1, YEAR([Date]))   starts in April, named by end
//	YEAR(EDATE([Date], 9))                                   starts in April, named by end
//
// It returns 0 when it can't tell.
func FiscalStart(expr string) (start int, namedByStart bool) {
	if m := monthCmp.FindStringSubmatch(expr); m != nil {
		n, _ := strconv.Atoi(m[2])
		if m[1] == ">" {
			n++
		}
		if n < 2 || n > 12 {
			return 0, false
		}
		return n, !plusOne.MatchString(expr)
	}
	if m := edate.FindStringSubmatch(expr); m != nil {
		n, _ := strconv.Atoi(m[1])
		switch {
		case n > 0 && n < 12:
			return 13 - n, false
		case n < 0 && n > -12:
			return 1 - n, true
		}
	}
	return 0, false
}

// MeasureUnit guesses a measure's unit from its format string, expression and name.
func MeasureUnit(m TMDLMeasure) model.Unit {
	f := m.FormatString
	switch {
	case strings.Contains(f, "%"):
		return model.UnitPercent
	case strings.ContainsAny(f, "$€£¥") || strings.Contains(f, `\$`) || strings.Contains(strings.ToLower(f), "currency"):
		return model.UnitCurrency
	}
	e := strings.ToUpper(strings.TrimSpace(m.Expression))
	for _, p := range []string{"COUNT(", "COUNTROWS(", "DISTINCTCOUNT(", "COUNTA(", "COUNTX(", "DISTINCTCOUNTNOBLANK("} {
		if strings.HasPrefix(e, p) {
			return model.UnitCount
		}
	}
	n := strings.ToLower(m.Name)
	switch {
	case strings.HasSuffix(n, "%") || strings.Contains(n, " rate") || strings.Contains(n, "margin %") || strings.Contains(n, "pct"):
		return model.UnitPercent
	case strings.HasPrefix(n, "#") || strings.HasPrefix(n, "number of") || strings.HasPrefix(n, "count") ||
		strings.HasSuffix(n, "count") || strings.HasSuffix(n, " sold") || n == "orders" || n == "customers":
		return model.UnitCount
	}
	return model.UnitNumber
}
