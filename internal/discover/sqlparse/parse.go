// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlparse

import (
	"fmt"
	"strings"
)

// Expr is one expression. String prints it back in one normal form, so two
// spellings of the same expression compare equal.
type Expr interface{ String() string }

// Col is a column, maybe with a table or alias in front: o.amount.
type Col struct{ Qual, Name string }

// Lit is a number, a string, NULL, TRUE or FALSE, or a parameter.
type Lit struct {
	Kind string // "number", "string", "null", "bool", "param", "date"
	Text string
}

// Agg is an aggregate: SUM, COUNT, AVG, MIN or MAX.
type Agg struct {
	Func     string // upper case
	Distinct bool
	Star     bool // COUNT(*)
	Arg      Expr // nil with Star
}

// Call is any other function: COALESCE(a, 0), LOWER(x).
type Call struct {
	Name string
	Args []Expr
}

// Bin is a binary operator: a + b, a = b, a AND b.
type Bin struct {
	Op   string // upper case: "+", "=", "AND", "LIKE", "NOT LIKE"
	L, R Expr
}

// Not is NOT x.
type Not struct{ X Expr }

// Neg is -x.
type Neg struct{ X Expr }

// IsNull is x IS NULL, or x IS NOT NULL.
type IsNull struct {
	X   Expr
	Not bool
}

// In is x IN (a, b), or x NOT IN (a, b).
type In struct {
	X    Expr
	List []Expr
	Not  bool
}

// Between is x BETWEEN a AND b.
type Between struct {
	X, Lo, Hi Expr
	Not       bool
}

// Case is CASE [x] WHEN a THEN b ... [ELSE c] END.
type Case struct {
	Operand Expr
	Whens   [][2]Expr
	Else    Expr
}

// Cast is CAST(x AS type).
type Cast struct {
	X    Expr
	Type string
}

// Table is a table in FROM or JOIN.
type Table struct {
	Name  string // as written, with schema: sales.orders
	Alias string
}

// Ref is how columns name this table: its alias, or its last name part.
func (t Table) Ref() string {
	if t.Alias != "" {
		return t.Alias
	}
	if i := strings.LastIndex(t.Name, "."); i >= 0 {
		return t.Name[i+1:]
	}
	return t.Name
}

// Join is one JOIN.
type Join struct {
	Kind  string // "INNER", "LEFT", "RIGHT", "FULL", "CROSS"
	Table Table
	On    Expr // nil for CROSS
}

// Item is one thing a SELECT selects.
type Item struct {
	Expr  Expr
	Alias string
}

// Select is one parsed SELECT.
type Select struct {
	Distinct bool
	Items    []Item
	From     Table
	Joins    []Join
	Where    Expr
	GroupBy  []Expr
	Having   Expr
}

func (c Col) String() string {
	if c.Qual != "" {
		return strings.ToLower(c.Qual) + "." + strings.ToLower(c.Name)
	}
	return strings.ToLower(c.Name)
}

func (l Lit) String() string {
	switch l.Kind {
	case "string":
		return "'" + strings.ReplaceAll(l.Text, "'", "''") + "'"
	case "date":
		return "DATE '" + l.Text + "'"
	case "null":
		return "NULL"
	case "bool":
		return strings.ToUpper(l.Text)
	case "param":
		return "?"
	}
	return l.Text
}

func (a Agg) String() string {
	if a.Star {
		return a.Func + "(*)"
	}
	d := ""
	if a.Distinct {
		d = "DISTINCT "
	}
	return a.Func + "(" + d + a.Arg.String() + ")"
}

func (c Call) String() string {
	parts := make([]string, len(c.Args))
	for i, a := range c.Args {
		parts[i] = a.String()
	}
	return strings.ToUpper(c.Name) + "(" + strings.Join(parts, ", ") + ")"
}

func (b Bin) String() string  { return "(" + b.L.String() + " " + b.Op + " " + b.R.String() + ")" }
func (n Not) String() string  { return "NOT " + n.X.String() }
func (n Neg) String() string  { return "-" + n.X.String() }
func (c Cast) String() string { return "CAST(" + c.X.String() + " AS " + c.Type + ")" }

func (i IsNull) String() string {
	if i.Not {
		return i.X.String() + " IS NOT NULL"
	}
	return i.X.String() + " IS NULL"
}

func (i In) String() string {
	parts := make([]string, len(i.List))
	for k, a := range i.List {
		parts[k] = a.String()
	}
	not := ""
	if i.Not {
		not = "NOT "
	}
	return i.X.String() + " " + not + "IN (" + strings.Join(parts, ", ") + ")"
}

func (b Between) String() string {
	not := ""
	if b.Not {
		not = "NOT "
	}
	return b.X.String() + " " + not + "BETWEEN " + b.Lo.String() + " AND " + b.Hi.String()
}

func (c Case) String() string {
	var s strings.Builder
	s.WriteString("CASE")
	if c.Operand != nil {
		s.WriteString(" " + c.Operand.String())
	}
	for _, w := range c.Whens {
		s.WriteString(" WHEN " + w[0].String() + " THEN " + w[1].String())
	}
	if c.Else != nil {
		s.WriteString(" ELSE " + c.Else.String())
	}
	s.WriteString(" END")
	return s.String()
}

const maxDepth = 200

type parser struct {
	t         []token
	i         int
	depth     int
	dateParts bool
}

// Parse reads one SELECT statement. A trailing semicolon is allowed.
func Parse(sql string) (*Select, error) {
	return parse(sql, false)
}

// ParseDateParts is Parse that also reads the date part functions in
// funcsDatePart, only in WHERE: YEAR(order_date) = 2025. Query history
// filters by period this way. Their meaning differs between dialects, so
// discovery never reads them into a definition.
func ParseDateParts(sql string) (*Select, error) {
	return parse(sql, true)
}

func parse(sql string, dateParts bool) (*Select, error) {
	toks, err := lex(sql)
	if err != nil {
		return nil, err
	}
	p := &parser{t: toks, dateParts: dateParts}
	s, err := p.selectStmt()
	if err != nil {
		return nil, err
	}
	p.op(";")
	if p.peek().kind != tEOF {
		return nil, p.unsupported("more after the statement")
	}
	// A grouping function only groups rows. Anywhere it could change which
	// rows count, or what's added up, it isn't read.
	where := []Expr{s.Where, s.Having}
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
			if c, ok := x.(Call); ok && funcsGrouping[c.Name] {
				bad = c.Name
			}
		})
		if bad != "" {
			return nil, p.unsupported("the function " + bad + " outside a grouping")
		}
	}
	// A date part function is read only in WHERE.
	outside := append([]Expr{s.Having}, s.GroupBy...)
	for _, it := range s.Items {
		outside = append(outside, it.Expr)
	}
	for _, j := range s.Joins {
		outside = append(outside, j.On)
	}
	for _, e := range outside {
		bad := ""
		Walk(e, func(x Expr) {
			if c, ok := x.(Call); ok && funcsDatePart[c.Name] {
				bad = c.Name
			}
		})
		if bad != "" {
			return nil, p.unsupported("the function " + bad + " outside WHERE")
		}
	}
	return s, nil
}

func (p *parser) peek() token { return p.t[p.i] }

func (p *parser) next() token {
	t := p.t[p.i]
	if t.kind != tEOF {
		p.i++
	}
	return t
}

func (p *parser) unsupported(what string) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, what)
}

// kw takes the keyword if it's next.
func (p *parser) kw(words ...string) bool {
	for k, w := range words {
		t := p.t[min(p.i+k, len(p.t)-1)]
		if t.kind != tIdent || t.up != w {
			return false
		}
	}
	p.i += len(words)
	return true
}

func (p *parser) isKw(w string) bool { t := p.peek(); return t.kind == tIdent && t.up == w }

func (p *parser) op(o string) bool {
	if t := p.peek(); t.kind == tOp && t.text == o {
		p.i++
		return true
	}
	return false
}

func (p *parser) expectOp(o string) error {
	if !p.op(o) {
		return p.unsupported("expected " + o)
	}
	return nil
}

// reserved words never taken as names or aliases.
var reserved = map[string]bool{
	"SELECT": true, "FROM": true, "WHERE": true, "GROUP": true, "BY": true, "HAVING": true, "ORDER": true,
	"LIMIT": true, "OFFSET": true, "FETCH": true, "JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true,
	"FULL": true, "OUTER": true, "CROSS": true, "ON": true, "AND": true, "OR": true, "NOT": true, "AS": true,
	"UNION": true, "EXCEPT": true, "INTERSECT": true, "WITH": true, "CASE": true, "WHEN": true, "THEN": true,
	"ELSE": true, "END": true, "IS": true, "NULL": true, "IN": true, "BETWEEN": true, "LIKE": true,
	"ILIKE": true, "DISTINCT": true, "TOP": true, "INTO": true, "OVER": true, "WINDOW": true, "QUALIFY": true,
	"LATERAL": true, "APPLY": true, "NATURAL": true, "USING": true, "TRUE": true, "FALSE": true,
	"PIVOT": true, "UNPIVOT": true, "TABLESAMPLE": true, "FOR": true, "OPTION": true,
}

// NeedsQuotes says whether a name must be quoted to be read as itself: it
// isn't all lower-case letters, digits and _, or it's a reserved word.
func NeedsQuotes(name string) bool {
	if name == "" || reserved[strings.ToUpper(name)] || alsoReserved[strings.ToUpper(name)] {
		return true
	}
	for i, r := range name {
		if !(r >= 'a' && r <= 'z' || r == '_' || (i > 0 && r >= '0' && r <= '9')) {
			return true
		}
	}
	return false
}

// alsoReserved are words some dialect reserves that the parser itself
// doesn't need.
var alsoReserved = map[string]bool{
	"TABLE": true, "USER": true, "COLUMN": true, "CHECK": true, "DEFAULT": true, "PRIMARY": true,
	"KEY": true, "REFERENCES": true, "UNIQUE": true, "CONSTRAINT": true, "CURRENT_DATE": true,
	"CURRENT_USER": true, "SESSION_USER": true, "ANALYSE": true, "ANALYZE": true, "DO": true,
	"ONLY": true, "PLACING": true, "SOME": true, "ANY": true, "ARRAY": true, "ASYMMETRIC": true,
	"BOTH": true, "LEADING": true, "TRAILING": true, "VARIADIC": true, "RETURNING": true,
	"GRANT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "CREATE": true, "DROP": true,
	"ALTER": true, "EXEC": true, "EXECUTE": true, "PROC": true, "PROCEDURE": true, "VIEW": true,
	"INDEX": true, "IDENTITY": true, "PERCENT": true, "PLAN": true, "PUBLIC": true, "RULE": true,
	"TRAN": true, "TRANSACTION": true, "TRIGGER": true, "VALUES": true, "WHILE": true, "FILE": true,
	"DESC": true, "ASC": true, "LIMIT": true, "OFFSET": true, "ROWS": true, "INTERVAL": true,
	"EXTRACT": true, "CAST": true, "EXISTS": true, "ALL": true, "MERGE": true, "CALL": true,
}

func (p *parser) selectStmt() (*Select, error) {
	if p.isKw("WITH") {
		return nil, p.unsupported("WITH")
	}
	if !p.kw("SELECT") {
		return nil, p.unsupported("not a SELECT")
	}
	s := &Select{}
	if p.kw("DISTINCT") {
		s.Distinct = true
	} else {
		p.kw("ALL")
	}
	if p.kw("TOP") {
		paren := p.op("(")
		if p.next().kind != tNumber {
			return nil, p.unsupported("TOP without a number")
		}
		if paren {
			if err := p.expectOp(")"); err != nil {
				return nil, err
			}
		}
		if p.isKw("PERCENT") || p.isKw("WITH") {
			return nil, p.unsupported("TOP PERCENT or WITH TIES")
		}
	}
	for {
		e, err := p.expr()
		if err != nil {
			return nil, err
		}
		it := Item{Expr: e}
		if p.kw("AS") {
			a, ok := p.name()
			if !ok {
				return nil, p.unsupported("AS without a name")
			}
			it.Alias = a
		} else if a, ok := p.alias(); ok {
			it.Alias = a
		}
		s.Items = append(s.Items, it)
		if !p.op(",") {
			break
		}
	}
	if p.isKw("INTO") {
		return nil, p.unsupported("SELECT INTO")
	}
	if !p.kw("FROM") {
		return nil, p.unsupported("no FROM")
	}
	if err := p.fromItem(s, true); err != nil {
		return nil, err
	}
	var err error
	if p.kw("WHERE") {
		if s.Where, err = p.expr(); err != nil {
			return nil, err
		}
	}
	if p.kw("GROUP", "BY") {
		if p.isKw("ROLLUP") || p.isKw("CUBE") || p.isKw("GROUPING") || p.isKw("ALL") {
			return nil, p.unsupported("GROUP BY ROLLUP, CUBE or GROUPING SETS")
		}
		for {
			e, err := p.expr()
			if err != nil {
				return nil, err
			}
			s.GroupBy = append(s.GroupBy, e)
			if !p.op(",") {
				break
			}
		}
	}
	if p.kw("HAVING") {
		if s.Having, err = p.expr(); err != nil {
			return nil, err
		}
	}
	if p.kw("ORDER", "BY") {
		for {
			if _, err := p.expr(); err != nil {
				return nil, err
			}
			if !p.kw("ASC") {
				p.kw("DESC")
			}
			if p.kw("NULLS") && !p.kw("FIRST") && !p.kw("LAST") {
				return nil, p.unsupported("NULLS without FIRST or LAST")
			}
			if !p.op(",") {
				break
			}
		}
	}
	if p.kw("LIMIT") {
		if t := p.next(); t.kind != tNumber && t.kind != tParam {
			return nil, p.unsupported("LIMIT without a number")
		}
	}
	if p.kw("OFFSET") {
		if t := p.next(); t.kind != tNumber && t.kind != tParam {
			return nil, p.unsupported("OFFSET without a number")
		}
		if !p.kw("ROWS") {
			p.kw("ROW")
		}
		if p.kw("FETCH") {
			if !p.kw("NEXT") && !p.kw("FIRST") {
				return nil, p.unsupported("FETCH")
			}
			if t := p.next(); t.kind != tNumber && t.kind != tParam {
				return nil, p.unsupported("FETCH without a number")
			}
			if !p.kw("ROWS") && !p.kw("ROW") {
				return nil, p.unsupported("FETCH without ROWS")
			}
			if !p.kw("ONLY") {
				return nil, p.unsupported("FETCH without ONLY")
			}
		}
	}
	if t := p.peek(); t.kind == tIdent {
		return nil, p.unsupported(t.up)
	}
	return s, nil
}

// name reads one name: a bare word that isn't reserved, or a quoted name.
func (p *parser) name() (string, bool) {
	t := p.peek()
	switch {
	case t.kind == tQuoted:
		p.i++
		return t.text, true
	case t.kind == tIdent && !reserved[t.up]:
		p.i++
		return t.text, true
	}
	return "", false
}

// alias reads an alias written without AS.
func (p *parser) alias() (string, bool) {
	t := p.peek()
	if t.kind == tIdent && (reserved[t.up] || t.up == "ASC" || t.up == "DESC" || t.up == "ROWS" ||
		t.up == "WINDOW" || t.up == "OFFSET" || t.up == "NULLS") {
		return "", false
	}
	return p.name()
}

// dotted reads a.b.c.
func (p *parser) dotted() ([]string, bool) {
	n, ok := p.name()
	if !ok {
		return nil, false
	}
	parts := []string{n}
	for p.peek().kind == tOp && p.peek().text == "." {
		p.i++
		n, ok := p.name()
		if !ok {
			return nil, false
		}
		parts = append(parts, n)
	}
	return parts, true
}

// fromItem reads a table and its joins, in parentheses or not. Postgres
// stores FROM a JOIN b ON ... as FROM (a JOIN b ON ...). Joins inside the
// parentheses come first, in order, as they would without them.
func (p *parser) fromItem(s *Select, first bool) error {
	if t := p.peek(); t.kind == tOp && t.text == "(" && p.t[p.i+1].kind != tEOF &&
		!(p.t[p.i+1].kind == tIdent && (p.t[p.i+1].up == "SELECT" || p.t[p.i+1].up == "WITH")) {
		if err := p.enter(); err != nil {
			return err
		}
		defer func() { p.depth-- }()
		p.i++
		if err := p.fromItem(s, first); err != nil {
			return err
		}
		if err := p.expectOp(")"); err != nil {
			return err
		}
	} else {
		t, err := p.table()
		if err != nil {
			return err
		}
		if first {
			s.From = t
		} else {
			return p.unsupported("a join to a table in parentheses")
		}
	}
	for {
		j, ok, err := p.join()
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		s.Joins = append(s.Joins, j)
	}
}

func (p *parser) table() (Table, error) {
	if p.peek().kind == tOp && p.peek().text == "(" {
		return Table{}, p.unsupported("a subquery in FROM")
	}
	parts, ok := p.dotted()
	if !ok || len(parts) > 3 {
		return Table{}, p.unsupported("a table name")
	}
	if p.peek().kind == tOp && p.peek().text == "(" {
		return Table{}, p.unsupported("a table function")
	}
	t := Table{Name: strings.Join(parts, ".")}
	if p.kw("AS") {
		a, ok := p.name()
		if !ok {
			return Table{}, p.unsupported("AS without a name")
		}
		t.Alias = a
	} else if a, ok := p.alias(); ok {
		t.Alias = a
	}
	if p.isKw("WITH") || p.isKw("TABLESAMPLE") || p.isKw("FOR") {
		return Table{}, p.unsupported("a table hint")
	}
	return t, nil
}

func (p *parser) join() (Join, bool, error) {
	kind := ""
	switch {
	case p.op(","):
		t, err := p.table()
		return Join{Kind: "CROSS", Table: t}, err == nil, err
	case p.kw("JOIN"), p.kw("INNER", "JOIN"):
		kind = "INNER"
	case p.kw("LEFT", "OUTER", "JOIN"), p.kw("LEFT", "JOIN"):
		kind = "LEFT"
	case p.kw("RIGHT", "OUTER", "JOIN"), p.kw("RIGHT", "JOIN"):
		kind = "RIGHT"
	case p.kw("FULL", "OUTER", "JOIN"), p.kw("FULL", "JOIN"):
		kind = "FULL"
	case p.kw("CROSS", "JOIN"):
		t, err := p.table()
		return Join{Kind: "CROSS", Table: t}, err == nil, err
	case p.isKw("NATURAL") || p.isKw("CROSS") || p.isKw("OUTER") || p.isKw("LATERAL"):
		return Join{}, false, p.unsupported("this kind of join")
	default:
		return Join{}, false, nil
	}
	t, err := p.table()
	if err != nil {
		return Join{}, false, err
	}
	if p.isKw("USING") {
		return Join{}, false, p.unsupported("JOIN USING")
	}
	if !p.kw("ON") {
		return Join{}, false, p.unsupported("JOIN without ON")
	}
	on, err := p.expr()
	if err != nil {
		return Join{}, false, err
	}
	return Join{Kind: kind, Table: t, On: on}, true, nil
}

func (p *parser) enter() error {
	p.depth++
	if p.depth > maxDepth {
		return p.unsupported("nested too deep")
	}
	return nil
}

func (p *parser) expr() (Expr, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer func() { p.depth-- }()
	return p.or()
}

func (p *parser) or() (Expr, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.kw("OR") {
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		l = Bin{Op: "OR", L: l, R: r}
	}
	return l, nil
}

func (p *parser) and() (Expr, error) {
	l, err := p.not()
	if err != nil {
		return nil, err
	}
	for p.kw("AND") {
		r, err := p.not()
		if err != nil {
			return nil, err
		}
		l = Bin{Op: "AND", L: l, R: r}
	}
	return l, nil
}

func (p *parser) not() (Expr, error) {
	if p.kw("NOT") {
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer func() { p.depth-- }()
		x, err := p.not()
		if err != nil {
			return nil, err
		}
		return Not{X: x}, nil
	}
	return p.cmp()
}

func (p *parser) cmp() (Expr, error) {
	l, err := p.add()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind == tOp {
		switch t.text {
		case "=", "<>", "!=", "<", ">", "<=", ">=":
			p.i++
			r, err := p.add()
			if err != nil {
				return nil, err
			}
			op := t.text
			if op == "!=" {
				op = "<>"
			}
			return Bin{Op: op, L: l, R: r}, nil
		}
	}
	if p.kw("IS") {
		not := p.kw("NOT")
		if !p.kw("NULL") {
			return nil, p.unsupported("IS without NULL")
		}
		return IsNull{X: l, Not: not}, nil
	}
	not := p.kw("NOT")
	switch {
	case p.kw("IN"):
		if err := p.expectOp("("); err != nil {
			return nil, err
		}
		if p.isKw("SELECT") || p.isKw("WITH") {
			return nil, p.unsupported("a subquery in IN")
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
		if err := p.expectOp(")"); err != nil {
			return nil, err
		}
		return In{X: l, List: list, Not: not}, nil
	case p.kw("BETWEEN"):
		lo, err := p.add()
		if err != nil {
			return nil, err
		}
		if !p.kw("AND") {
			return nil, p.unsupported("BETWEEN without AND")
		}
		hi, err := p.add()
		if err != nil {
			return nil, err
		}
		return Between{X: l, Lo: lo, Hi: hi, Not: not}, nil
	case p.kw("LIKE"), p.kw("ILIKE"):
		op := strings.ToUpper(p.t[p.i-1].text)
		r, err := p.add()
		if err != nil {
			return nil, err
		}
		if p.isKw("ESCAPE") {
			return nil, p.unsupported("LIKE ESCAPE")
		}
		if not {
			op = "NOT " + op
		}
		return Bin{Op: op, L: l, R: r}, nil
	}
	if not {
		return nil, p.unsupported("NOT here")
	}
	return l, nil
}

func (p *parser) add() (Expr, error) {
	l, err := p.mul()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.kind != tOp || (t.text != "+" && t.text != "-" && t.text != "||") {
			return l, nil
		}
		p.i++
		r, err := p.mul()
		if err != nil {
			return nil, err
		}
		l = Bin{Op: t.text, L: l, R: r}
	}
}

func (p *parser) mul() (Expr, error) {
	l, err := p.unary()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.kind != tOp || (t.text != "*" && t.text != "/" && t.text != "%") {
			return l, nil
		}
		p.i++
		r, err := p.unary()
		if err != nil {
			return nil, err
		}
		l = Bin{Op: t.text, L: l, R: r}
	}
}

func (p *parser) unary() (Expr, error) {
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
	if p.op("+") {
		return p.unary()
	}
	x, err := p.primary()
	if err != nil {
		return nil, err
	}
	// Postgres writes casts as x::type, and writes them into every view
	// definition it stores: 'cancelled'::text, NULL::numeric.
	for p.op("::") {
		typ, err := p.typeName()
		if err != nil {
			return nil, err
		}
		x = pgCast(x, typ)
	}
	return x, nil
}

// pgCast keeps the meaning of x::typ and drops the casts Postgres adds
// that change nothing: a string to text, NULL to any type, a string to a
// date (a date literal).
func pgCast(x Expr, typ string) Expr {
	l, ok := x.(Lit)
	switch {
	case ok && l.Kind == "null":
		return l
	case ok && l.Kind == "string" && textType(typ):
		return l
	case ok && l.Kind == "string" && typ == "DATE":
		return Lit{Kind: "date", Text: l.Text}
	case ok && l.Kind == "number" && numberType(typ):
		return l
	}
	return Cast{X: x, Type: typ}
}

func textType(t string) bool {
	switch t {
	case "TEXT", "VARCHAR", "CHARACTER VARYING", "BPCHAR", "CHAR", "CHARACTER", "NAME", "CITEXT":
		return true
	}
	return strings.HasPrefix(t, "VARCHAR(") || strings.HasPrefix(t, "CHARACTER VARYING(") || strings.HasPrefix(t, "CHAR(")
}

func numberType(t string) bool {
	switch t {
	case "INTEGER", "INT", "BIGINT", "SMALLINT", "NUMERIC", "DECIMAL", "REAL", "DOUBLE PRECISION", "FLOAT", "INT4", "INT8":
		return true
	}
	return strings.HasPrefix(t, "NUMERIC(") || strings.HasPrefix(t, "DECIMAL(")
}

// typeName reads a type: one or more words, with an optional size.
func (p *parser) typeName() (string, error) {
	var typ []string
	for p.peek().kind == tIdent && !reserved[p.peek().up] {
		typ = append(typ, p.next().up)
	}
	if len(typ) == 0 {
		return "", p.unsupported("a cast without a type")
	}
	if p.op("(") {
		args := []string{}
		for {
			n := p.next()
			if n.kind != tNumber && !(n.kind == tIdent && n.up == "MAX") {
				return "", p.unsupported("a type size")
			}
			args = append(args, n.text)
			if !p.op(",") {
				break
			}
		}
		if err := p.expectOp(")"); err != nil {
			return "", err
		}
		typ[len(typ)-1] += "(" + strings.Join(args, ",") + ")"
	}
	return strings.Join(typ, " "), nil
}

var aggs = map[string]bool{"SUM": true, "COUNT": true, "AVG": true, "MIN": true, "MAX": true, "COUNT_BIG": true}

// funcsKnown are the functions whose meaning is the same in every dialect
// Countermark reads and that discovery may keep in an expression.
var funcsKnown = map[string]bool{
	"COALESCE": true, "NULLIF": true, "ISNULL": true, "IFNULL": true, "ABS": true, "ROUND": true,
	"LOWER": true, "UPPER": true, "TRIM": true, "LTRIM": true, "RTRIM": true,
}

// funcsGrouping are functions read only where they group rows, in a plain
// SELECT item, GROUP BY or ORDER BY: date_trunc('month', d) in a Postgres
// report. Their meaning differs between dialects, so they never go into a
// definition.
var funcsGrouping = map[string]bool{"DATE_TRUNC": true}

// funcsDatePart are read only by ParseDateParts, and only in WHERE.
var funcsDatePart = map[string]bool{"YEAR": true, "QUARTER": true, "MONTH": true, "DATEPART": true, "DATE_PART": true}

func (p *parser) primary() (Expr, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer func() { p.depth-- }()
	t := p.peek()
	switch t.kind {
	case tNumber:
		p.i++
		return Lit{Kind: "number", Text: t.text}, nil
	case tString:
		p.i++
		return Lit{Kind: "string", Text: t.text}, nil
	case tParam:
		p.i++
		return Lit{Kind: "param", Text: t.text}, nil
	case tOp:
		if t.text == "(" {
			p.i++
			if p.isKw("SELECT") || p.isKw("WITH") {
				return nil, p.unsupported("a subquery")
			}
			e, err := p.expr()
			if err != nil {
				return nil, err
			}
			if err := p.expectOp(")"); err != nil {
				return nil, err
			}
			return e, nil
		}
		if t.text == "*" {
			p.i++
			return Col{Name: "*"}, nil
		}
		return nil, p.unsupported("the operator " + t.text)
	case tEOF:
		return nil, p.unsupported("the end too soon")
	}
	if t.kind == tIdent {
		switch t.up {
		case "NULL":
			p.i++
			return Lit{Kind: "null", Text: "NULL"}, nil
		case "TRUE", "FALSE":
			p.i++
			return Lit{Kind: "bool", Text: t.up}, nil
		case "CASE":
			p.i++
			return p.caseExpr()
		case "CAST":
			p.i++
			return p.cast()
		case "DATE":
			if n := p.t[p.i+1]; n.kind == tString {
				p.i += 2
				return Lit{Kind: "date", Text: n.text}, nil
			}
		case "EXISTS", "INTERVAL", "TIMESTAMP", "EXTRACT", "ARRAY", "STRUCT":
			return nil, p.unsupported(t.up)
		}
	}
	parts, ok := p.dotted()
	if !ok {
		return nil, p.unsupported("an expression")
	}
	if len(parts) >= 2 && parts[len(parts)-1] == "*" {
		return nil, p.unsupported("t.*")
	}
	if p.op("(") {
		if len(parts) != 1 {
			return nil, p.unsupported("a function with a schema")
		}
		return p.call(strings.ToUpper(parts[0]))
	}
	if p.peek().kind == tOp && p.peek().text == "." {
		// a.*
		p.i++
		if p.op("*") {
			return nil, p.unsupported("t.*")
		}
		return nil, p.unsupported("a name")
	}
	switch len(parts) {
	case 1:
		return Col{Name: parts[0]}, nil
	case 2:
		return Col{Qual: parts[0], Name: parts[1]}, nil
	}
	return Col{Qual: strings.Join(parts[:len(parts)-1], "."), Name: parts[len(parts)-1]}, nil
}

func (p *parser) call(name string) (Expr, error) {
	if aggs[name] {
		a := Agg{Func: name}
		if name == "COUNT_BIG" {
			a.Func = "COUNT"
		}
		if p.op("*") {
			if a.Func != "COUNT" {
				return nil, p.unsupported(name + "(*)")
			}
			a.Star = true
		} else {
			if p.kw("DISTINCT") {
				a.Distinct = true
			} else {
				p.kw("ALL")
			}
			arg, err := p.expr()
			if err != nil {
				return nil, err
			}
			if containsAgg(arg) {
				return nil, p.unsupported("an aggregate inside an aggregate")
			}
			a.Arg = arg
		}
		if err := p.expectOp(")"); err != nil {
			return nil, err
		}
		if p.isKw("OVER") || p.isKw("FILTER") || p.isKw("WITHIN") {
			return nil, p.unsupported("a window or FILTER clause")
		}
		return a, nil
	}
	if !funcsKnown[name] && !funcsGrouping[name] && !(p.dateParts && funcsDatePart[name]) {
		return nil, p.unsupported("the function " + name)
	}
	c := Call{Name: name}
	if !p.op(")") {
		for {
			e, err := p.expr()
			if err != nil {
				return nil, err
			}
			c.Args = append(c.Args, e)
			if !p.op(",") {
				break
			}
		}
		if err := p.expectOp(")"); err != nil {
			return nil, err
		}
	}
	if p.isKw("OVER") {
		return nil, p.unsupported("a window")
	}
	return c, nil
}

func (p *parser) caseExpr() (Expr, error) {
	c := Case{}
	if !p.isKw("WHEN") {
		e, err := p.expr()
		if err != nil {
			return nil, err
		}
		c.Operand = e
	}
	for p.kw("WHEN") {
		w, err := p.expr()
		if err != nil {
			return nil, err
		}
		if !p.kw("THEN") {
			return nil, p.unsupported("WHEN without THEN")
		}
		th, err := p.expr()
		if err != nil {
			return nil, err
		}
		c.Whens = append(c.Whens, [2]Expr{w, th})
	}
	if len(c.Whens) == 0 {
		return nil, p.unsupported("CASE without WHEN")
	}
	if p.kw("ELSE") {
		e, err := p.expr()
		if err != nil {
			return nil, err
		}
		c.Else = e
	}
	if !p.kw("END") {
		return nil, p.unsupported("CASE without END")
	}
	return c, nil
}

func (p *parser) cast() (Expr, error) {
	if err := p.expectOp("("); err != nil {
		return nil, err
	}
	x, err := p.expr()
	if err != nil {
		return nil, err
	}
	if !p.kw("AS") {
		return nil, p.unsupported("CAST without AS")
	}
	var typ []string
	for p.peek().kind == tIdent {
		typ = append(typ, p.next().up)
	}
	if len(typ) == 0 {
		return nil, p.unsupported("CAST without a type")
	}
	if p.op("(") {
		args := []string{}
		for {
			n := p.next()
			if n.kind != tNumber && !(n.kind == tIdent && n.up == "MAX") {
				return nil, p.unsupported("a type size")
			}
			args = append(args, n.text)
			if !p.op(",") {
				break
			}
		}
		if err := p.expectOp(")"); err != nil {
			return nil, err
		}
		typ[len(typ)-1] += "(" + strings.Join(args, ",") + ")"
	}
	if err := p.expectOp(")"); err != nil {
		return nil, err
	}
	return Cast{X: x, Type: strings.Join(typ, " ")}, nil
}

func containsAgg(e Expr) bool {
	found := false
	Walk(e, func(x Expr) {
		if _, ok := x.(Agg); ok {
			found = true
		}
	})
	return found
}

// Walk calls f on e and everything inside it.
func Walk(e Expr, f func(Expr)) {
	if e == nil {
		return
	}
	f(e)
	switch x := e.(type) {
	case Agg:
		Walk(x.Arg, f)
	case Call:
		for _, a := range x.Args {
			Walk(a, f)
		}
	case Bin:
		Walk(x.L, f)
		Walk(x.R, f)
	case Not:
		Walk(x.X, f)
	case Neg:
		Walk(x.X, f)
	case IsNull:
		Walk(x.X, f)
	case In:
		Walk(x.X, f)
		for _, a := range x.List {
			Walk(a, f)
		}
	case Between:
		Walk(x.X, f)
		Walk(x.Lo, f)
		Walk(x.Hi, f)
	case Case:
		Walk(x.Operand, f)
		for _, w := range x.Whens {
			Walk(w[0], f)
			Walk(w[1], f)
		}
		Walk(x.Else, f)
	case Cast:
		Walk(x.X, f)
	}
}

// Conjuncts splits a WHERE clause on its top-level ANDs.
func Conjuncts(e Expr) []Expr {
	if e == nil {
		return nil
	}
	if b, ok := e.(Bin); ok && b.Op == "AND" {
		return append(Conjuncts(b.L), Conjuncts(b.R)...)
	}
	return []Expr{e}
}

// Columns lists the columns e reads.
func Columns(e Expr) []Col {
	var out []Col
	Walk(e, func(x Expr) {
		if c, ok := x.(Col); ok && c.Name != "*" {
			out = append(out, c)
		}
	})
	return out
}

// Map rebuilds e from the inside out, replacing each part with f of it.
func Map(e Expr, f func(Expr) Expr) Expr {
	if e == nil {
		return nil
	}
	m := func(x Expr) Expr { return Map(x, f) }
	switch x := e.(type) {
	case Agg:
		x.Arg = m(x.Arg)
		e = x
	case Call:
		args := make([]Expr, len(x.Args))
		for i, a := range x.Args {
			args[i] = m(a)
		}
		x.Args = args
		e = x
	case Bin:
		x.L, x.R = m(x.L), m(x.R)
		e = x
	case Not:
		x.X = m(x.X)
		e = x
	case Neg:
		x.X = m(x.X)
		e = x
	case IsNull:
		x.X = m(x.X)
		e = x
	case In:
		list := make([]Expr, len(x.List))
		for i, a := range x.List {
			list[i] = m(a)
		}
		x.X, x.List = m(x.X), list
		e = x
	case Between:
		x.X, x.Lo, x.Hi = m(x.X), m(x.Lo), m(x.Hi)
		e = x
	case Case:
		whens := make([][2]Expr, len(x.Whens))
		for i, w := range x.Whens {
			whens[i] = [2]Expr{m(w[0]), m(w[1])}
		}
		x.Operand, x.Whens, x.Else = m(x.Operand), whens, m(x.Else)
		e = x
	case Cast:
		x.X = m(x.X)
		e = x
	}
	return f(e)
}

// TextType reports whether a cast's type is one of the text types.
func TextType(t string) bool { return textType(t) }
