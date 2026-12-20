// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pbir

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Expr is a semantic query expression, as report definitions write fields,
// filter conditions and values. Only the kinds Countermark can rebuild in
// DAX are read; Other names the first kind it can't.
type Expr struct {
	SourceRef *struct {
		Source string `json:"Source"`
		Entity string `json:"Entity"`
	} `json:"SourceRef"`
	Column      *propExpr `json:"Column"`
	Measure     *propExpr `json:"Measure"`
	Aggregation *struct {
		Expression Expr `json:"Expression"`
		Function   int  `json:"Function"`
	} `json:"Aggregation"`
	HierarchyLevel *struct {
		Expression Expr   `json:"Expression"`
		Level      string `json:"Level"`
	} `json:"HierarchyLevel"`
	Hierarchy *struct {
		Expression Expr   `json:"Expression"`
		Hierarchy  string `json:"Hierarchy"`
	} `json:"Hierarchy"`
	PropertyVariationSource *struct {
		Expression Expr   `json:"Expression"`
		Name       string `json:"Name"`
		Property   string `json:"Property"`
	} `json:"PropertyVariationSource"`
	And *binary `json:"And"`
	Or  *binary `json:"Or"`
	Not *struct {
		Expression Expr `json:"Expression"`
	} `json:"Not"`
	In *struct {
		Expressions []Expr   `json:"Expressions"`
		Values      [][]Expr `json:"Values"`
		Table       *Expr    `json:"Table"`
	} `json:"In"`
	Comparison *struct {
		ComparisonKind int  `json:"ComparisonKind"`
		Left           Expr `json:"Left"`
		Right          Expr `json:"Right"`
	} `json:"Comparison"`
	Between *struct {
		Expression Expr `json:"Expression"`
		LowerBound Expr `json:"LowerBound"`
		UpperBound Expr `json:"UpperBound"`
	} `json:"Between"`
	Contains   *binary `json:"Contains"`
	StartsWith *binary `json:"StartsWith"`
	Literal    *struct {
		Value string `json:"Value"`
	} `json:"Literal"`
	DateSpan *struct {
		Expression Expr `json:"Expression"`
		TimeUnit   int  `json:"TimeUnit"`
	} `json:"DateSpan"`
	DateAdd *struct {
		Expression Expr    `json:"Expression"`
		Amount     float64 `json:"Amount"`
		TimeUnit   int     `json:"TimeUnit"`
	} `json:"DateAdd"`
	Now *struct{} `json:"Now"`
	// Other is the first expression kind that isn't read, like
	// NativeVisualCalculation or Arithmetic.
	Other string `json:"-"`
}

type propExpr struct {
	Expression Expr   `json:"Expression"`
	Property   string `json:"Property"`
}

type binary struct {
	Left  Expr `json:"Left"`
	Right Expr `json:"Right"`
}

var readKinds = map[string]bool{"SourceRef": true, "Column": true, "Measure": true, "Aggregation": true, "HierarchyLevel": true,
	"Hierarchy": true, "PropertyVariationSource": true, "And": true, "Or": true, "Not": true, "In": true, "Comparison": true,
	"Between": true, "Contains": true, "StartsWith": true, "Literal": true, "DateSpan": true, "DateAdd": true, "Now": true,
	// Names and notes that don't change meaning.
	"Name": true, "NativeReferenceName": true, "Annotations": true}

// UnmarshalJSON reads an expression and notes any kind it doesn't read.
func (e *Expr) UnmarshalJSON(b []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return err
	}
	type plain Expr
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*e = Expr(p)
	var names []string
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !readKinds[k] {
			e.Other = k
			break
		}
	}
	return nil
}

// Field is a column, a measure, a summarized column or a hierarchy level.
type Field struct {
	Table  string
	Column string // the column, or the measure's name
	// Measure is set for a model measure.
	Measure bool
	// Agg is the summary of a column (QueryAggregateFunction), or -1.
	Agg int
	// Hierarchy and Level are set for a hierarchy level before it's
	// matched to its column.
	Hierarchy, Level string
}

// IsValue reports whether the field gives a number: a measure or a summary.
func (f Field) IsValue() bool { return f.Measure || f.Agg >= 0 }

// Ref is Table[Column].
func (f Field) Ref() string { return f.Table + "[" + f.Column + "]" }

// aggNames are the documented QueryAggregateFunction values.
var aggNames = map[int]string{0: "Sum", 1: "Average", 2: "Count of distinct", 3: "Min", 4: "Max", 5: "Count", 6: "Median",
	7: "Standard deviation", 8: "Variance"}

func entity(e Expr, alias map[string]string) (string, string) {
	switch {
	case e.SourceRef != nil:
		if e.SourceRef.Entity != "" {
			return e.SourceRef.Entity, ""
		}
		if t, ok := alias[e.SourceRef.Source]; ok {
			return t, ""
		}
		return "", fmt.Sprintf("it names a table alias, %q, that the filter doesn't define", e.SourceRef.Source)
	case e.PropertyVariationSource != nil:
		return "", "it uses Power BI's automatic date hierarchy (auto date/time), whose hidden date table isn't in the report definition"
	}
	return "", "it names a field in a way Countermark doesn't read"
}

// field reads a field. The reason is set when it can't be used.
func field(e Expr, alias map[string]string) (Field, string) {
	if e.Other != "" {
		return Field{}, otherReason(e.Other)
	}
	switch {
	case e.Column != nil:
		t, why := entity(e.Column.Expression, alias)
		return Field{Table: t, Column: e.Column.Property, Agg: -1}, why
	case e.Measure != nil:
		t, why := entity(e.Measure.Expression, alias)
		return Field{Table: t, Column: e.Measure.Property, Measure: true, Agg: -1}, why
	case e.Aggregation != nil:
		f, why := field(e.Aggregation.Expression, alias)
		if why != "" {
			return Field{}, why
		}
		if f.IsValue() || f.Level != "" {
			return Field{}, "it summarizes something that isn't a plain column"
		}
		switch e.Aggregation.Function {
		case 0, 1, 2, 3, 4, 5, 6:
		default:
			return Field{}, fmt.Sprintf("it uses the %s summary, which Countermark doesn't rebuild in DAX", strings.ToLower(aggNames[e.Aggregation.Function]))
		}
		f.Agg = e.Aggregation.Function
		return f, ""
	case e.HierarchyLevel != nil:
		h := e.HierarchyLevel.Expression.Hierarchy
		if h == nil {
			return Field{}, "it names a hierarchy level in a way Countermark doesn't read"
		}
		t, why := entity(h.Expression, alias)
		return Field{Table: t, Hierarchy: h.Hierarchy, Level: e.HierarchyLevel.Level, Agg: -1}, why
	}
	return Field{}, "it isn't a column, a measure or a summary of a column"
}

func otherReason(kind string) string {
	switch kind {
	case "NativeVisualCalculation":
		return "it uses a visual calculation, which Power BI works out inside the visual, not in the semantic model"
	case "Subquery":
		return "it uses a query inside the filter (as a Top N filter does), which Countermark doesn't rebuild exactly"
	case "VisualTopN":
		return "it keeps only the visual's top items, which Countermark doesn't rebuild exactly"
	case "NativeMeasure", "NativeColumn":
		return "it uses DAX written in the visual itself, which isn't part of the semantic model"
	}
	return "it uses " + kind + ", which Countermark doesn't rebuild in DAX"
}

// LitKind is the type of a literal value.
type LitKind int

// Literal types.
const (
	LitText LitKind = iota
	LitInt
	LitNum
	LitDate
	LitBool
	LitNull
)

// Lit is a literal value.
type Lit struct {
	Kind LitKind
	Text string
	Num  float64
	Time time.Time
	Bool bool
}

var reNum = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?(E[-+]?[0-9]+)?[DM]$`)

// parseLiteral reads a literal as the semantic query schema writes it:
// 'text', 24L, 2.4D, 2.4M, datetime'2025-01-01T00:00:00', true, null.
func parseLiteral(v string) (Lit, error) {
	s := strings.TrimSpace(v)
	switch {
	case s == "null":
		return Lit{Kind: LitNull}, nil
	case s == "true" || s == "false":
		return Lit{Kind: LitBool, Bool: s == "true"}, nil
	case len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'':
		return Lit{Kind: LitText, Text: strings.ReplaceAll(s[1:len(s)-1], "''", "'")}, nil
	case strings.HasPrefix(s, "datetime'") && strings.HasSuffix(s, "'"):
		raw := strings.TrimSuffix(strings.TrimPrefix(s, "datetime'"), "'")
		for _, l := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05", "2006-01-02"} {
			if t, err := time.Parse(l, raw); err == nil {
				return Lit{Kind: LitDate, Time: t}, nil
			}
		}
		return Lit{}, fmt.Errorf("the date %q can't be read", raw)
	case strings.HasSuffix(s, "L"):
		n, err := strconv.ParseInt(strings.TrimSuffix(s, "L"), 10, 64)
		if err != nil {
			return Lit{}, fmt.Errorf("the number %q can't be read", s)
		}
		return Lit{Kind: LitInt, Num: float64(n)}, nil
	case reNum.MatchString(s):
		f, err := strconv.ParseFloat(s[:len(s)-1], 64)
		if err != nil {
			return Lit{}, fmt.Errorf("the number %q can't be read", s)
		}
		return Lit{Kind: LitNum, Num: f}, nil
	}
	// The schema's description writes text without quotes.
	return Lit{Kind: LitText, Text: s}, nil
}

// Cond is a filter condition, ready to write as DAX and in words.
type Cond struct {
	Op string // in, cmp, and, or, not, contains, starts, range
	// Fields are the columns or measures the condition is on: one, or a
	// tuple for in.
	Fields []Field
	Rows   [][]Lit // in
	Cmp    int     // cmp: 0 =, 1 >, 2 >=, 3 <, 4 <=
	Lit    Lit     // cmp, contains, starts
	// Lo and Hi bound a range; Lo is inclusive, Hi is inclusive unless HiOpen.
	Lo, Hi *Lit
	HiOpen bool
	// Relative is set when the range was worked out from a relative date.
	Relative bool
	L, R     *Cond
}

// toCond reads a condition. now resolves relative dates. The reason is set
// when the condition can't be rebuilt exactly.
func toCond(e Expr, alias map[string]string, now time.Time) (*Cond, string) {
	if e.Other != "" {
		return nil, otherReason(e.Other)
	}
	switch {
	case e.And != nil || e.Or != nil:
		b, op := e.And, "and"
		if b == nil {
			b, op = e.Or, "or"
		}
		l, why := toCond(b.Left, alias, now)
		if why != "" {
			return nil, why
		}
		r, why := toCond(b.Right, alias, now)
		if why != "" {
			return nil, why
		}
		return &Cond{Op: op, L: l, R: r}, ""
	case e.Not != nil:
		x, why := toCond(e.Not.Expression, alias, now)
		if why != "" {
			return nil, why
		}
		return &Cond{Op: "not", L: x}, ""
	case e.In != nil:
		if e.In.Table != nil {
			return nil, "it compares with a table of values worked out by a query (as a Top N filter does), which Countermark doesn't rebuild exactly"
		}
		c := &Cond{Op: "in"}
		for _, x := range e.In.Expressions {
			f, why := field(x, alias)
			if why != "" {
				return nil, why
			}
			c.Fields = append(c.Fields, f)
		}
		if len(c.Fields) == 0 {
			return nil, "a filter with no field"
		}
		for _, row := range e.In.Values {
			if len(row) != len(c.Fields) {
				return nil, "a filter value doesn't match its fields"
			}
			var lits []Lit
			for _, x := range row {
				if x.Literal == nil {
					return nil, "a filter value isn't a plain value"
				}
				l, err := parseLiteral(x.Literal.Value)
				if err != nil {
					return nil, err.Error()
				}
				lits = append(lits, l)
			}
			c.Rows = append(c.Rows, lits)
		}
		return c, ""
	case e.Comparison != nil:
		f, why := field(e.Comparison.Left, alias)
		if why != "" {
			return nil, why
		}
		k := e.Comparison.ComparisonKind
		if k < 0 || k > 4 {
			return nil, fmt.Sprintf("it uses comparison kind %d, which isn't documented", k)
		}
		if isDateExpr(e.Comparison.Right) {
			sp, why := dateSpan(e.Comparison.Right, now)
			if why != "" {
				return nil, why
			}
			c := &Cond{Op: "range", Fields: []Field{f}, Relative: true}
			start, end := Lit{Kind: LitDate, Time: sp.start}, Lit{Kind: LitDate, Time: sp.end}
			switch k {
			case 0:
				c.Lo, c.Hi, c.HiOpen = &start, &end, sp.span
				if !sp.span {
					c.Hi = &start
				}
			case 1:
				c.Lo = &end
				if !sp.span {
					return &Cond{Op: "cmp", Fields: []Field{f}, Cmp: 1, Lit: start}, ""
				}
			case 2:
				c.Lo = &start
			case 3:
				c.Hi, c.HiOpen = &start, true
			case 4:
				c.Hi, c.HiOpen = &end, sp.span
				if !sp.span {
					c.Hi = &start
				}
			}
			return c, ""
		}
		if e.Comparison.Right.Literal == nil {
			return nil, "it compares with something that isn't a plain value"
		}
		l, err := parseLiteral(e.Comparison.Right.Literal.Value)
		if err != nil {
			return nil, err.Error()
		}
		return &Cond{Op: "cmp", Fields: []Field{f}, Cmp: k, Lit: l}, ""
	case e.Between != nil:
		f, why := field(e.Between.Expression, alias)
		if why != "" {
			return nil, why
		}
		c := &Cond{Op: "range", Fields: []Field{f}}
		for i, b := range []Expr{e.Between.LowerBound, e.Between.UpperBound} {
			var l Lit
			open := false
			switch {
			case isDateExpr(b):
				sp, why := dateSpan(b, now)
				if why != "" {
					return nil, why
				}
				c.Relative = true
				l = Lit{Kind: LitDate, Time: sp.start}
				if i == 1 && sp.span {
					l, open = Lit{Kind: LitDate, Time: sp.end}, true
				}
			case b.Literal != nil:
				var err error
				if l, err = parseLiteral(b.Literal.Value); err != nil {
					return nil, err.Error()
				}
			default:
				return nil, "a range bound isn't a plain value or a date"
			}
			if i == 0 {
				c.Lo = &l
			} else {
				c.Hi, c.HiOpen = &l, open
			}
		}
		return c, ""
	case e.Contains != nil || e.StartsWith != nil:
		b, op := e.Contains, "contains"
		if b == nil {
			b, op = e.StartsWith, "starts"
		}
		f, why := field(b.Left, alias)
		if why != "" {
			return nil, why
		}
		if b.Right.Literal == nil {
			return nil, "it compares text with something that isn't a plain value"
		}
		l, err := parseLiteral(b.Right.Literal.Value)
		if err != nil {
			return nil, err.Error()
		}
		return &Cond{Op: op, Fields: []Field{f}, Lit: l}, ""
	}
	return nil, "it uses a condition Countermark doesn't rebuild in DAX"
}

func isDateExpr(e Expr) bool { return e.DateSpan != nil || e.DateAdd != nil || e.Now != nil }

type span struct {
	start, end time.Time
	span       bool // a whole day, month or year, not one moment
}

// Time units, as the semantic query schema numbers them.
const (
	unitDay = iota
	unitWeek
	unitMonth
	unitYear
	unitDecade
)

// dateSpan works out a relative date as of now: Now is today, DateAdd moves
// it, and DateSpan widens it to the day, month or year it falls in.
func dateSpan(e Expr, now time.Time) (span, string) {
	switch {
	case e.Now != nil:
		return span{start: now, end: now}, ""
	case e.DateAdd != nil:
		sp, why := dateSpan(e.DateAdd.Expression, now)
		if why != "" {
			return span{}, why
		}
		a := e.DateAdd.Amount
		if a != math.Trunc(a) {
			return span{}, "a relative date moves by part of a unit"
		}
		n := int(a)
		add := func(t time.Time) time.Time {
			switch e.DateAdd.TimeUnit {
			case unitDay:
				return t.AddDate(0, 0, n)
			case unitWeek:
				return t.AddDate(0, 0, 7*n)
			case unitMonth:
				return t.AddDate(0, n, 0)
			case unitYear:
				return t.AddDate(n, 0, 0)
			case unitDecade:
				return t.AddDate(10*n, 0, 0)
			}
			return time.Time{}
		}
		if e.DateAdd.TimeUnit > unitDecade {
			return span{}, "a relative time in hours, minutes or seconds depends on the time of the run"
		}
		return span{start: add(sp.start), end: add(sp.end), span: sp.span}, ""
	case e.DateSpan != nil:
		sp, why := dateSpan(e.DateSpan.Expression, now)
		if why != "" {
			return span{}, why
		}
		t := sp.start
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		switch e.DateSpan.TimeUnit {
		case unitDay:
			return span{start: day, end: day.AddDate(0, 0, 1), span: true}, ""
		case unitMonth:
			m := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
			return span{start: m, end: m.AddDate(0, 1, 0), span: true}, ""
		case unitYear:
			y := time.Date(t.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
			return span{start: y, end: y.AddDate(1, 0, 0), span: true}, ""
		case unitWeek:
			return span{}, "a relative date in weeks depends on which day the week starts in the report's locale"
		case unitDecade:
			return span{}, "a relative date in decades isn't rebuilt"
		}
		return span{}, "a relative time in hours, minutes or seconds depends on the time of the run"
	}
	return span{}, "a relative date Countermark can't work out"
}

// fields lists every field a condition uses.
func (c *Cond) fields() []Field {
	if c == nil {
		return nil
	}
	out := append([]Field(nil), c.Fields...)
	out = append(out, c.L.fields()...)
	return append(out, c.R.fields()...)
}
