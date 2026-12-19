// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pyread

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Query is what a piece of Python asks of the data.
type Query struct {
	// Sources are the files and frames it reads, in order.
	Sources []string
	// Aggs are the aggregations its answer is worked out from.
	Aggs []Agg
	// Filters narrow the rows the answer comes from.
	Filters []Cond
	// GroupBy is the columns the answer is broken down by.
	GroupBy []string
	// Top is N when the answer is the first N groups, after sorting.
	Top int
	// Resample is "month", "quarter" or "year" when the answer is resampled by date.
	Resample string
	// Op is how the answer combines aggregations: "" for one on its own,
	// "-" for a difference, "/" for a ratio, "mixed" for anything else.
	Op string
}

// Agg is one aggregation: sum, mean, count, nunique, size, min, max or median.
type Agg struct {
	Fn     string
	Column string // "" for a row count; "A - B" when worked out from two columns
	Span   Span
}

// Cond is one filter on the rows.
type Cond struct {
	Column string
	// Part is the date part compared: "year", "quarter", "month",
	// "fiscal-year", or "" for the column itself.
	Part   string
	Op     string // ==, !=, >=, <=, >, <, in, not in, contains
	Values []string
	// Fold is true when the column was lower- or upper-cased first, so the
	// comparison ignores case.
	Fold bool
	// Fiscal says how a fiscal-year column was worked out, when the code shows it.
	Fiscal *FiscalYear
	Span   Span
}

// FiscalYear is a fiscal year worked out from a date: months from
// StartMonth on get Offset added to the calendar year, and earlier
// months get OffsetBefore. FY ending in March is StartMonth 4, Offset 1.
type FiscalYear struct {
	DateColumn   string
	StartMonth   int
	Offset       int
	OffsetBefore int
}

// Unreadable means the code isn't valid Python, or does things that
// can't be followed without running it.
type Unreadable struct{ Reason string }

func (e *Unreadable) Error() string { return "couldn't read the Python query: " + e.Reason }

// ErrNoAnswer means the code is readable but doesn't work out an answer.
var ErrNoAnswer = errors.New("the Python query doesn't work out an answer")

// Read parses src and works out what it asks of the data. It never runs the code.
func Read(src string) (*Query, error) {
	stmts, err := Parse(src)
	if err != nil {
		return nil, &Unreadable{Reason: err.Error()}
	}
	r := &reader{env: map[string]val{}}
	for name, mod := range modules {
		r.env[name] = module(mod)
	}
	answer, err := r.run(stmts)
	if err != nil {
		return nil, err
	}
	return r.build(answer)
}

var modules = map[string]string{
	"pd": "pandas", "pandas": "pandas", "np": "numpy", "numpy": "numpy",
	"datetime": "datetime", "date": "date", "timedelta": "timedelta",
	"math": "math", "relativedelta": "relativedelta",
}

// Values the reader tracks for each name.
type (
	val interface{}

	frame struct {
		src      []string
		conds    []Cond
		groups   []string
		derived  map[string]val
		resample string
		unclear  string // why its rows can't be followed
		top      int
	}
	column struct {
		f    *frame
		name string   // the column, or "A - B" when worked out from two
		part string   // year, quarter, month, day
		add  int      // a number added to a year
		fold bool     // str.lower() or str.upper()
		dt   bool     // .dt seen
		str  bool     // .str seen
		cols []string // the columns behind a worked-out column
		span Span
	}
	fiscalCol struct {
		f    *frame
		name string
		fy   FiscalYear
	}
	cond struct {
		conds   []Cond
		unclear string
		month   *monthTest // a comparison on a month, kept for fiscal years
	}
	monthTest struct {
		col *column
		op  string
		n   int
	}
	constant struct {
		s     string
		num   float64
		isNum bool
		date  bool
	}
	aggV struct {
		fn   string
		col  string
		f    *frame
		span Span
		top  int
	}
	calc struct {
		aggs []aggV
		ops  []string
	}
	tuple  []val
	module string
	marker struct {
		kind string // loc, iloc, shape, rows
		f    *frame
		x    val
	}
	unknown struct{ why string }
)

type reader struct {
	env     map[string]val
	answers []val
}

func (r *reader) run(stmts []Stmt) (val, error) {
	var last val
	lastIsAnswer := false
	for i, s := range stmts {
		switch s := s.(type) {
		case Assign:
			v := r.eval(s.Value)
			for _, t := range s.Targets {
				r.assign(t, v)
			}
			lastIsAnswer = false
		case AugAssign:
			if n, ok := s.Target.(*Name); ok {
				r.env[n.ID] = unknown{why: n.ID + " is changed with " + s.Op + "="}
			}
			lastIsAnswer = false
		case ExprStmt:
			v := r.eval(s.X)
			if c, ok := s.X.(*Call); ok && isName(c.Fn, "print") {
				var args tuple
				for _, a := range c.Args {
					args = append(args, r.eval(a))
				}
				r.answers = append(r.answers, args)
				continue
			}
			if c, ok := s.X.(*Call); ok && isName(c.Fn, "display") && len(c.Args) == 1 {
				v = r.eval(c.Args[0])
			}
			if _, ok := s.X.(*Str); ok && i == 0 {
				continue // a docstring
			}
			last = v
			lastIsAnswer = true
		case Block:
			for _, n := range assignedIn(s.Body) {
				r.env[n] = unknown{why: n + " is set inside a " + s.Kind + " block"}
			}
			if s.Kind == "for" && len(s.Header) > 0 {
				for _, n := range namesIn(s.Header[0]) {
					r.env[n] = unknown{why: n + " is a loop variable"}
				}
			}
			lastIsAnswer = false
		}
	}
	if lastIsAnswer {
		return last, nil
	}
	if len(r.answers) > 0 {
		return r.answers[len(r.answers)-1], nil
	}
	return nil, ErrNoAnswer
}

func isName(n Node, id string) bool {
	x, ok := n.(*Name)
	return ok && x.ID == id
}

// assignedIn lists the names a block sets, at any depth.
func assignedIn(stmts []Stmt) []string {
	var out []string
	for _, s := range stmts {
		switch s := s.(type) {
		case Assign:
			for _, t := range s.Targets {
				out = append(out, namesIn(t)...)
			}
		case AugAssign:
			out = append(out, namesIn(s.Target)...)
		case Block:
			out = append(out, assignedIn(s.Body)...)
		}
	}
	return out
}

func namesIn(n Node) []string {
	switch x := n.(type) {
	case *Name:
		return []string{x.ID}
	case *Tuple:
		var out []string
		for _, e := range x.Xs {
			out = append(out, namesIn(e)...)
		}
		return out
	case *List:
		var out []string
		for _, e := range x.Xs {
			out = append(out, namesIn(e)...)
		}
		return out
	case *Index:
		// df['FY'] = ...: the frame changes.
		return namesIn(x.X)
	}
	return nil
}

func (r *reader) assign(target Node, v val) {
	switch t := target.(type) {
	case *Name:
		r.env[t.ID] = v
	case *Tuple, *List:
		var xs []Node
		if tt, ok := t.(*Tuple); ok {
			xs = tt.Xs
		} else {
			xs = t.(*List).Xs
		}
		vs, ok := v.(tuple)
		for i, x := range xs {
			if ok && len(vs) == len(xs) {
				r.assign(x, vs[i])
			} else {
				for _, n := range namesIn(x) {
					r.env[n] = unknown{why: n + " is unpacked from a value that can't be followed"}
				}
			}
		}
	case *Index:
		f, ok := r.eval(t.X).(*frame)
		if !ok {
			for _, n := range namesIn(t.X) {
				r.env[n] = unknown{why: n + " is changed item by item"}
			}
			return
		}
		key, ok := t.Idx.(*Str)
		if !ok || key.F {
			f.unclear = "a column is set with a name that can't be read"
			return
		}
		switch x := v.(type) {
		case *column:
			if x.name == key.V && x.part == "" && x.add == 0 {
				return // df['OrderDate'] = pd.to_datetime(df['OrderDate'])
			}
			f.derived[key.V] = x
		case *fiscalCol:
			c := *x
			c.name = key.V
			f.derived[key.V] = &c
		case constant:
			f.derived[key.V] = x
		default:
			f.derived[key.V] = unknown{why: "column " + key.V + " is worked out in a way that can't be followed"}
		}
	case *Attr:
		// obj.attr = ...: nothing tracked.
	}
}

func newFrame(src string) *frame {
	return &frame{src: []string{src}, derived: map[string]val{}}
}

// derive makes a frame from f with the same columns and filters.
func (f *frame) derive() *frame {
	n := &frame{src: f.src, conds: append([]Cond(nil), f.conds...), groups: f.groups,
		resample: f.resample, unclear: f.unclear, top: f.top, derived: map[string]val{}}
	for k, v := range f.derived {
		n.derived[k] = v
	}
	return n
}

// col reads one column of a frame, following columns the code worked out.
func (f *frame) col(name string, s Span) val {
	if d, ok := f.derived[name]; ok {
		switch x := d.(type) {
		case *column:
			c := *x
			c.f = f
			c.span = s
			return &c
		case *fiscalCol:
			c := *x
			c.f = f
			return &c
		default:
			return d
		}
	}
	return &column{f: f, name: name, span: s}
}

func (r *reader) eval(n Node) val {
	switch x := n.(type) {
	case *Name:
		if v, ok := r.env[x.ID]; ok {
			return v
		}
		// A name the code doesn't set comes from earlier work, which for an
		// agent is almost always a DataFrame it loaded.
		f := newFrame(x.ID)
		r.env[x.ID] = f
		return f
	case *Num:
		return constant{s: strings.ReplaceAll(x.Raw, "_", ""), num: x.V, isNum: true}
	case *Str:
		if x.F {
			return unknown{why: "an f-string"}
		}
		c := constant{s: x.V}
		if _, ok := parseDate(x.V); ok {
			c.date = true
		}
		return c
	case *Keyword:
		return constant{s: x.Word}
	case *Tuple:
		return r.evalAll(x.Xs)
	case *List:
		return r.evalAll(x.Xs)
	case *Set:
		return r.evalAll(x.Xs)
	case *Attr:
		return r.attr(r.eval(x.X), x)
	case *Index:
		return r.index(x)
	case *Call:
		return r.call(x)
	case *Bin:
		return r.bin(x)
	case *Unary:
		v := r.eval(x.X)
		switch x.Op {
		case "-":
			if c, ok := v.(constant); ok && c.isNum {
				return constant{s: "-" + c.s, num: -c.num, isNum: true}
			}
		case "~", "not":
			if _, ok := v.(*cond); ok {
				return &cond{unclear: "a filter is negated"}
			}
		}
		return unknown{why: "a " + x.Op + " that can't be followed"}
	case *Compare:
		return r.compare(x)
	case *BoolOp:
		if x.Op == "or" {
			return &cond{unclear: "filters are joined with or"}
		}
		out := &cond{}
		for _, e := range x.Xs {
			c, ok := r.eval(e).(*cond)
			if !ok {
				return unknown{why: "an and of values that aren't filters"}
			}
			out = joinConds(out, c)
		}
		return out
	case *IfExp:
		return unknown{why: "a conditional expression"}
	case *Opaque:
		return unknown{why: "a " + x.Kind}
	case *Slice:
		return unknown{why: "a slice"}
	case *Dict:
		return unknown{why: "a dict"}
	}
	return unknown{why: "an expression that can't be followed"}
}

func (r *reader) evalAll(xs []Node) tuple {
	out := make(tuple, len(xs))
	for i, e := range xs {
		out[i] = r.eval(e)
	}
	return out
}

func joinConds(a, b *cond) *cond {
	out := &cond{conds: append(append([]Cond(nil), a.conds...), b.conds...)}
	out.unclear = a.unclear
	if out.unclear == "" {
		out.unclear = b.unclear
	}
	return out
}

var frameProps = map[string]bool{"loc": true, "iloc": true, "at": true, "iat": true, "shape": true,
	"columns": true, "index": true, "T": true, "values": true, "empty": true, "size": true, "dtypes": true}

func (r *reader) attr(v val, x *Attr) val {
	switch o := v.(type) {
	case *frame:
		if frameProps[x.Name] {
			if x.Name == "size" {
				return aggV{fn: "size", f: o, span: x.Span}
			}
			return marker{kind: x.Name, f: o}
		}
		// df.Country reads a column, the same as df['Country'].
		return o.col(x.Name, x.Span)
	case *column:
		c := *o
		switch x.Name {
		case "dt":
			c.dt = true
			return &c
		case "str":
			c.str = true
			return &c
		case "year", "quarter", "month", "day":
			if c.dt && c.part == "" {
				c.part = x.Name
				return &c
			}
		case "values", "array":
			return &c
		case "size":
			return aggV{fn: "count", col: c.name, f: c.f, span: x.Span}
		case "iloc", "loc":
			return marker{kind: x.Name, x: o}
		}
		return unknown{why: "." + x.Name + " on a column"}
	case aggV, *calc:
		switch x.Name {
		case "iloc", "loc", "at", "iat", "values":
			return marker{kind: x.Name, x: o}
		}
		return unknown{why: "." + x.Name + " on a result"}
	case module:
		return module(string(o) + "." + x.Name)
	case marker:
		return unknown{why: "." + x.Name + " after ." + o.kind}
	}
	return unknown{why: "." + x.Name + " on a value that can't be followed"}
}

func (r *reader) index(x *Index) val {
	base := r.eval(x.X)
	switch o := base.(type) {
	case *frame:
		switch k := r.eval(x.Idx).(type) {
		case constant:
			if k.isNum {
				return unknown{why: "a frame indexed by a number"}
			}
			return o.col(k.s, x.Span)
		case tuple:
			// df[['a', 'b']]: a narrower frame, same rows.
			return o.derive()
		case *cond:
			f := o.derive()
			f.conds = append(f.conds, k.conds...)
			if k.unclear != "" {
				f.unclear = k.unclear
			}
			return f
		case *column:
			if len(o.groups) > 0 || o.resample != "" {
				// df.groupby('x')['y']: a column of the grouped frame.
				c := *k
				c.f = o
				return &c
			}
			return unknown{why: "a frame filtered by a column that isn't a comparison"}
		}
		return unknown{why: "a frame indexed in a way that can't be followed"}
	case marker:
		switch o.kind {
		case "loc":
			if o.f == nil {
				return passResult(o.x)
			}
			idx := x.Idx
			var colNode Node
			if t, ok := idx.(*Tuple); ok && len(t.Xs) == 2 {
				idx, colNode = t.Xs[0], t.Xs[1]
			}
			f := o.f
			if _, isSlice := idx.(*Slice); !isSlice {
				c, ok := r.eval(idx).(*cond)
				if !ok {
					return unknown{why: ".loc with rows that can't be followed"}
				}
				f = o.f.derive()
				f.conds = append(f.conds, c.conds...)
				if c.unclear != "" {
					f.unclear = c.unclear
				}
			}
			if colNode == nil {
				return f
			}
			if k, ok := r.eval(colNode).(constant); ok && !k.isNum {
				return f.col(k.s, colNode.span())
			}
			return f.derive()
		case "iloc", "at", "iat", "values":
			if o.f == nil {
				return passResult(o.x)
			}
			return unknown{why: "rows picked by position"}
		case "shape":
			if k, ok := r.eval(x.Idx).(constant); ok && k.isNum && k.num == 0 {
				return aggV{fn: "size", f: o.f, span: x.Span}
			}
			return unknown{why: "shape[1]"}
		}
	case *column:
		if c, ok := r.eval(x.Idx).(*cond); ok {
			f := o.f.derive()
			f.conds = append(f.conds, c.conds...)
			n := *o
			n.f = f
			return &n
		}
		return unknown{why: "a column indexed in a way that can't be followed"}
	case aggV, *calc:
		return passResult(o)
	case tuple:
		if k, ok := r.eval(x.Idx).(constant); ok && k.isNum && int(k.num) >= 0 && int(k.num) < len(o) {
			return o[int(k.num)]
		}
	}
	return unknown{why: "an index that can't be followed"}
}

// passResult keeps an aggregation through steps like .iloc[0] that pick
// the value out without changing it.
func passResult(v val) val {
	switch v.(type) {
	case aggV, *calc:
		return v
	}
	return unknown{why: "a value picked out of something that can't be followed"}
}

var aggFns = map[string]string{
	"sum": "sum", "mean": "mean", "average": "mean", "count": "count", "nunique": "nunique",
	"size": "size", "min": "min", "max": "max", "median": "median",
}

func (r *reader) call(c *Call) val {
	if n, ok := c.Fn.(*Name); ok {
		switch v := r.env[n.ID].(type) {
		case nil:
			return r.builtin(n.ID, c)
		case module:
			return r.moduleCall(string(v), c)
		}
		return unknown{why: n.ID + "() can't be followed"}
	}
	attr, ok := c.Fn.(*Attr)
	if !ok {
		return unknown{why: "a call that can't be followed"}
	}
	recv := r.eval(attr.X)
	switch o := recv.(type) {
	case module:
		return r.moduleCall(string(o)+"."+attr.Name, c)
	case *frame:
		return r.frameMethod(o, attr.Name, c)
	case *column:
		return r.columnMethod(o, attr.Name, c)
	case *cond:
		if attr.Name == "astype" {
			return o
		}
	case aggV, *calc:
		return r.resultMethod(o, attr.Name, c)
	case constant:
		if attr.Name == "lower" || attr.Name == "upper" || attr.Name == "strip" || attr.Name == "title" {
			return o
		}
	}
	return unknown{why: "." + attr.Name + "() on a value that can't be followed"}
}

func (r *reader) builtin(name string, c *Call) val {
	switch name {
	case "len":
		if len(c.Args) == 1 {
			switch v := r.eval(c.Args[0]).(type) {
			case *frame:
				return aggV{fn: "size", f: v, span: c.Span}
			case *column:
				return aggV{fn: "count", col: v.name, f: v.f, span: c.Span}
			}
		}
	case "round", "float", "int", "abs":
		if len(c.Args) >= 1 {
			return r.eval(c.Args[0])
		}
	case "print", "display":
		var out tuple
		for _, a := range c.Args {
			out = append(out, r.eval(a))
		}
		return out
	case "str":
		return unknown{why: "str()"}
	}
	return unknown{why: name + "()"}
}

func (r *reader) moduleCall(fn string, c *Call) val {
	switch fn {
	case "pandas.read_csv", "pandas.read_excel", "pandas.read_parquet", "pandas.read_json", "pandas.read_table":
		src := "a file"
		if len(c.Args) > 0 {
			if s, ok := r.eval(c.Args[0]).(constant); ok {
				src = s.s
			}
		}
		return newFrame(src)
	case "pandas.DataFrame":
		return unknown{why: "a frame built by hand"}
	case "pandas.to_datetime", "pandas.Timestamp", "datetime.datetime", "datetime", "date", "datetime.date":
		if len(c.Args) == 0 {
			return unknown{why: fn + "()"}
		}
		if len(c.Args) >= 3 {
			var parts [3]int
			for i := 0; i < 3; i++ {
				k, ok := r.eval(c.Args[i]).(constant)
				if !ok || !k.isNum {
					return unknown{why: fn + " of values that can't be followed"}
				}
				parts[i] = int(k.num)
			}
			d := time.Date(parts[0], time.Month(parts[1]), parts[2], 0, 0, 0, 0, time.UTC)
			return constant{s: d.Format("2006-01-02"), date: true}
		}
		switch v := r.eval(c.Args[0]).(type) {
		case *column:
			return v
		case constant:
			if _, ok := parseDate(v.s); ok {
				v.date = true
				return v
			}
		}
		return unknown{why: fn + " of a value that can't be followed"}
	case "pandas.merge":
		if len(c.Args) >= 2 {
			a, ok1 := r.eval(c.Args[0]).(*frame)
			b, ok2 := r.eval(c.Args[1]).(*frame)
			if ok1 && ok2 {
				return merge(a, b)
			}
		}
		return unknown{why: "a merge of values that aren't frames"}
	case "numpy.where":
		if len(c.Args) == 3 {
			return r.where(c)
		}
	case "numpy.round", "numpy.float64", "numpy.int64":
		if len(c.Args) >= 1 {
			return r.eval(c.Args[0])
		}
	}
	return unknown{why: fn + "()"}
}

func merge(a, b *frame) *frame {
	f := a.derive()
	f.src = append(append([]string(nil), a.src...), b.src...)
	f.conds = append(f.conds, b.conds...)
	for k, v := range b.derived {
		if _, ok := f.derived[k]; !ok {
			f.derived[k] = v
		}
	}
	if f.unclear == "" {
		f.unclear = b.unclear
	}
	return f
}

// where reads np.where(month >= N, year + a, year + b), the usual way to
// work out a fiscal year.
func (r *reader) where(c *Call) val {
	test, ok := r.eval(c.Args[0]).(*cond)
	if !ok || test.month == nil {
		return unknown{why: "np.where on something other than a month"}
	}
	a, ok1 := r.eval(c.Args[1]).(*column)
	b, ok2 := r.eval(c.Args[2]).(*column)
	if !ok1 || !ok2 || a.part != "year" || b.part != "year" || a.name != b.name || a.name != test.month.col.name {
		return unknown{why: "np.where that isn't a fiscal year"}
	}
	start, inFrom, ok := monthSplit(test.month.op, test.month.n)
	if !ok {
		return unknown{why: "np.where on a month test that can't be followed"}
	}
	fy := FiscalYear{DateColumn: a.name, StartMonth: start}
	if inFrom {
		fy.Offset, fy.OffsetBefore = a.add, b.add
	} else {
		fy.Offset, fy.OffsetBefore = b.add, a.add
	}
	return &fiscalCol{f: a.f, fy: fy}
}

// monthSplit turns a month test into the month the fiscal year starts in.
// inFrom is true when the test is true for months from that one on.
func monthSplit(op string, n int) (start int, inFrom bool, ok bool) {
	switch op {
	case ">=":
		return n, true, n >= 1 && n <= 12
	case ">":
		return n + 1, true, n >= 0 && n <= 11
	case "<":
		return n, false, n >= 1 && n <= 12
	case "<=":
		return n + 1, false, n >= 0 && n <= 11
	}
	return 0, false, false
}

func (r *reader) frameMethod(f *frame, name string, c *Call) val {
	switch name {
	case "copy", "reset_index", "dropna", "fillna", "set_index", "sort_index", "rename", "drop", "to_frame":
		return f
	case "drop_duplicates":
		g := f.derive()
		g.unclear = "duplicates are dropped"
		return g
	case "merge", "join":
		if len(c.Args) >= 1 {
			if b, ok := r.eval(c.Args[0]).(*frame); ok {
				return merge(f, b)
			}
		}
		return unknown{why: "a merge with a value that isn't a frame"}
	case "query":
		if len(c.Args) != 1 {
			return unknown{why: ".query() without one string"}
		}
		s, ok := c.Args[0].(*Str)
		if !ok || s.F {
			return unknown{why: ".query() with a string that can't be read"}
		}
		cd, err := r.queryString(f, s)
		if err != nil {
			return unknown{why: err.Error()}
		}
		g := f.derive()
		g.conds = append(g.conds, cd.conds...)
		if cd.unclear != "" {
			g.unclear = cd.unclear
		}
		return g
	case "groupby":
		g := f.derive()
		g.groups = nil
		if len(c.Args) >= 1 {
			switch k := r.eval(c.Args[0]).(type) {
			case constant:
				g.groups = []string{k.s}
			case tuple:
				for _, e := range k {
					if s, ok := e.(constant); ok {
						g.groups = append(g.groups, s.s)
					} else if col, ok := e.(*column); ok {
						g.groups = append(g.groups, col.name)
					}
				}
			case *column:
				g.groups = []string{k.name}
				if k.part != "" {
					g.groups = []string{k.name + "." + k.part}
				}
			}
		}
		if len(g.groups) == 0 {
			return unknown{why: "a groupby that can't be followed"}
		}
		return g
	case "resample":
		g := f.derive()
		if len(c.Args) >= 1 {
			if k, ok := r.eval(c.Args[0]).(constant); ok {
				g.resample = resampleUnit(k.s)
			}
		}
		if g.resample == "" {
			return unknown{why: "a resample that can't be followed"}
		}
		return g
	case "head", "nlargest", "tail", "nsmallest":
		g := f.derive()
		g.top = topN(r, c)
		return g
	case "sort_values":
		return f
	case "assign":
		g := f.derive()
		for _, kw := range c.Kw {
			r.assignDerived(g, kw.Name, r.eval(kw.Value))
		}
		return g
	case "agg", "aggregate":
		return r.aggCall(f, c)
	case "size":
		return aggV{fn: "size", f: f, span: c.Span}
	}
	if fn, ok := aggFns[name]; ok {
		return aggV{fn: fn, f: f, span: c.Span}
	}
	return unknown{why: "." + name + "() on a frame"}
}

func (r *reader) assignDerived(f *frame, name string, v val) {
	switch x := v.(type) {
	case *column, constant:
		f.derived[name] = x
	case *fiscalCol:
		c := *x
		c.name = name
		f.derived[name] = &c
	default:
		f.derived[name] = unknown{why: "column " + name + " can't be followed"}
	}
}

func topN(r *reader, c *Call) int {
	if len(c.Args) >= 1 {
		if k, ok := r.eval(c.Args[0]).(constant); ok && k.isNum {
			return int(k.num)
		}
		return 0
	}
	return 5 // head() and nlargest() default to 5
}

func resampleUnit(rule string) string {
	switch strings.ToUpper(strings.TrimSpace(rule)) {
	case "M", "MS", "ME", "1M":
		return "month"
	case "Q", "QS", "QE", "1Q":
		return "quarter"
	case "Y", "YS", "YE", "A", "AS", "1Y":
		return "year"
	}
	return ""
}

// aggCall reads .agg('sum'), .agg({'col': 'sum'}) and .agg(name=('col', 'sum')).
func (r *reader) aggCall(f *frame, c *Call) val {
	var out []aggV
	if len(c.Args) == 1 {
		switch x := c.Args[0].(type) {
		case *Str:
			if fn, ok := aggFns[x.V]; ok {
				out = append(out, aggV{fn: fn, f: f, span: c.Span})
			}
		case *Dict:
			for i, k := range x.Keys {
				ks, ok1 := k.(*Str)
				vs, ok2 := x.Vals[i].(*Str)
				if !ok1 || !ok2 {
					return unknown{why: ".agg() with a dict that can't be read"}
				}
				fn, ok := aggFns[vs.V]
				if !ok {
					return unknown{why: ".agg('" + vs.V + "')"}
				}
				out = append(out, aggV{fn: fn, col: ks.V, f: f, span: c.Span})
			}
		}
	}
	for _, kw := range c.Kw {
		t, ok := kw.Value.(*Tuple)
		if !ok || len(t.Xs) != 2 {
			return unknown{why: ".agg() with a named result that can't be read"}
		}
		col, ok1 := t.Xs[0].(*Str)
		fnS, ok2 := t.Xs[1].(*Str)
		if !ok1 || !ok2 {
			return unknown{why: ".agg() with a named result that can't be read"}
		}
		fn, ok := aggFns[fnS.V]
		if !ok {
			return unknown{why: ".agg('" + fnS.V + "')"}
		}
		out = append(out, aggV{fn: fn, col: col.V, f: f, span: c.Span})
	}
	switch len(out) {
	case 0:
		return unknown{why: ".agg() that can't be read"}
	case 1:
		return out[0]
	}
	return &calc{aggs: out, ops: []string{","}}
}

func (r *reader) columnMethod(col *column, name string, c *Call) val {
	if col.str {
		switch name {
		case "lower", "upper", "casefold", "title":
			n := *col
			n.fold = true
			return &n
		case "strip", "lstrip", "rstrip":
			return col
		case "contains", "startswith", "endswith":
			if len(c.Args) >= 1 {
				if k, ok := r.eval(c.Args[0]).(constant); ok {
					return &cond{conds: []Cond{{Column: col.name, Op: name, Values: []string{k.s}, Fold: col.fold, Span: c.Span}}}
				}
			}
			return &cond{unclear: "a text match that can't be read"}
		}
		return unknown{why: ".str." + name + "()"}
	}
	switch name {
	case "isin":
		if len(c.Args) == 1 {
			if t, ok := r.eval(c.Args[0]).(tuple); ok {
				var vals []string
				for _, e := range t {
					k, ok := e.(constant)
					if !ok {
						return &cond{unclear: "isin() with values that can't be read"}
					}
					vals = append(vals, k.s)
				}
				return &cond{conds: []Cond{{Column: col.name, Part: col.part, Op: "in", Values: vals, Fold: col.fold, Span: c.Span}}}
			}
		}
		return &cond{unclear: "isin() with values that can't be read"}
	case "between":
		if len(c.Args) >= 2 {
			lo, ok1 := r.eval(c.Args[0]).(constant)
			hi, ok2 := r.eval(c.Args[1]).(constant)
			if ok1 && ok2 {
				return &cond{conds: []Cond{
					{Column: col.name, Part: col.part, Op: ">=", Values: []string{lo.s}, Span: c.Span},
					{Column: col.name, Part: col.part, Op: "<=", Values: []string{hi.s}, Span: c.Span},
				}}
			}
		}
		return &cond{unclear: "between() with values that can't be read"}
	case "eq", "ne", "ge", "le", "gt", "lt":
		if len(c.Args) == 1 {
			op := map[string]string{"eq": "==", "ne": "!=", "ge": ">=", "le": "<=", "gt": ">", "lt": "<"}[name]
			return r.compareValues(col, op, r.eval(c.Args[0]), c.Span)
		}
	case "astype", "fillna", "dropna", "copy", "abs", "reset_index", "sort_values", "unique", "drop_duplicates":
		return col
	case "value_counts":
		g := col.f.derive()
		g.groups = []string{col.name}
		return aggV{fn: "count", col: col.name, f: g, span: c.Span}
	case "agg", "aggregate":
		if len(c.Args) == 1 {
			if s, ok := c.Args[0].(*Str); ok {
				if fn, ok := aggFns[s.V]; ok {
					return aggV{fn: fn, col: col.name, f: col.f, span: c.Span}
				}
			}
		}
		return unknown{why: ".agg() on a column that can't be read"}
	case "head", "nlargest", "tail", "nsmallest":
		return col
	}
	if fn, ok := aggFns[name]; ok {
		if col.part != "" {
			return unknown{why: "an aggregation of a date part"}
		}
		return aggV{fn: fn, col: col.name, f: col.f, span: c.Span}
	}
	return unknown{why: "." + name + "() on a column"}
}

func (r *reader) resultMethod(v val, name string, c *Call) val {
	switch name {
	case "round", "item", "reset_index", "to_frame", "rename", "to_dict", "tolist", "to_list",
		"astype", "fillna", "sort_values", "sort_index", "squeeze", "to_string", "to_markdown":
		return v
	case "head", "nlargest", "tail", "nsmallest":
		if a, ok := v.(aggV); ok {
			a.top = topN(r, c)
			return a
		}
		return v
	case "idxmax", "idxmin":
		if a, ok := v.(aggV); ok {
			a.top = 1
			return a
		}
		return v
	case "div", "divide", "sub", "subtract", "add", "mul", "multiply":
		if len(c.Args) == 1 {
			op := map[string]string{"div": "/", "divide": "/", "sub": "-", "subtract": "-", "add": "+", "mul": "*", "multiply": "*"}[name]
			return combine(v, op, r.eval(c.Args[0]))
		}
	case "sum", "mean":
		// df.groupby(...).sum().sum() and similar: still the same total.
		return v
	}
	return unknown{why: "." + name + "() on a result"}
}

func (r *reader) bin(x *Bin) val {
	l, rv := r.eval(x.L), r.eval(x.R)
	switch x.Op {
	case "&":
		lc, ok1 := l.(*cond)
		rc, ok2 := rv.(*cond)
		if ok1 && ok2 {
			return joinConds(lc, rc)
		}
		return unknown{why: "an & of values that aren't filters"}
	case "|":
		if _, ok := l.(*cond); ok {
			return &cond{unclear: "filters are joined with |"}
		}
		return unknown{why: "a | of values that aren't filters"}
	case "+", "-":
		// A year plus a number, as in a fiscal year worked out by hand.
		if c, ok := l.(*column); ok && c.part == "year" {
			if k, ok := rv.(constant); ok && k.isNum {
				n := *c
				if x.Op == "+" {
					n.add += int(k.num)
				} else {
					n.add -= int(k.num)
				}
				return &n
			}
			if t, ok := rv.(*cond); ok && t.month != nil && x.Op == "+" && t.month.col.name == c.name {
				// year + (month >= 4).astype(int)
				start, inFrom, ok := monthSplit(t.month.op, t.month.n)
				if ok {
					fy := FiscalYear{DateColumn: c.name, StartMonth: start, Offset: c.add, OffsetBefore: c.add}
					if inFrom {
						fy.Offset++
					} else {
						fy.OffsetBefore++
					}
					return &fiscalCol{f: c.f, fy: fy}
				}
			}
		}
	}
	switch x.Op {
	case "+", "-", "*", "/":
		lc, ok1 := l.(*column)
		rc, ok2 := rv.(*column)
		if ok1 && ok2 && lc.part == "" && rc.part == "" {
			return &column{f: lc.f, name: lc.name + " " + x.Op + " " + rc.name,
				cols: append(colsOf(lc), colsOf(rc)...), span: x.Span}
		}
		if ok1 && lc.part == "" {
			if _, isConst := rv.(constant); isConst {
				return &column{f: lc.f, name: lc.name, cols: colsOf(lc), span: x.Span}
			}
		}
		return combine(l, x.Op, rv)
	}
	return unknown{why: "a " + x.Op + " that can't be followed"}
}

func colsOf(c *column) []string {
	if len(c.cols) > 0 {
		return c.cols
	}
	return []string{c.name}
}

// combine joins results with arithmetic: a ratio of two sums, a difference.
func combine(l val, op string, rv val) val {
	var out calc
	add := func(v val) bool {
		switch a := v.(type) {
		case aggV:
			out.aggs = append(out.aggs, a)
		case *calc:
			out.aggs = append(out.aggs, a.aggs...)
			out.ops = append(out.ops, a.ops...)
		case constant:
			if !a.isNum {
				return false
			}
		default:
			return false
		}
		return true
	}
	if !add(l) || !add(rv) {
		return unknown{why: "arithmetic on values that can't be followed"}
	}
	if len(out.aggs) == 0 {
		return unknown{why: "arithmetic on numbers only"}
	}
	_, lc := l.(constant)
	_, rc := rv.(constant)
	if !lc && !rc {
		out.ops = append(out.ops, op)
	}
	return &out
}

func (r *reader) compare(x *Compare) val {
	out := &cond{}
	left := x.L
	for i, op := range x.Ops {
		c := r.compareValues(r.eval(left), op, r.eval(x.Rs[i]), x.Span)
		cd, ok := c.(*cond)
		if !ok {
			return c
		}
		if len(x.Ops) == 1 {
			return cd
		}
		out = joinConds(out, cd)
		left = x.Rs[i]
	}
	return out
}

var flipped = map[string]string{"<": ">", ">": "<", "<=": ">=", ">=": "<=", "==": "==", "!=": "!="}

func (r *reader) compareValues(l val, op string, rv val, s Span) val {
	if _, ok := l.(constant); ok {
		if _, isCol := rv.(*column); isCol {
			if f, ok := flipped[op]; ok {
				l, rv, op = rv, l, f
			}
		}
		if _, isFY := rv.(*fiscalCol); isFY {
			if f, ok := flipped[op]; ok {
				l, rv, op = rv, l, f
			}
		}
	}
	switch c := l.(type) {
	case *column:
		k, ok := rv.(constant)
		if !ok {
			if t, isTuple := rv.(tuple); isTuple && (op == "in" || op == "not in") {
				var vals []string
				for _, e := range t {
					ke, ok := e.(constant)
					if !ok {
						return &cond{unclear: "a list of values that can't be read"}
					}
					vals = append(vals, ke.s)
				}
				return &cond{conds: []Cond{{Column: c.name, Part: c.part, Op: op, Values: vals, Fold: c.fold, Span: s}}}
			}
			return &cond{unclear: "a filter on " + c.name + " against a value that can't be worked out"}
		}
		cd := &cond{conds: []Cond{{Column: c.name, Part: c.part, Op: op, Values: []string{k.s}, Fold: c.fold, Span: s}}}
		if c.part == "month" && k.isNum && c.add == 0 {
			cd.month = &monthTest{col: c, op: op, n: int(k.num)}
		}
		if c.part == "" {
			if part := namedPart(c.name); part != "" {
				cd.conds[0].Part = part
			}
		}
		return cd
	case *fiscalCol:
		k, ok := rv.(constant)
		if !ok {
			return &cond{unclear: "a fiscal year compared with a value that can't be worked out"}
		}
		fy := c.fy
		return &cond{conds: []Cond{{Column: c.name, Part: "fiscal-year", Op: op, Values: []string{k.s}, Fiscal: &fy, Span: s}}}
	case unknown:
		return &cond{unclear: c.why}
	}
	return unknown{why: "a comparison that can't be followed"}
}

// namedPart reads a column's name for the date part it holds, for columns
// worked out before the code shown: FY, Year, Quarter.
func namedPart(name string) string {
	n := strings.ToLower(strings.NewReplacer("_", "", " ", "").Replace(name))
	switch n {
	case "fy", "fiscalyear", "fyear", "finyear", "financialyear":
		return "fiscal-year"
	case "year", "calendaryear", "orderyear":
		return "year"
	case "quarter", "calendarquarter", "orderquarter":
		return "quarter"
	case "month", "monthnum", "monthnumber":
		return "month"
	}
	return ""
}

func (r *reader) queryString(f *frame, s *Str) (*cond, error) {
	toks, err := lex(s.V)
	if err != nil {
		return nil, fmt.Errorf(".query() string isn't valid: %w", err)
	}
	p := &parser{toks: toks}
	var n Node
	err = func() (err error) {
		defer func() {
			if rec := recover(); rec != nil {
				pe, ok := rec.(*ParseError)
				if !ok {
					panic(rec)
				}
				err = pe
			}
		}()
		n = p.test()
		return nil
	}()
	if err != nil {
		return nil, err
	}
	// Inside .query(), bare names are columns and @names are variables.
	sub := &reader{env: map[string]val{}}
	for k, v := range r.env {
		sub.env["@"+k] = v
	}
	cv := sub.queryEval(f, n, s.Start+1)
	cd, ok := cv.(*cond)
	if !ok {
		return nil, fmt.Errorf(".query() string isn't a filter")
	}
	return cd, nil
}

// queryEval evaluates a .query() expression with names read as columns of f.
func (r *reader) queryEval(f *frame, n Node, offset int) val {
	shift := func(s Span) Span { return Span{s.Start + offset, s.End + offset} }
	switch x := n.(type) {
	case *Name:
		return f.col(x.ID, shift(x.Span))
	case *Compare:
		out := &cond{}
		left := r.queryEval(f, x.L, offset)
		for i, op := range x.Ops {
			right := r.queryEval(f, x.Rs[i], offset)
			cd, ok := r.compareValues(left, op, right, shift(x.Span)).(*cond)
			if !ok {
				return unknown{why: "a .query() comparison that can't be followed"}
			}
			out = joinConds(out, cd)
			left = right
		}
		return out
	case *BoolOp:
		if x.Op == "or" {
			return &cond{unclear: "filters are joined with or"}
		}
		out := &cond{}
		for _, e := range x.Xs {
			c, ok := r.queryEval(f, e, offset).(*cond)
			if !ok {
				return unknown{why: "a .query() and of values that aren't filters"}
			}
			out = joinConds(out, c)
		}
		return out
	case *Bin:
		if x.Op == "&" {
			return r.queryEval(f, &BoolOp{Span: x.Span, Op: "and", Xs: []Node{x.L, x.R}}, offset)
		}
	case *Attr:
		v := r.queryEval(f, x.X, offset)
		return r.attr(v, x)
	case *Call:
		if a, ok := x.Fn.(*Attr); ok {
			if col, ok := r.queryEval(f, a.X, offset).(*column); ok {
				return r.columnMethod(col, a.Name, x)
			}
		}
	}
	return r.eval(n)
}

func (r *reader) build(answer val) (*Query, error) {
	var aggs []aggV
	var ops []string
	var why string
	var walk func(v val)
	walk = func(v val) {
		switch x := v.(type) {
		case aggV:
			aggs = append(aggs, x)
		case *calc:
			aggs = append(aggs, x.aggs...)
			ops = append(ops, x.ops...)
		case tuple:
			for _, e := range x {
				walk(e)
			}
		case unknown:
			if why == "" {
				why = x.why
			}
		case *frame, *column:
			if why == "" {
				why = "the answer is rows, not a number"
			}
		}
	}
	walk(answer)
	if len(aggs) == 0 {
		if why == "" {
			return nil, ErrNoAnswer
		}
		return nil, &Unreadable{Reason: why}
	}
	q := &Query{}
	seenCond := map[string]bool{}
	seenSrc := map[string]bool{}
	for _, a := range aggs {
		if a.f == nil {
			continue
		}
		if a.f.unclear != "" {
			return nil, &Unreadable{Reason: a.f.unclear}
		}
		col := a.col
		q.Aggs = append(q.Aggs, Agg{Fn: a.fn, Column: col, Span: a.span})
		for _, s := range a.f.src {
			if !seenSrc[s] {
				seenSrc[s] = true
				q.Sources = append(q.Sources, s)
			}
		}
		for _, c := range a.f.conds {
			k := fmt.Sprintf("%s|%s|%s|%v|%d", c.Column, c.Part, c.Op, c.Values, c.Span.Start)
			if !seenCond[k] {
				seenCond[k] = true
				q.Filters = append(q.Filters, c)
			}
		}
		if len(a.f.groups) > 0 && q.GroupBy == nil {
			q.GroupBy = a.f.groups
		}
		if a.f.resample != "" {
			q.Resample = a.f.resample
		}
		if a.top > 0 {
			q.Top = a.top
		} else if a.f.top > 0 {
			q.Top = a.f.top
		}
	}
	switch {
	case len(ops) == 0:
	case allSame(ops):
		q.Op = ops[0]
	default:
		q.Op = "mixed"
	}
	if !distinct(q.Aggs) {
		q.Op = ""
	}
	return q, nil
}

func allSame(xs []string) bool {
	for _, x := range xs[1:] {
		if x != xs[0] {
			return false
		}
	}
	return true
}

// distinct reports whether there's more than one aggregation.
func distinct(aggs []Agg) bool { return len(aggs) > 1 }

// Period is the span of dates a query covers, both ends included.
type Period struct {
	From, To time.Time
	// FiscalYear is set when the code filters on a fiscal year: its label,
	// like "2026". From and To are only known when the code shows how the
	// fiscal year was worked out.
	FiscalYear string
	Known      bool // From and To are known
	Spans      []Span
}

// Period works out which dates the query's filters cover. ok is false when
// the query doesn't filter on dates, or does so in a way that doesn't make
// one span of dates.
func (q *Query) Period() (Period, bool) {
	var p Period
	var from, to time.Time
	var year, quarter, month int
	any := false
	for _, c := range q.Filters {
		if len(c.Values) != 1 {
			if c.Part != "" || isDateValue(c.Values) {
				return Period{}, false
			}
			continue
		}
		v := c.Values[0]
		switch c.Part {
		case "fiscal-year":
			if c.Op != "==" {
				return Period{}, false
			}
			p.FiscalYear = strings.TrimPrefix(strings.ToUpper(v), "FY")
			p.Spans = append(p.Spans, c.Span)
			any = true
			if c.Fiscal != nil {
				label, err := strconv.Atoi(p.FiscalYear)
				if err != nil {
					return Period{}, false
				}
				f, t := c.Fiscal.span(label)
				from, to = narrow(from, to, f, t)
			}
			continue
		case "year", "quarter", "month":
			n, ok := partNumber(c.Part, v)
			if !ok || c.Op != "==" {
				return Period{}, false
			}
			switch c.Part {
			case "year":
				year = n
			case "quarter":
				quarter = n
			case "month":
				month = n
			}
			p.Spans = append(p.Spans, c.Span)
			any = true
			continue
		}
		d, ok := parseDate(v)
		if !ok {
			continue
		}
		any = true
		p.Spans = append(p.Spans, c.Span)
		switch c.Op {
		case ">=":
			from, to = narrow(from, to, d, time.Time{})
		case ">":
			from, to = narrow(from, to, d.AddDate(0, 0, 1), time.Time{})
		case "<=":
			from, to = narrow(from, to, time.Time{}, d)
		case "<":
			from, to = narrow(from, to, time.Time{}, d.AddDate(0, 0, -1))
		case "==":
			from, to = narrow(from, to, d, d)
		default:
			return Period{}, false
		}
	}
	if !any {
		return Period{}, false
	}
	if year != 0 {
		f, t := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
		if quarter != 0 {
			f = time.Date(year, time.Month(3*quarter-2), 1, 0, 0, 0, 0, time.UTC)
			t = f.AddDate(0, 3, -1)
		}
		if month != 0 {
			f = time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
			t = f.AddDate(0, 1, -1)
		}
		from, to = narrow(from, to, f, t)
	} else if quarter != 0 || month != 0 {
		return Period{}, false // a quarter or month with no year
	}
	if !from.IsZero() && !to.IsZero() {
		if to.Before(from) {
			return Period{}, false
		}
		p.From, p.To, p.Known = from, to, true
	} else if p.FiscalYear == "" {
		return Period{}, false // open-ended
	}
	return p, true
}

// span is the first and last day of the fiscal year with this label.
func (fy FiscalYear) span(label int) (time.Time, time.Time) {
	if fy.StartMonth <= 1 {
		y := label - fy.Offset
		return time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(y, 12, 31, 0, 0, 0, 0, time.UTC)
	}
	startYear := label - fy.Offset // the calendar year of its first month
	from := time.Date(startYear, time.Month(fy.StartMonth), 1, 0, 0, 0, 0, time.UTC)
	return from, from.AddDate(1, 0, -1)
}

func narrow(from, to, f, t time.Time) (time.Time, time.Time) {
	if !f.IsZero() && (from.IsZero() || f.After(from)) {
		from = f
	}
	if !t.IsZero() && (to.IsZero() || t.Before(to)) {
		to = t
	}
	return from, to
}

func partNumber(part, v string) (int, bool) {
	v = strings.TrimSpace(v)
	if part == "quarter" {
		v = strings.TrimPrefix(strings.ToUpper(v), "Q")
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, false
	}
	switch part {
	case "quarter":
		return n, n >= 1 && n <= 4
	case "month":
		return n, n >= 1 && n <= 12
	}
	return n, n > 1900 && n < 3000
}

func isDateValue(vs []string) bool {
	for _, v := range vs {
		if _, ok := parseDate(v); ok {
			return true
		}
	}
	return false
}

var dateLayouts = []string{"2006-01-02", "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006/01/02", "2006-01"}

func parseDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, l := range dateLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), true
		}
	}
	return time.Time{}, false
}

// Label names a period for people: "Q2 2026", "June 2026", "calendar 2026",
// "fiscal 2026", or "1 Apr 2026 to 15 May 2026".
func (p Period) Label() string {
	if p.FiscalYear != "" {
		return "fiscal " + p.FiscalYear
	}
	if !p.Known {
		return ""
	}
	return RangeLabel(p.From, p.To)
}

// RangeLabel names a span of dates the way people say it.
func RangeLabel(from, to time.Time) string {
	end := func(t time.Time) bool { return t.AddDate(0, 0, 1).Day() == 1 }
	if from.Day() == 1 && end(to) {
		months := (to.Year()-from.Year())*12 + int(to.Month()) - int(from.Month()) + 1
		switch {
		case months == 12 && from.Month() == 1:
			return fmt.Sprintf("calendar %d", from.Year())
		case months == 3 && (int(from.Month())-1)%3 == 0:
			return fmt.Sprintf("Q%d %d", (int(from.Month())-1)/3+1, from.Year())
		case months == 1:
			return from.Format("January 2006")
		}
		if from.Year() == to.Year() {
			return from.Format("January") + " to " + to.Format("January 2006")
		}
		return from.Format("January 2006") + " to " + to.Format("January 2006")
	}
	return from.Format("2 Jan 2006") + " to " + to.Format("2 Jan 2006")
}
