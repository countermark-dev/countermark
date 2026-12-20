// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pyread

import (
	"fmt"
	"strconv"
	"strings"
)

// Span is where a node sits in the source, as byte offsets.
type Span struct{ Start, End int }

// Node is one expression.
type Node interface{ span() Span }

type (
	// Name is a bare name like df or pd.
	Name struct {
		Span
		ID string
	}
	// Num is a number literal.
	Num struct {
		Span
		Raw string
		V   float64
	}
	// Str is a string literal; adjacent literals are joined.
	Str struct {
		Span
		V string
		F bool // an f-string, whose value isn't known
	}
	// Keyword is True, False, None or ....
	Keyword struct {
		Span
		Word string
	}
	// Attr is x.name.
	Attr struct {
		Span
		X    Node
		Name string
	}
	// Call is fn(args, key=value).
	Call struct {
		Span
		Fn   Node
		Args []Node
		Kw   []Kwarg
		Star bool // *args or **kwargs were passed
	}
	// Kwarg is one key=value argument.
	Kwarg struct {
		Name  string
		Value Node
	}
	// Index is x[i], x[a, b] or x[a:b].
	Index struct {
		Span
		X   Node
		Idx Node
	}
	// Slice is a:b:c inside brackets.
	Slice struct {
		Span
		Lo, Hi, Step Node
	}
	// Bin is a binary operation like a + b or a & b.
	Bin struct {
		Span
		Op   string
		L, R Node
	}
	// Unary is -x, +x, ~x or not x.
	Unary struct {
		Span
		Op string
		X  Node
	}
	// Compare is a < b, chained or not.
	Compare struct {
		Span
		L   Node
		Ops []string
		Rs  []Node
	}
	// BoolOp is a and b, or a or b.
	BoolOp struct {
		Span
		Op string
		Xs []Node
	}
	// Tuple is a tuple literal, or values joined by commas.
	Tuple struct {
		Span
		Xs []Node
	}
	// List is a list literal.
	List struct {
		Span
		Xs []Node
	}
	// Set is a set literal.
	Set struct {
		Span
		Xs []Node
	}
	// Dict is a dict literal.
	Dict struct {
		Span
		Keys, Vals []Node
	}
	// IfExp is a if c else b.
	IfExp struct {
		Span
		Then, Cond, Else Node
	}
	// Opaque is valid Python whose value pyread doesn't follow: a lambda,
	// a comprehension, a starred expression, a walrus.
	Opaque struct {
		Span
		Kind string
	}
)

func (s Span) span() Span { return s }

// Stmt is one statement.
type Stmt interface{ stmt() }

type (
	// Assign is a = b, a = b = c, or a, b = c.
	Assign struct {
		Targets []Node
		Value   Node
	}
	// AugAssign is a += b.
	AugAssign struct {
		Target Node
		Op     string
		Value  Node
	}
	// ExprStmt is an expression on its own line, the last of which is the
	// answer in a notebook cell.
	ExprStmt struct{ X Node }
	// Import is any import statement.
	Import struct{ Names []string }
	// Block is a compound statement: if, for, while, def, class, with, try.
	// Its bodies are parsed but pyread doesn't follow their logic.
	Block struct {
		Kind   string
		Header []Node
		Body   []Stmt
	}
	// Other is pass, break, return and the rest.
	Other struct{ Kind string }
)

func (Assign) stmt()    {}
func (AugAssign) stmt() {}
func (ExprStmt) stmt()  {}
func (Import) stmt()    {}
func (Block) stmt()     {}
func (Other) stmt()     {}

// ParseError says why some code isn't valid Python, or uses Python that
// pyread doesn't parse.
type ParseError struct{ Msg string }

func (e *ParseError) Error() string { return "couldn't parse the Python: " + e.Msg }

type parser struct {
	toks []token
	pos  int
}

// Parse reads Python source into statements.
func Parse(src string) ([]Stmt, error) {
	toks, err := lex(src)
	if err != nil {
		return nil, &ParseError{Msg: err.Error()}
	}
	p := &parser{toks: toks}
	var out []Stmt
	err = func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				pe, ok := r.(*ParseError)
				if !ok {
					panic(r)
				}
				err = pe
			}
		}()
		for p.peek().kind != tEOF {
			out = append(out, p.statement()...)
		}
		return nil
	}()
	return out, err
}

func (p *parser) peek() token { return p.toks[p.pos] }

func (p *parser) peekAt(n int) token {
	if p.pos+n < len(p.toks) {
		return p.toks[p.pos+n]
	}
	return p.toks[len(p.toks)-1]
}

func (p *parser) next() token {
	t := p.toks[p.pos]
	if t.kind != tEOF {
		p.pos++
	}
	return t
}

func (p *parser) fail(format string, args ...any) {
	panic(&ParseError{Msg: fmt.Sprintf(format, args...)})
}

func (p *parser) isOp(s string) bool {
	t := p.peek()
	return t.kind == tOp && t.text == s
}

func (p *parser) isWord(s string) bool {
	t := p.peek()
	return t.kind == tName && t.text == s
}

func (p *parser) accept(s string) bool {
	if p.isOp(s) || p.isWord(s) {
		p.next()
		return true
	}
	return false
}

func (p *parser) expect(s string) token {
	if !p.isOp(s) && !p.isWord(s) {
		p.fail("expected %q but found %s at offset %d", s, p.peek(), p.peek().start)
	}
	return p.next()
}

var keywords = map[string]bool{
	"False": true, "None": true, "True": true, "and": true, "as": true, "assert": true,
	"async": true, "await": true, "break": true, "class": true, "continue": true,
	"def": true, "del": true, "elif": true, "else": true, "except": true,
	"finally": true, "for": true, "from": true, "global": true, "if": true,
	"import": true, "in": true, "is": true, "lambda": true, "nonlocal": true,
	"not": true, "or": true, "pass": true, "raise": true, "return": true,
	"try": true, "while": true, "with": true, "yield": true,
}

// statement parses one line of simple statements or one compound statement.
func (p *parser) statement() []Stmt {
	t := p.peek()
	if t.kind == tOp && t.text == "@" {
		// A decorator line: skip it and parse what it decorates.
		p.next()
		p.test()
		p.expectNewline()
		return []Stmt{Other{Kind: "decorator"}}
	}
	if t.kind == tName {
		switch t.text {
		case "if", "while", "for", "def", "class", "with", "try", "async":
			return []Stmt{p.compound()}
		}
	}
	if t.kind == tIndent {
		p.fail("an unexpected indent at offset %d", t.start)
	}
	return p.simpleLine()
}

func (p *parser) expectNewline() {
	t := p.next()
	if t.kind != tNewline && t.kind != tEOF {
		p.fail("expected the end of the line but found %s at offset %d", t, t.start)
	}
}

func (p *parser) simpleLine() []Stmt {
	var out []Stmt
	for {
		out = append(out, p.small())
		if !p.accept(";") {
			break
		}
		if k := p.peek().kind; k == tNewline || k == tEOF {
			break
		}
	}
	p.expectNewline()
	return out
}

func (p *parser) small() Stmt {
	t := p.peek()
	if t.kind == tName {
		switch t.text {
		case "pass", "break", "continue":
			p.next()
			return Other{Kind: t.text}
		case "import":
			p.next()
			var names []string
			for {
				names = append(names, p.dotted())
				if p.accept("as") {
					p.name()
				}
				if !p.accept(",") {
					break
				}
			}
			return Import{Names: names}
		case "from":
			p.next()
			for p.isOp(".") || p.isOp("...") {
				p.next()
			}
			mod := ""
			if !p.isWord("import") {
				mod = p.dotted()
			}
			p.expect("import")
			paren := p.accept("(")
			if !p.accept("*") {
				for {
					p.name()
					if p.accept("as") {
						p.name()
					}
					if !p.accept(",") || (paren && p.isOp(")")) {
						break
					}
				}
			}
			if paren {
				p.expect(")")
			}
			return Import{Names: []string{mod}}
		case "return", "del", "raise", "assert", "global", "nonlocal", "yield":
			p.next()
			if k := p.peek().kind; k != tNewline && k != tEOF && !p.isOp(";") {
				p.testList()
				if t.text == "raise" && p.accept("from") {
					p.test()
				}
				if t.text == "assert" && p.accept(",") {
					p.test()
				}
			}
			return Other{Kind: t.text}
		}
	}
	first := p.testListStar()
	switch {
	case p.isOp("="):
		targets := []Node{first}
		var value Node
		for p.accept("=") {
			value = p.testListStar()
			targets = append(targets, value)
		}
		return Assign{Targets: targets[:len(targets)-1], Value: value}
	case p.peek().kind == tOp && strings.HasSuffix(p.peek().text, "=") && len(p.peek().text) >= 2 &&
		p.peek().text != "==" && p.peek().text != "!=" && p.peek().text != "<=" && p.peek().text != ">=":
		op := p.next().text
		return AugAssign{Target: first, Op: strings.TrimSuffix(op, "="), Value: p.testList()}
	case p.isOp(":"):
		// An annotation: x: int = 5.
		p.next()
		p.test()
		if p.accept("=") {
			return Assign{Targets: []Node{first}, Value: p.testListStar()}
		}
		return Other{Kind: "annotation"}
	}
	return ExprStmt{X: first}
}

func (p *parser) name() string {
	t := p.next()
	if t.kind != tName || keywords[t.text] {
		p.fail("expected a name but found %s at offset %d", t, t.start)
	}
	return t.text
}

func (p *parser) dotted() string {
	s := p.name()
	for p.accept(".") {
		s += "." + p.name()
	}
	return s
}

// compound parses if, while, for, def, class, with and try, with the
// clauses that follow them.
func (p *parser) compound() Stmt {
	kw := p.next().text
	if kw == "async" {
		kw = p.next().text
	}
	b := Block{Kind: kw}
	switch kw {
	case "if", "while":
		b.Header = append(b.Header, p.namedTest())
	case "for":
		b.Header = append(b.Header, p.exprList())
		p.expect("in")
		b.Header = append(b.Header, p.testList())
	default:
		// def, class, with and try: the header isn't followed.
		p.skipHeader()
	}
	p.expect(":")
	b.Body = p.suite()
	for {
		switch {
		case kw == "if" && p.isWord("elif"):
			p.next()
			b.Header = append(b.Header, p.namedTest())
		case (kw == "if" || kw == "for" || kw == "while" || kw == "try") && p.isWord("else"):
			p.next()
		case kw == "try" && (p.isWord("except") || p.isWord("finally")):
			p.next()
			p.skipHeader()
		default:
			return b
		}
		p.expect(":")
		b.Body = append(b.Body, p.suite()...)
	}
}

// skipHeader steps over tokens up to the colon that opens a block.
func (p *parser) skipHeader() {
	depth := 0
	for {
		t := p.peek()
		switch {
		case t.kind == tEOF, t.kind == tNewline:
			p.fail("a block header has no colon at offset %d", t.start)
		case t.kind == tOp && (t.text == "(" || t.text == "[" || t.text == "{"):
			depth++
		case t.kind == tOp && (t.text == ")" || t.text == "]" || t.text == "}"):
			depth--
		case t.kind == tOp && t.text == ":" && depth == 0:
			return
		case t.kind == tName && t.text == "lambda":
			// A lambda's colon isn't the block's.
			p.next()
			p.skipLambdaParams()
			p.next()
			continue
		}
		p.next()
	}
}

func (p *parser) suite() []Stmt {
	if p.peek().kind != tNewline {
		return p.simpleLine()
	}
	p.next()
	if p.peek().kind != tIndent {
		p.fail("expected an indented block at offset %d", p.peek().start)
	}
	p.next()
	var out []Stmt
	for p.peek().kind != tDedent && p.peek().kind != tEOF {
		out = append(out, p.statement()...)
	}
	if p.peek().kind == tDedent {
		p.next()
	}
	return out
}

// Expressions, from loosest to tightest binding.

func (p *parser) testListStar() Node { return p.listOf(p.testOrStar, true) }
func (p *parser) testList() Node     { return p.listOf(p.test, true) }
func (p *parser) exprList() Node     { return p.listOf(p.exprOrStar, false) }

// listOf parses item (, item)* [,]; more than one item, or a trailing comma, makes a tuple.
func (p *parser) listOf(item func() Node, trailing bool) Node {
	first := item()
	if !p.isOp(",") {
		return first
	}
	xs := []Node{first}
	for p.accept(",") {
		if !p.startsExpr() {
			break
		}
		xs = append(xs, item())
	}
	return &Tuple{Span: Span{first.span().Start, xs[len(xs)-1].span().End}, Xs: xs}
}

// startsExpr reports whether the next token can begin an expression.
func (p *parser) startsExpr() bool {
	t := p.peek()
	switch t.kind {
	case tName:
		switch t.text {
		case "not", "lambda", "await", "None", "True", "False":
			return true
		}
		return !keywords[t.text]
	case tNum, tStr:
		return true
	case tOp:
		switch t.text {
		case "(", "[", "{", "-", "+", "~", "*", "**", "...":
			return true
		}
	}
	return false
}

func (p *parser) testOrStar() Node {
	if p.isOp("*") {
		t := p.next()
		x := p.expr()
		return &Opaque{Span: Span{t.start, x.span().End}, Kind: "starred"}
	}
	return p.test()
}

func (p *parser) exprOrStar() Node {
	if p.isOp("*") {
		t := p.next()
		x := p.expr()
		return &Opaque{Span: Span{t.start, x.span().End}, Kind: "starred"}
	}
	return p.expr()
}

func (p *parser) namedTest() Node {
	x := p.test()
	if p.accept(":=") {
		v := p.test()
		return &Opaque{Span: Span{x.span().Start, v.span().End}, Kind: "walrus"}
	}
	return x
}

func (p *parser) test() Node {
	if p.isWord("lambda") {
		t := p.next()
		p.skipLambdaParams()
		p.expect(":")
		body := p.test()
		return &Opaque{Span: Span{t.start, body.span().End}, Kind: "lambda"}
	}
	x := p.orTest()
	if p.isWord("if") {
		// A conditional expression, unless this "if" belongs to a comprehension.
		save := p.pos
		p.next()
		cond := p.orTest()
		if !p.isWord("else") {
			p.pos = save
			return x
		}
		p.next()
		els := p.test()
		return &IfExp{Span: Span{x.span().Start, els.span().End}, Then: x, Cond: cond, Else: els}
	}
	return x
}

func (p *parser) skipLambdaParams() {
	depth := 0
	for {
		t := p.peek()
		if t.kind == tEOF || t.kind == tNewline {
			p.fail("a lambda has no colon at offset %d", t.start)
		}
		if t.kind == tOp {
			switch t.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			case ":":
				if depth == 0 {
					return
				}
			}
		}
		p.next()
	}
}

func (p *parser) orTest() Node  { return p.boolOp("or", p.andTest) }
func (p *parser) andTest() Node { return p.boolOp("and", p.notTest) }
func (p *parser) boolOp(op string, sub func() Node) Node {
	x := sub()
	if !p.isWord(op) {
		return x
	}
	xs := []Node{x}
	for p.accept(op) {
		xs = append(xs, sub())
	}
	return &BoolOp{Span: Span{x.span().Start, xs[len(xs)-1].span().End}, Op: op, Xs: xs}
}

func (p *parser) notTest() Node {
	if p.isWord("not") {
		t := p.next()
		x := p.notTest()
		return &Unary{Span: Span{t.start, x.span().End}, Op: "not", X: x}
	}
	return p.comparison()
}

func (p *parser) compOp() (string, bool) {
	t := p.peek()
	if t.kind == tOp {
		switch t.text {
		case "<", ">", "==", ">=", "<=", "!=":
			p.next()
			return t.text, true
		}
	}
	if t.kind == tName {
		switch t.text {
		case "in":
			p.next()
			return "in", true
		case "not":
			if n := p.peekAt(1); n.kind == tName && n.text == "in" {
				p.next()
				p.next()
				return "not in", true
			}
		case "is":
			p.next()
			if p.accept("not") {
				return "is not", true
			}
			return "is", true
		}
	}
	return "", false
}

func (p *parser) comparison() Node {
	x := p.expr()
	var ops []string
	var rs []Node
	for {
		op, ok := p.compOp()
		if !ok {
			break
		}
		ops = append(ops, op)
		rs = append(rs, p.expr())
	}
	if len(ops) == 0 {
		return x
	}
	return &Compare{Span: Span{x.span().Start, rs[len(rs)-1].span().End}, L: x, Ops: ops, Rs: rs}
}

// binLevel parses left-associative binary operators of one precedence.
func (p *parser) binLevel(ops []string, sub func() Node) Node {
	x := sub()
	for {
		t := p.peek()
		if t.kind != tOp || !contains(ops, t.text) {
			return x
		}
		p.next()
		r := sub()
		x = &Bin{Span: Span{x.span().Start, r.span().End}, Op: t.text, L: x, R: r}
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func (p *parser) expr() Node  { return p.binLevel([]string{"|"}, p.xor) }
func (p *parser) xor() Node   { return p.binLevel([]string{"^"}, p.and) }
func (p *parser) and() Node   { return p.binLevel([]string{"&"}, p.shift) }
func (p *parser) shift() Node { return p.binLevel([]string{"<<", ">>"}, p.arith) }
func (p *parser) arith() Node { return p.binLevel([]string{"+", "-"}, p.term) }
func (p *parser) term() Node {
	return p.binLevel([]string{"*", "/", "%", "//", "@"}, p.factor)
}

func (p *parser) factor() Node {
	t := p.peek()
	if t.kind == tOp && (t.text == "-" || t.text == "+" || t.text == "~") {
		p.next()
		x := p.factor()
		return &Unary{Span: Span{t.start, x.span().End}, Op: t.text, X: x}
	}
	return p.power()
}

func (p *parser) power() Node {
	if p.isWord("await") {
		p.next()
	}
	x := p.atomExpr()
	if p.isOp("**") {
		p.next()
		r := p.factor()
		return &Bin{Span: Span{x.span().Start, r.span().End}, Op: "**", L: x, R: r}
	}
	return x
}

func (p *parser) atomExpr() Node {
	x := p.atom()
	for {
		switch {
		case p.isOp("."):
			p.next()
			t := p.next()
			if t.kind != tName {
				p.fail("expected a name after a dot at offset %d", t.start)
			}
			x = &Attr{Span: Span{x.span().Start, t.end}, X: x, Name: t.text}
		case p.isOp("("):
			x = p.call(x)
		case p.isOp("["):
			p.next()
			idx := p.subscripts()
			end := p.expect("]")
			x = &Index{Span: Span{x.span().Start, end.end}, X: x, Idx: idx}
		default:
			return x
		}
	}
}

func (p *parser) call(fn Node) Node {
	p.expect("(")
	c := &Call{Fn: fn}
	for !p.isOp(")") {
		switch {
		case p.isOp("*") || p.isOp("**"):
			p.next()
			p.test()
			c.Star = true
		case p.peek().kind == tName && !keywords[p.peek().text] && p.peekAt(1).kind == tOp && p.peekAt(1).text == "=":
			name := p.next().text
			p.next()
			c.Kw = append(c.Kw, Kwarg{Name: name, Value: p.test()})
		default:
			x := p.namedTest()
			if p.isWord("for") || p.isWord("async") {
				x = p.comprehension(x, x.span().Start)
			}
			c.Args = append(c.Args, x)
		}
		if !p.accept(",") {
			break
		}
	}
	end := p.expect(")")
	c.Span = Span{fn.span().Start, end.end}
	return c
}

func (p *parser) subscripts() Node {
	first := p.subscript()
	if !p.isOp(",") {
		return first
	}
	xs := []Node{first}
	for p.accept(",") {
		if p.isOp("]") {
			break
		}
		xs = append(xs, p.subscript())
	}
	return &Tuple{Span: Span{first.span().Start, xs[len(xs)-1].span().End}, Xs: xs}
}

func (p *parser) subscript() Node {
	start := p.peek().start
	var lo Node
	if !p.isOp(":") {
		lo = p.namedTest()
		if !p.isOp(":") {
			return lo
		}
	}
	p.expect(":")
	s := &Slice{Lo: lo}
	if !p.isOp(":") && !p.isOp("]") && !p.isOp(",") {
		s.Hi = p.test()
	}
	if p.accept(":") && !p.isOp("]") && !p.isOp(",") {
		s.Step = p.test()
	}
	s.Span = Span{start, p.toks[p.pos-1].end}
	return s
}

// comprehension parses the "for ... in ... if ..." clauses after first.
func (p *parser) comprehension(first Node, start int) Node {
	for p.isWord("for") || p.isWord("async") {
		p.accept("async")
		p.expect("for")
		p.exprList()
		p.expect("in")
		p.orTest()
		for p.isWord("if") {
			p.next()
			p.orTest()
		}
	}
	return &Opaque{Span: Span{start, p.toks[p.pos-1].end}, Kind: "comprehension"}
}

func (p *parser) atom() Node {
	t := p.peek()
	switch t.kind {
	case tName:
		switch t.text {
		case "None", "True", "False":
			p.next()
			return &Keyword{Span: Span{t.start, t.end}, Word: t.text}
		}
		if keywords[t.text] {
			p.fail("an unexpected %q at offset %d", t.text, t.start)
		}
		p.next()
		return &Name{Span: Span{t.start, t.end}, ID: t.text}
	case tNum:
		p.next()
		raw := strings.ReplaceAll(t.text, "_", "")
		v, err := strconv.ParseFloat(strings.TrimRight(raw, "jJ"), 64)
		if err != nil {
			if n, err2 := strconv.ParseInt(raw, 0, 64); err2 == nil {
				v = float64(n)
			}
		}
		return &Num{Span: Span{t.start, t.end}, Raw: t.text, V: v}
	case tStr:
		s := &Str{Span: Span{t.start, t.end}}
		for p.peek().kind == tStr {
			st := p.next()
			s.V += st.text
			s.F = s.F || st.fstr
			s.End = st.end
		}
		return s
	case tOp:
		switch t.text {
		case "...":
			p.next()
			return &Keyword{Span: Span{t.start, t.end}, Word: "..."}
		case "(":
			p.next()
			if p.isOp(")") {
				end := p.next()
				return &Tuple{Span: Span{t.start, end.end}}
			}
			if p.isWord("yield") {
				p.fail("yield in brackets isn't read at offset %d", t.start)
			}
			first := p.namedTestOrStar()
			if p.isWord("for") || p.isWord("async") {
				x := p.comprehension(first, t.start)
				p.expect(")")
				return x
			}
			if !p.isOp(",") {
				end := p.expect(")")
				// Keep the brackets in the span so highlights cover them.
				return withSpan(first, Span{t.start, end.end})
			}
			xs := []Node{first}
			for p.accept(",") {
				if p.isOp(")") {
					break
				}
				xs = append(xs, p.namedTestOrStar())
			}
			end := p.expect(")")
			return &Tuple{Span: Span{t.start, end.end}, Xs: xs}
		case "[":
			p.next()
			var xs []Node
			for !p.isOp("]") {
				x := p.namedTestOrStar()
				if p.isWord("for") || p.isWord("async") {
					x = p.comprehension(x, t.start)
					end := p.expect("]")
					return withSpan(x, Span{t.start, end.end})
				}
				xs = append(xs, x)
				if !p.accept(",") {
					break
				}
			}
			end := p.expect("]")
			return &List{Span: Span{t.start, end.end}, Xs: xs}
		case "{":
			return p.braces()
		}
	}
	p.fail("an unexpected %s at offset %d", t, t.start)
	return nil
}

func (p *parser) namedTestOrStar() Node {
	if p.isOp("*") {
		return p.testOrStar()
	}
	return p.namedTest()
}

func (p *parser) braces() Node {
	open := p.expect("{")
	if p.isOp("}") {
		end := p.next()
		return &Dict{Span: Span{open.start, end.end}}
	}
	d := &Dict{}
	s := &Set{}
	isDict := false
	for i := 0; !p.isOp("}"); i++ {
		if p.isOp("**") {
			p.next()
			p.expr()
			isDict = true
		} else {
			k := p.testOrStar()
			if p.accept(":") {
				isDict = true
				v := p.test()
				if p.isWord("for") || p.isWord("async") {
					x := p.comprehension(v, open.start)
					end := p.expect("}")
					return withSpan(x, Span{open.start, end.end})
				}
				d.Keys = append(d.Keys, k)
				d.Vals = append(d.Vals, v)
			} else {
				if p.isWord("for") || p.isWord("async") {
					x := p.comprehension(k, open.start)
					end := p.expect("}")
					return withSpan(x, Span{open.start, end.end})
				}
				s.Xs = append(s.Xs, k)
			}
		}
		if !p.accept(",") {
			break
		}
	}
	end := p.expect("}")
	if isDict {
		d.Span = Span{open.start, end.end}
		return d
	}
	s.Span = Span{open.start, end.end}
	return s
}

// withSpan widens a node's span to include the brackets around it.
func withSpan(n Node, s Span) Node {
	switch x := n.(type) {
	case *Name:
		c := *x
		c.Span = s
		return &c
	case *Compare:
		c := *x
		c.Span = s
		return &c
	case *Bin:
		c := *x
		c.Span = s
		return &c
	case *BoolOp:
		c := *x
		c.Span = s
		return &c
	case *Opaque:
		c := *x
		c.Span = s
		return &c
	case *Unary:
		c := *x
		c.Span = s
		return &c
	}
	return n
}
