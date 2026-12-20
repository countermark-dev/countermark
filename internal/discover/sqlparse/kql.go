// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlparse

import (
	"fmt"
	"regexp"
	"strings"
)

// ParseKQL reads one KQL query into the same tree Parse gives for SQL, so
// discovery reads stored functions, materialized views and query history
// on Kusto the way it reads views and history on a SQL database.
//
// It reads let statements with a scalar value, then one pipeline: a table,
// where filters, lookups and joins of kind inner or leftouter, and one
// summarize (or count) with its aggregates and by columns, bin() on the
// date among them. Operators after the summarize that only sort, cut or
// show the result are passed over. Anything else returns ErrUnsupported,
// and the caller counts it as skipped. It never guesses.
func ParseKQL(q string) (*Select, error) {
	toks, err := kqlLex(q)
	if err != nil {
		return nil, err
	}
	p := &kparser{src: q, t: toks, lets: map[string]Expr{}}
	for p.isWord("let") {
		p.next()
		name, ok := p.name()
		if !ok {
			return nil, p.unsupported("a let without a name")
		}
		if !p.op("=") {
			return nil, p.unsupported("a let without =")
		}
		e, err := p.expr()
		if err != nil {
			return nil, err
		}
		if !p.op(";") {
			return nil, p.unsupported("a let that isn't one value")
		}
		if containsAgg(e) {
			return nil, p.unsupported("a let with an aggregate")
		}
		p.lets[name] = e
	}
	s, err := p.pipeline(false)
	if err != nil {
		return nil, err
	}
	p.op(";")
	if p.peek().kind != tEOF {
		return nil, p.unsupported("more after the query")
	}
	// A grouping function only groups rows: bin() in by. Anywhere else it
	// could change which rows count.
	where := []Expr{s.Where}
	for _, it := range s.Items {
		Walk(it.Expr, func(e Expr) {
			if a, ok := e.(Agg); ok {
				where = append(where, a.Arg)
			}
		})
	}
	for _, j := range s.Joins {
		where = append(where, j.On)
	}
	for _, e := range where {
		bad := ""
		Walk(e, func(x Expr) {
			if c, ok := x.(Call); ok && kqlGrouping[c.Name] {
				bad = c.Name
			}
		})
		if bad != "" {
			return nil, p.unsupported("the function " + strings.ToLower(bad) + " outside by")
		}
	}
	if containsAgg(s.Where) {
		return nil, p.unsupported("an aggregate in a filter")
	}
	return s, nil
}

// kqlGrouping are functions read only in by: they put rows in groups,
// like bin(OrderDate, 1d).
var kqlGrouping = map[string]bool{"BIN": true, "BIN_AT": true, "FLOOR": true, "STARTOFDAY": true, "STARTOFWEEK": true,
	"STARTOFMONTH": true, "STARTOFYEAR": true, "BIN_AUTO": true, "ENDOFDAY": true, "ENDOFWEEK": true,
	"ENDOFMONTH": true, "ENDOFYEAR": true, "GETYEAR": true, "GETMONTH": true, "DAYOFWEEK": true, "MONTHOFYEAR": true}

// hyphenated are KQL operators written with a dash, read as one word.
var hyphenated = map[string]bool{"project-away": true, "project-keep": true, "project-rename": true, "project-reorder": true,
	"mv-expand": true, "mv-apply": true, "make-series": true, "top-nested": true, "top-hitters": true, "parse-where": true,
	"parse-kv": true, "partition-by": true}

// kqlLex splits a KQL query into tokens. Comments are dropped. Each token
// keeps where it starts and ends in the text.
func kqlLex(q string) ([]token, error) {
	var out []token
	b := []byte(q)
	n := len(b)
	str := func(i int, verbatim bool) (string, int, error) {
		quote := b[i]
		var s strings.Builder
		for j := i + 1; j < n; j++ {
			c := b[j]
			switch {
			case !verbatim && c == '\\':
				if j+1 >= n {
					return "", 0, fmt.Errorf("%w: a quote isn't closed", ErrUnsupported)
				}
				j++
				switch b[j] {
				case 'n':
					s.WriteByte('\n')
				case 't':
					s.WriteByte('\t')
				case 'r':
					s.WriteByte('\r')
				case '\\', '\'', '"':
					s.WriteByte(b[j])
				default:
					return "", 0, fmt.Errorf("%w: an escape Countermark doesn't read", ErrUnsupported)
				}
			case c == quote:
				if verbatim && j+1 < n && b[j+1] == quote {
					s.WriteByte(c)
					j++
					continue
				}
				return s.String(), j + 1, nil
			case !verbatim && (c == '\n' || c == '\r'):
				return "", 0, fmt.Errorf("%w: a string isn't closed on its line", ErrUnsupported)
			default:
				s.WriteByte(c)
			}
		}
		return "", 0, fmt.Errorf("%w: a quote isn't closed", ErrUnsupported)
	}
	for i := 0; i < n; {
		if len(out) > maxTokens {
			return nil, fmt.Errorf("%w: too long", ErrUnsupported)
		}
		c := b[i]
		start := i
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '/' && i+1 < n && b[i+1] == '/':
			for i < n && b[i] != '\n' {
				i++
			}
		case c == '\'' || c == '"':
			s, j, err := str(i, false)
			if err != nil {
				return nil, err
			}
			out = append(out, token{kind: tString, text: s, pos: start, end: j})
			i = j
		case c == '@' && i+1 < n && (b[i+1] == '\'' || b[i+1] == '"'):
			s, j, err := str(i+1, true)
			if err != nil {
				return nil, err
			}
			out = append(out, token{kind: tString, text: s, pos: start, end: j})
			i = j
		case c == '[' && i+1 < n && (b[i+1] == '\'' || b[i+1] == '"'):
			s, j, err := str(i+1, false)
			if err != nil {
				return nil, err
			}
			if j >= n || b[j] != ']' || s == "" {
				return nil, fmt.Errorf("%w: a quoted name isn't closed", ErrUnsupported)
			}
			out = append(out, token{kind: tQuoted, text: s, pos: start, end: j + 1})
			i = j + 1
		case c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			j := i + 1
			for j < n && (b[j] == '_' || b[j] == '$' || b[j] >= 'a' && b[j] <= 'z' || b[j] >= 'A' && b[j] <= 'Z' || b[j] >= '0' && b[j] <= '9') {
				j++
			}
			// project-away and the like are one word.
			for j+1 < n && b[j] == '-' && (b[j+1] >= 'a' && b[j+1] <= 'z') {
				k := j + 1
				for k < n && (b[k] >= 'a' && b[k] <= 'z' || b[k] == '_') {
					k++
				}
				if !hyphenated[strings.ToLower(q[i:k])] {
					break
				}
				j = k
			}
			w := q[i:j]
			if (w == "h" || w == "H") && j < n && (b[j] == '\'' || b[j] == '"' || b[j] == '@') {
				return nil, fmt.Errorf("%w: an obfuscated string", ErrUnsupported)
			}
			out = append(out, token{kind: tIdent, text: w, up: strings.ToUpper(w), pos: start, end: j})
			i = j
		case c >= '0' && c <= '9':
			j := i + 1
			for j < n && (b[j] >= '0' && b[j] <= '9' || b[j] == '.' && j+1 < n && b[j+1] >= '0' && b[j+1] <= '9') {
				j++
			}
			if j < n && (b[j] == 'e' || b[j] == 'E') && j+1 < n && (b[j+1] >= '0' && b[j+1] <= '9' || (b[j+1] == '+' || b[j+1] == '-') && j+2 < n && b[j+2] >= '0' && b[j+2] <= '9') {
				j += 2
				for j < n && b[j] >= '0' && b[j] <= '9' {
					j++
				}
			}
			// A timespan: 1d, 30m, 100ms.
			for j < n && (b[j] >= 'a' && b[j] <= 'z' || b[j] >= 'A' && b[j] <= 'Z') {
				j++
			}
			out = append(out, token{kind: tNumber, text: q[i:j], pos: start, end: j})
			i = j
		case c >= 0x80 || c < 0x20:
			return nil, fmt.Errorf("%w: a character outside plain ASCII outside quotes", ErrUnsupported)
		default:
			p := string(c)
			if i+1 < n {
				switch two := q[i : i+2]; two {
				case "==", "!=", "<>", "<=", ">=", "=~", "!~", "..":
					p = two
				}
			}
			switch p {
			case "=", "<", ">", "+", "-", "*", "/", "%", "(", ")", ",", ".", ";", "|", "!", "{", "}", "[", "]", ":",
				"==", "!=", "<>", "<=", ">=", "=~", "!~", "..":
			default:
				return nil, fmt.Errorf("%w: the character %q", ErrUnsupported, c)
			}
			out = append(out, token{kind: tOp, text: p, pos: start, end: i + len(p)})
			i += len(p)
		}
	}
	return append(out, token{kind: tEOF, pos: n, end: n}), nil
}

type kparser struct {
	src   string
	t     []token
	i     int
	depth int
	lets  map[string]Expr
}

func (p *kparser) peek() token { return p.t[p.i] }

func (p *kparser) peekAt(k int) token { return p.t[min(p.i+k, len(p.t)-1)] }

func (p *kparser) next() token {
	t := p.t[p.i]
	if t.kind != tEOF {
		p.i++
	}
	return t
}

func (p *kparser) unsupported(what string) error { return fmt.Errorf("%w: %s", ErrUnsupported, what) }

func (p *kparser) op(o string) bool {
	if t := p.peek(); t.kind == tOp && t.text == o {
		p.i++
		return true
	}
	return false
}

func (p *kparser) isOp(o string) bool { t := p.peek(); return t.kind == tOp && t.text == o }

// isWord says whether the next token is the keyword w. KQL keywords are
// lower case.
func (p *kparser) isWord(w string) bool { t := p.peek(); return t.kind == tIdent && t.text == w }

func (p *kparser) word(w string) bool {
	if p.isWord(w) {
		p.i++
		return true
	}
	return false
}

// name reads a plain or quoted name.
func (p *kparser) name() (string, bool) {
	t := p.peek()
	if t.kind == tIdent || t.kind == tQuoted {
		p.i++
		return t.text, true
	}
	return "", false
}

func (p *kparser) enter() error {
	p.depth++
	if p.depth > maxDepth {
		return p.unsupported("nested too deep")
	}
	return nil
}

// source reads what a pipeline starts from: a table, database("x").Table
// or a stored function called with no arguments.
func (p *kparser) source() (string, error) {
	if p.isWord("database") && p.peekAt(1).kind == tOp && p.peekAt(1).text == "(" {
		p.next()
		p.next()
		db := p.next()
		if db.kind != tString || !p.op(")") || !p.op(".") {
			return "", p.unsupported("a database() Countermark can't read")
		}
		t, ok := p.name()
		if !ok {
			return "", p.unsupported("a database() without a table")
		}
		return db.text + "." + t, nil
	}
	t := p.peek()
	switch {
	case t.kind == tQuoted:
		p.next()
		return t.text, nil
	case t.kind == tIdent && !kqlNotTables[t.text]:
		p.next()
		if p.isOp("(") {
			p.next()
			if !p.op(")") {
				return "", p.unsupported("a function with arguments as the source")
			}
		}
		if p.isOp(".") {
			return "", p.unsupported("a dotted source")
		}
		return t.text, nil
	}
	return "", p.unsupported("a pipeline that doesn't start with a table")
}

// kqlNotTables are words that start a query but aren't a table.
var kqlNotTables = map[string]bool{"print": true, "datatable": true, "range": true, "union": true, "find": true,
	"search": true, "evaluate": true, "externaldata": true, "materialize": true, "let": true, "cluster": true,
	"external_table": true, "toscalar": true, "view": true}

// pipeline reads a table and the operators after it. sub is set for the
// right side of a join, which may only filter and pick columns.
func (p *kparser) pipeline(sub bool) (*Select, error) {
	name, err := p.source()
	if err != nil {
		return nil, err
	}
	s := &Select{From: Table{Name: name}}
	summarized := false
	for p.op("|") {
		t := p.next()
		if t.kind != tIdent {
			return nil, p.unsupported("an operator Countermark doesn't read")
		}
		w := t.text
		switch {
		case w == "where" || w == "filter":
			if summarized {
				return nil, p.unsupported("a filter after summarize")
			}
			e, err := p.expr()
			if err != nil {
				return nil, err
			}
			if s.Where == nil {
				s.Where = e
			} else {
				s.Where = Bin{Op: "AND", L: s.Where, R: e}
			}
		case w == "summarize" && !sub:
			if summarized {
				return nil, p.unsupported("a second summarize")
			}
			if err := p.summarize(s); err != nil {
				return nil, err
			}
			summarized = true
		case w == "count" && !sub:
			if summarized {
				return nil, p.unsupported("count after summarize")
			}
			s.Items = []Item{{Expr: Agg{Func: "COUNT", Star: true}, Alias: "Count"}}
			summarized = true
		case w == "project" || w == "project-away" || w == "project-keep" || w == "project-reorder":
			if summarized {
				p.skipStep()
				continue
			}
			// Before summarize, a plain list of columns changes no rows.
			for {
				if _, ok := p.name(); !ok {
					return nil, p.unsupported("a project that computes columns")
				}
				if p.isOp("=") {
					return nil, p.unsupported("a project that renames or computes columns")
				}
				if !p.op(",") {
					break
				}
			}
		case w == "sort" || w == "order" || w == "serialize":
			p.skipStep() // order changes no sum
		case (w == "take" || w == "limit" || w == "top" || w == "render" || w == "as" || w == "extend" ||
			w == "project-rename") && summarized:
			p.skipStep()
		case (w == "lookup" || w == "join") && !sub:
			if summarized {
				return nil, p.unsupported("a join after summarize")
			}
			j, err := p.join(w, s)
			if err != nil {
				return nil, err
			}
			s.Joins = append(s.Joins, j)
		default:
			return nil, p.unsupported("the operator " + w)
		}
	}
	return s, nil
}

// skipStep passes over an operator's arguments, to the next | outside
// brackets.
func (p *kparser) skipStep() {
	depth := 0
	for {
		t := p.peek()
		if t.kind == tEOF || depth == 0 && t.kind == tOp && (t.text == "|" || t.text == ";" || t.text == ")") {
			return
		}
		if t.kind == tOp {
			switch t.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
		}
		p.next()
	}
}

// hints passes over hint.name = value pairs.
func (p *kparser) hints() {
	for p.isWord("hint") && p.peekAt(1).kind == tOp && p.peekAt(1).text == "." && p.peekAt(2).kind == tIdent &&
		p.peekAt(3).kind == tOp && p.peekAt(3).text == "=" {
		p.i += 5
	}
}

// summarize reads [alias =] aggregate, ... [by [alias =] expr, ...]. The by
// columns come first in Items, as a SELECT lists them.
func (p *kparser) summarize(s *Select) error {
	p.hints()
	var aggs []Item
	if !p.isWord("by") {
		for {
			it, err := p.item()
			if err != nil {
				return err
			}
			if !containsAgg(it.Expr) {
				return p.unsupported("a summarize item with no aggregate")
			}
			aggs = append(aggs, it)
			if !p.op(",") {
				break
			}
		}
	}
	var groups []Item
	if p.word("by") {
		for {
			it, err := p.item()
			if err != nil {
				return err
			}
			if containsAgg(it.Expr) {
				return p.unsupported("an aggregate in by")
			}
			groups = append(groups, it)
			s.GroupBy = append(s.GroupBy, it.Expr)
			if !p.op(",") {
				break
			}
		}
	}
	s.Items = append(groups, aggs...)
	return nil
}

func (p *kparser) item() (Item, error) {
	alias := ""
	if t, eq := p.peek(), p.peekAt(1); (t.kind == tIdent || t.kind == tQuoted) && eq.kind == tOp && eq.text == "=" {
		alias = t.text
		p.i += 2
	}
	e, err := p.expr()
	if err != nil {
		return Item{}, err
	}
	return Item{Expr: e, Alias: alias}, nil
}

// join reads lookup or join, with the right side a table or a pipeline that
// only filters and picks columns, and on columns or $left.a == $right.b.
// A join must say kind=inner or kind=leftouter: KQL's default join keeps
// one row per key of the left side, which changes what is added up.
func (p *kparser) join(op string, s *Select) (Join, error) {
	kind := "LEFT"
	sawKind := false
	for {
		p.hints()
		if p.isWord("kind") {
			p.next()
			if !p.op("=") {
				return Join{}, p.unsupported("kind without =")
			}
			k := p.next()
			switch k.text {
			case "inner":
				kind = "INNER"
			case "leftouter":
				kind = "LEFT"
			default:
				return Join{}, p.unsupported("a join that may drop or repeat rows (kind=" + k.text + ")")
			}
			sawKind = true
			continue
		}
		break
	}
	if op == "join" && !sawKind {
		return Join{}, p.unsupported("a join with no kind, which keeps one row per key")
	}
	var right *Select
	if p.op("(") {
		if err := p.enter(); err != nil {
			return Join{}, err
		}
		r, err := p.pipeline(true)
		p.depth--
		if err != nil {
			return Join{}, err
		}
		if !p.op(")") {
			return Join{}, p.unsupported("a join's right side isn't closed")
		}
		right = r
	} else {
		name, err := p.source()
		if err != nil {
			return Join{}, err
		}
		right = &Select{From: Table{Name: name}}
	}
	if len(right.Joins) > 0 || len(right.Items) > 0 {
		return Join{}, p.unsupported("a join to a pipeline that adds up or joins")
	}
	if !p.word("on") {
		return Join{}, p.unsupported("a join without on")
	}
	left, rref := s.From.Ref(), right.From.Ref()
	var on Expr
	add := func(e Expr) {
		if on == nil {
			on = e
		} else {
			on = Bin{Op: "AND", L: on, R: e}
		}
	}
	for {
		if p.isWord("$left") || p.isWord("$right") {
			a, err := p.side()
			if err != nil {
				return Join{}, err
			}
			if !p.op("==") {
				return Join{}, p.unsupported("a join condition that isn't ==")
			}
			b, err := p.side()
			if err != nil {
				return Join{}, err
			}
			if a.Qual == b.Qual {
				return Join{}, p.unsupported("a join condition on one side")
			}
			l, r := a, b
			if a.Qual == "$right" {
				l, r = b, a
			}
			add(Bin{Op: "=", L: Col{Qual: left, Name: l.Name}, R: Col{Qual: rref, Name: r.Name}})
		} else {
			c, ok := p.name()
			if !ok {
				return Join{}, p.unsupported("a join condition Countermark can't read")
			}
			add(Bin{Op: "=", L: Col{Qual: left, Name: c}, R: Col{Qual: rref, Name: c}})
		}
		if !p.op(",") {
			break
		}
	}
	// A filter on the right side is a condition of the join, as SQL
	// writes it: LEFT JOIN d ON f.k = d.k AND d.current = 1.
	if right.Where != nil {
		add(Map(right.Where, func(e Expr) Expr {
			if c, ok := e.(Col); ok && c.Qual == "" {
				c.Qual = rref
				return c
			}
			return e
		}))
	}
	return Join{Kind: kind, Table: right.From, On: on}, nil
}

func (p *kparser) side() (Col, error) {
	q := p.next()
	if !p.op(".") {
		return Col{}, p.unsupported("a join side without a column")
	}
	c, ok := p.name()
	if !ok {
		return Col{}, p.unsupported("a join side without a column")
	}
	return Col{Qual: q.text, Name: c}, nil
}

func (p *kparser) expr() (Expr, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer func() { p.depth-- }()
	return p.or()
}

func (p *kparser) or() (Expr, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.word("or") {
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		l = Bin{Op: "OR", L: l, R: r}
	}
	return l, nil
}

func (p *kparser) and() (Expr, error) {
	l, err := p.cmp()
	if err != nil {
		return nil, err
	}
	for p.word("and") {
		r, err := p.cmp()
		if err != nil {
			return nil, err
		}
		l = Bin{Op: "AND", L: l, R: r}
	}
	return l, nil
}

var kqlCmp = map[string]string{"==": "=", "!=": "<>", "<>": "<>", "<": "<", ">": ">", "<=": "<=", ">=": ">="}

func (p *kparser) cmp() (Expr, error) {
	l, err := p.add()
	if err != nil {
		return nil, err
	}
	t := p.peek()
	if t.kind == tOp {
		if o, ok := kqlCmp[t.text]; ok {
			p.next()
			r, err := p.add()
			if err != nil {
				return nil, err
			}
			return Bin{Op: o, L: l, R: r}, nil
		}
	}
	not := false
	if p.isOp("!") && p.peekAt(1).kind == tIdent {
		not = true
		p.next()
	}
	switch {
	case p.word("in"):
		if !p.op("(") {
			return nil, p.unsupported("in without a list")
		}
		var list []Expr
		for {
			e, err := p.add()
			if err != nil {
				return nil, err
			}
			list = append(list, e)
			if !p.op(",") {
				break
			}
		}
		if !p.op(")") {
			return nil, p.unsupported("in's list isn't closed")
		}
		return In{X: l, List: list, Not: not}, nil
	case p.word("between"):
		if !p.op("(") {
			return nil, p.unsupported("between without a range")
		}
		lo, err := p.add()
		if err != nil {
			return nil, err
		}
		if !p.op("..") {
			return nil, p.unsupported("between without ..")
		}
		hi, err := p.add()
		if err != nil {
			return nil, err
		}
		if !p.op(")") {
			return nil, p.unsupported("between's range isn't closed")
		}
		return Between{X: l, Lo: lo, Hi: hi, Not: not}, nil
	case not:
		return nil, p.unsupported("the operator !" + p.peek().text)
	}
	if t := p.peek(); t.kind == tIdent && kqlStringOps[t.text] || t.kind == tOp && (t.text == "=~" || t.text == "!~") {
		return nil, p.unsupported("the operator " + t.text + ", which compares text in a way SQL doesn't")
	}
	return l, nil
}

var kqlStringOps = map[string]bool{"has": true, "contains": true, "startswith": true, "endswith": true, "matches": true,
	"has_any": true, "has_all": true, "hasprefix": true, "hassuffix": true, "has_cs": true, "contains_cs": true,
	"startswith_cs": true, "endswith_cs": true, "in~": true, "like": true}

func (p *kparser) add() (Expr, error) {
	l, err := p.mul()
	if err != nil {
		return nil, err
	}
	for p.isOp("+") || p.isOp("-") {
		o := p.next().text
		r, err := p.mul()
		if err != nil {
			return nil, err
		}
		l = Bin{Op: o, L: l, R: r}
	}
	return l, nil
}

func (p *kparser) mul() (Expr, error) {
	l, err := p.unary()
	if err != nil {
		return nil, err
	}
	for p.isOp("*") || p.isOp("/") || p.isOp("%") {
		o := p.next().text
		r, err := p.unary()
		if err != nil {
			return nil, err
		}
		l = Bin{Op: o, L: l, R: r}
	}
	return l, nil
}

func (p *kparser) unary() (Expr, error) {
	if p.op("-") {
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer func() { p.depth-- }()
		x, err := p.unary()
		if err != nil {
			return nil, err
		}
		if l, ok := x.(Lit); ok && l.Kind == "number" && !strings.HasPrefix(l.Text, "-") {
			return Lit{Kind: "number", Text: "-" + l.Text}, nil
		}
		return Neg{X: x}, nil
	}
	return p.primary()
}

var kqlCasts = map[string]string{"tostring": "VARCHAR", "todouble": "DOUBLE PRECISION", "toreal": "DOUBLE PRECISION",
	"tolong": "BIGINT", "toint": "INTEGER", "todecimal": "DECIMAL"}

var kqlCalls = map[string]string{"tolower": "LOWER", "toupper": "UPPER", "coalesce": "COALESCE", "abs": "ABS", "round": "ROUND"}

var kqlAggs = map[string]string{"sum": "SUM", "avg": "AVG", "min": "MIN", "max": "MAX"}

func (p *kparser) primary() (Expr, error) {
	t := p.next()
	switch t.kind {
	case tNumber:
		// A timespan, like 1d, is kept as written: it's only read as an
		// argument of bin() or ago().
		return Lit{Kind: "number", Text: t.text}, nil
	case tString:
		s := t.text
		// Juxtaposed strings are one string.
		for p.peek().kind == tString {
			s += p.next().text
		}
		return Lit{Kind: "string", Text: s}, nil
	case tQuoted:
		return Col{Name: t.text}, nil
	case tOp:
		if t.text == "(" {
			e, err := p.expr()
			if err != nil {
				return nil, err
			}
			if !p.op(")") {
				return nil, p.unsupported("a bracket isn't closed")
			}
			return e, nil
		}
		return nil, p.unsupported("unexpected " + t.text)
	case tIdent:
	default:
		return nil, p.unsupported("the end of the query too soon")
	}
	w := t.text
	switch w {
	case "true", "false":
		return Lit{Kind: "bool", Text: w}, nil
	}
	if !p.isOp("(") {
		if p.isOp(".") {
			return nil, p.unsupported("a dotted name")
		}
		if e, ok := p.lets[w]; ok {
			return e, nil
		}
		if strings.HasPrefix(w, "$") {
			return nil, p.unsupported("the name " + w)
		}
		return Col{Name: w}, nil
	}
	p.next() // (
	if w == "datetime" {
		// The text up to ) is the date, like 2025-01-01 or 2025-01-01 10:30.
		start := p.peek().pos
		for !p.isOp(")") {
			if p.peek().kind == tEOF {
				return nil, p.unsupported("datetime( isn't closed")
			}
			p.next()
		}
		end := p.peek().pos
		p.next()
		d := strings.TrimSpace(p.src[start:end])
		if !dateLikeKQL.MatchString(d) {
			return nil, p.unsupported("a datetime Countermark can't read")
		}
		return Lit{Kind: "date", Text: d}, nil
	}
	args, star, err := p.args()
	if err != nil {
		return nil, err
	}
	if star {
		return nil, p.unsupported("* as an argument")
	}
	n := len(args)
	switch {
	case w == "ago" || w == "now":
		return Lit{Kind: "param", Text: "?"}, nil
	case kqlGrouping[strings.ToUpper(w)]:
		// startofmonth(now()) is a moment; startofmonth(OrderDate) groups.
		for _, a := range args {
			if l, ok := a.(Lit); ok && l.Kind == "param" {
				return l, nil
			}
		}
		return Call{Name: strings.ToUpper(w), Args: args}, nil
	case (w == "isnull" || w == "isempty") && n == 1:
		return IsNull{X: args[0]}, nil
	case (w == "isnotnull" || w == "isnotempty") && n == 1:
		return IsNull{X: args[0], Not: true}, nil
	case w == "not" && n == 1:
		return Not{X: args[0]}, nil
	case kqlCasts[w] != "" && n == 1:
		return Cast{X: args[0], Type: kqlCasts[w]}, nil
	case kqlCalls[w] != "" && n >= 1:
		return Call{Name: kqlCalls[w], Args: args}, nil
	case (w == "iff" || w == "iif") && n == 3:
		return Case{Whens: [][2]Expr{{args[0], args[1]}}, Else: args[2]}, nil
	case w == "case" && n >= 3 && n%2 == 1:
		c := Case{Else: args[n-1]}
		for i := 0; i+1 < n-1; i += 2 {
			c.Whens = append(c.Whens, [2]Expr{args[i], args[i+1]})
		}
		return c, nil
	case w == "count" && n == 0:
		return Agg{Func: "COUNT", Star: true}, nil
	case kqlAggs[w] != "" && n == 1:
		return p.agg(Agg{Func: kqlAggs[w], Arg: args[0]})
	case w == "countif" && n == 1:
		return p.agg(Agg{Func: "COUNT", Arg: Case{Whens: [][2]Expr{{args[0], Lit{Kind: "number", Text: "1"}}}}})
	case (w == "sumif" || w == "avgif") && n == 2:
		return p.agg(Agg{Func: strings.ToUpper(strings.TrimSuffix(w, "if")), Arg: Case{Whens: [][2]Expr{{args[1], args[0]}}}})
	case (w == "dcount" && (n == 1 || n == 2)) || (w == "count_distinct" && n == 1):
		return p.agg(Agg{Func: "COUNT", Distinct: true, Arg: args[0]})
	}
	return nil, p.unsupported("the function " + w)
}

var dateLikeKQL = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([ T][0-9:.]+Z?)?$`)

// agg refuses an aggregate inside another.
func (p *kparser) agg(a Agg) (Expr, error) {
	if containsAgg(a.Arg) {
		return nil, p.unsupported("an aggregate inside an aggregate")
	}
	return a, nil
}

func (p *kparser) args() ([]Expr, bool, error) {
	if p.op(")") {
		return nil, false, nil
	}
	if p.isOp("*") && p.peekAt(1).kind == tOp && p.peekAt(1).text == ")" {
		p.i += 2
		return nil, true, nil
	}
	var out []Expr
	for {
		e, err := p.expr()
		if err != nil {
			return nil, false, err
		}
		out = append(out, e)
		if p.op(")") {
			return out, false, nil
		}
		if !p.op(",") {
			return nil, false, p.unsupported("a call's arguments aren't closed")
		}
	}
}

// RenderKQL writes e as KQL for one table: column names go through quote,
// text is written as a KQL string, = as ==, and IS NULL as isempty(). It
// fails for anything KQL can't say the same way: LIKE, a parameter, or a
// function with no KQL twin.
func RenderKQL(e Expr, quote func(string) string) (string, error) {
	r := func(x Expr) (string, error) { return RenderKQL(x, quote) }
	switch x := e.(type) {
	case nil:
		return "", nil
	case Col:
		if x.Name == "*" {
			return "", fmt.Errorf("* can't be written in KQL")
		}
		return quote(x.Name), nil
	case Lit:
		switch x.Kind {
		case "string":
			return kqlString(x.Text), nil
		case "number":
			return x.Text, nil
		case "bool":
			return strings.ToLower(x.Text), nil
		case "date":
			return "datetime(" + x.Text + ")", nil
		}
		return "", fmt.Errorf("%s can't be written in KQL", x.String())
	case Agg:
		if x.Star {
			if x.Func != "COUNT" {
				return "", fmt.Errorf("%s can't be written in KQL", x.String())
			}
			return "count()", nil
		}
		a, err := r(x.Arg)
		if err != nil {
			return "", err
		}
		switch {
		case x.Func == "COUNT" && x.Distinct:
			return "count_distinct(" + a + ")", nil
		case x.Distinct:
			return "", fmt.Errorf("%s can't be written in KQL", x.String())
		case x.Func == "COUNT":
			return "countif(isnotnull(" + a + "))", nil
		case x.Func == "SUM" || x.Func == "AVG" || x.Func == "MIN" || x.Func == "MAX":
			return strings.ToLower(x.Func) + "(" + a + ")", nil
		}
		return "", fmt.Errorf("%s can't be written in KQL", x.Func)
	case Call:
		var fn string
		for k, v := range kqlCalls {
			if v == strings.ToUpper(x.Name) {
				fn = k
			}
		}
		if fn == "" {
			return "", fmt.Errorf("the function %s can't be written in KQL", x.Name)
		}
		parts := make([]string, len(x.Args))
		for i, a := range x.Args {
			s, err := r(a)
			if err != nil {
				return "", err
			}
			parts[i] = s
		}
		return fn + "(" + strings.Join(parts, ", ") + ")", nil
	case Bin:
		var op string
		switch x.Op {
		case "=":
			op = "=="
		case "<>":
			op = "!="
		case "AND", "OR":
			op = strings.ToLower(x.Op)
		case "<", ">", "<=", ">=", "+", "-", "*", "/", "%":
			op = x.Op
		default:
			return "", fmt.Errorf("%s can't be written in KQL", x.Op)
		}
		l, err := r(x.L)
		if err != nil {
			return "", err
		}
		rr, err := r(x.R)
		if err != nil {
			return "", err
		}
		if b, ok := x.L.(Bin); ok && prec(b.Op) < prec(x.Op) {
			l = "(" + l + ")"
		}
		if b, ok := x.R.(Bin); ok && prec(b.Op) <= prec(x.Op) {
			rr = "(" + rr + ")"
		}
		return l + " " + op + " " + rr, nil
	case Not:
		s, err := r(x.X)
		if err != nil {
			return "", err
		}
		return "not(" + s + ")", nil
	case Neg:
		s, err := r(x.X)
		if err != nil {
			return "", err
		}
		return "-(" + s + ")", nil
	case IsNull:
		s, err := r(x.X)
		if err != nil {
			return "", err
		}
		if x.Not {
			return "isnotempty(" + s + ")", nil
		}
		return "isempty(" + s + ")", nil
	case In:
		s, err := r(x.X)
		if err != nil {
			return "", err
		}
		parts := make([]string, len(x.List))
		for i, a := range x.List {
			if parts[i], err = r(a); err != nil {
				return "", err
			}
		}
		op := " in ("
		if x.Not {
			op = " !in ("
		}
		return s + op + strings.Join(parts, ", ") + ")", nil
	case Between:
		s, err := r(x.X)
		if err != nil {
			return "", err
		}
		lo, err := r(x.Lo)
		if err != nil {
			return "", err
		}
		hi, err := r(x.Hi)
		if err != nil {
			return "", err
		}
		op := " between ("
		if x.Not {
			op = " !between ("
		}
		return s + op + lo + " .. " + hi + ")", nil
	case Case:
		if x.Operand != nil || x.Else == nil || len(x.Whens) == 0 {
			return "", fmt.Errorf("a CASE without ELSE can't be written in KQL")
		}
		var parts []string
		for _, w := range x.Whens {
			c, err := r(w[0])
			if err != nil {
				return "", err
			}
			v, err := r(w[1])
			if err != nil {
				return "", err
			}
			parts = append(parts, c, v)
		}
		el, err := r(x.Else)
		if err != nil {
			return "", err
		}
		parts = append(parts, el)
		if len(x.Whens) == 1 {
			return "iff(" + strings.Join(parts, ", ") + ")", nil
		}
		return "case(" + strings.Join(parts, ", ") + ")", nil
	case Cast:
		s, err := r(x.X)
		if err != nil {
			return "", err
		}
		t := strings.ToUpper(x.Type)
		switch {
		case textType(t) || strings.Contains(t, "CHAR") || t == "TEXT" || t == "STRING":
			return "tostring(" + s + ")", nil
		case strings.Contains(t, "INT"):
			return "tolong(" + s + ")", nil
		case strings.Contains(t, "DOUBLE") || strings.Contains(t, "FLOAT") || t == "REAL" || strings.HasPrefix(t, "NUMERIC") || strings.HasPrefix(t, "DECIMAL"):
			return "todouble(" + s + ")", nil
		}
		return "", fmt.Errorf("CAST to %s can't be written in KQL", x.Type)
	}
	return "", fmt.Errorf("%s can't be written in KQL", e.String())
}

// kqlString writes text as a KQL string.
func kqlString(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + r.Replace(v) + `"`
}
