// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package discover

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/countermark-dev/countermark/internal/discover/sqlparse"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

// Evidence is where a definition was found.
type Evidence struct {
	Kind string `json:"kind"`           // "view", "routine", "history" or "example"
	Name string `json:"name,omitempty"` // the view or routine, or the example's question
	Runs int64  `json:"runs,omitempty"` // for history
}

// Join takes a fact table to a dimension table, many rows to one, proven
// by a uniqueness check on the target's key.
type Join struct {
	Table    string      `json:"table"`
	On       [][2]string `json:"on"`               // pairs of fact column, target column
	Filter   string      `json:"filter,omitempty"` // a condition on the target, like is_current = 1
	Inferred bool        `json:"inferred,omitempty"`
}

// Dim is one dimension: a column of the fact table, or of a table one join
// away, written table.column.
type Dim struct {
	Name   string `json:"name"`   // as the measure lists it: region, or customers.segment
	Column string `json:"column"` // the column
	Table  string `json:"table"`  // where the column is
}

// Alt is another definition of the same measure, with less evidence.
type Alt struct {
	Label      string     `json:"label"`
	Expr       string     `json:"expr"`
	Filter     string     `json:"filter,omitempty"`
	DateColumn string     `json:"date_column,omitempty"`
	Evidence   []Evidence `json:"evidence,omitempty"`
	plain      string
}

// Proposal is one measure discovery proposes.
type Proposal struct {
	Name        string `json:"name"`
	Table       string `json:"table"`
	Expr        string `json:"expr"`
	Filter      string `json:"filter,omitempty"`
	DateColumn  string `json:"date_column"`
	FiscalStart int    `json:"fiscal_start_month,omitempty"`
	// Calendar is a retail calendar table the measure's fiscal questions
	// join to, on its date column.
	Calendar *retailcal.Spec `json:"calendar,omitempty"`
	Dims     []Dim           `json:"dimensions,omitempty"`
	Joins    []Join          `json:"joins,omitempty"`
	Evidence []Evidence      `json:"evidence,omitempty"`
	Grade    string          `json:"grade"` // "B" with evidence, "C" from the schema only
	// Explain says how it's worked out in a few words: "Sales = sum of
	// SalesAmount, dated by OrderDate".
	Explain string `json:"explain,omitempty"`
	// Conflict is set when the agent's own examples work the measure out
	// differently from each other or from a view: both are shown, and it
	// isn't scored until someone picks one.
	Conflict     bool     `json:"conflict,omitempty"`
	Notes        []string `json:"notes,omitempty"`
	Alternatives []Alt    `json:"alternatives,omitempty"`

	agg       string // SUM, COUNT, AVG
	argPlain  string // what is summed, for the sentence
	distinct  bool
	filterSQL []sqlparse.Expr
}

// Decline is something discovery could have proposed and didn't, and why.
type Decline struct {
	What string `json:"what"`
	Why  string `json:"why"`
}

// Result is everything discovery found.
type Result struct {
	Proposals []Proposal `json:"proposals"`
	Declined  []Decline  `json:"declined,omitempty"`
	// Read counts what was read.
	Tables, Views, Routines, Queries int
	// Parsed and Skipped count the SELECT statements in views, routines and
	// history: read with certainty, or skipped. Skipped is never guessed at.
	Parsed  int            `json:"parsed"`
	Skipped int            `json:"skipped"`
	Why     map[string]int `json:"skipped_why,omitempty"`
	Unread  []string       `json:"unread,omitempty"`
	Denied  []string       `json:"denied,omitempty"`
}

// Options tune discovery. The zero value is the documented behavior.
type Options struct {
	// Quote writes a column name for the source's dialect, quoting it when
	// it needs quotes.
	Quote func(string) string
	// DistinctCap is the most distinct values a dimension may have: 1000.
	DistinctCap int
	// DimShare is the most a dimension's distinct values may be as a share
	// of the table's rows: 0.05.
	DimShare float64
}

func (o *Options) fill() {
	if o.Quote == nil {
		o.Quote = func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	}
	q := o.Quote
	o.Quote = func(s string) string {
		if sqlparse.NeedsQuotes(s) {
			return q(s)
		}
		return s
	}
	if o.DistinctCap == 0 {
		o.DistinctCap = 1000
	}
	if o.DimShare == 0 {
		o.DimShare = 0.05
	}
}

var (
	keyName = regexp.MustCompile(`(?i)(^id$|_id$|[a-z]Id$|_key$|_sk$|_pk$|_fk$)`)
	// camelKey is a key or ID written in Pascal or camel case, like
	// CustomerKey, ProductID or OrderId, or a column named just Key.
	camelKey = regexp.MustCompile(`[a-z0-9](Key|Id|ID|SK|PK|FK)$|^(?i:key)$`)
	// notAdditive is a number that labels a row instead of measuring it,
	// matched on the snake case name: adding it up means nothing.
	notAdditive = regexp.MustCompile(`(?i)(^|_)(code|zip|zipcode|postal|postcode|phone|seq|sequence|line|line_no|line_number|ordinal|rank|sort|sort_order|position|version|revision|number|no|num|nbr|lat|latitude|lon|lng|longitude)$`)
	// unitPrice is a price for one item, matched on the snake case name:
	// a total of prices means nothing, an average does.
	unitPrice = regexp.MustCompile(`(?i)^(price|unit_price|list_price|sale_price|standard_price|unit_cost)$`)
	// additive names an amount, a quantity, a price or a duration.
	additive = regexp.MustCompile(`(?i)(amount|amt|sales|revenue|price|cost|total|value|qty|quantity|units|count|discount|tax|freight|shipping|profit|margin|fee|balance|paid|income|expense|spend|budget|duration|hours|minutes|seconds|days|weight|volume|bytes|points|score)`)
	// lateDate is a date that records when a row was changed or loaded,
	// not when the thing it records happened: ModifiedDate, updated_at.
	lateDate     = regexp.MustCompile(`(?i)(^|_)(modified|updated|changed|loaded|load|etl|inserted|ingested|ingestion|last|synced|valid_to|expiry|expires)($|_)`)
	rateName     = regexp.MustCompile(`(?i)(^|_)(rate|pct|percent|percentage|ratio)($|_)`)
	calendarName = regexp.MustCompile(`(?i)^(year|month|day|quarter|week|yyyymm|yyyymmdd|fiscal_.*|.*_year|.*_month|.*_quarter)$`)
	currencyName = regexp.MustCompile(`(?i)^(currency|currency_code|ccy|curr|.*_currency|currency_iso)$`)
	countLike    = regexp.MustCompile(`(?i)(^|_)(qty|quantity|units|count|items|pieces)($|_)`)
	flagName     = regexp.MustCompile(`(?i)^(is_current|current_flag|is_active_version|current_ind|iscurrent)$`)
	// boolName is a yes-or-no column kept as a number, like active = 1:
	// adding it up isn't a measure.
	boolName = regexp.MustCompile(`(?i)^(active|enabled|disabled|flag|is_.*|has_.*|.*_flag|.*_ind)$`)
	// privateName is a column that holds personal or secret data. It's
	// never a dimension, so its values never go into a question.
	privateName  = regexp.MustCompile(`(?i)(^|_)(password|passwd|pwd|secret|token|hash|salt|api_?key|private_key|credential|email|e_mail|phone|mobile|fax|ssn|tax_id|iban|card_number|first_?name|last_?name|full_?name|surname|username|user_?name|login|birth_?date|date_of_birth|dob|ip_address|address\d*|street)($|_)`)
	softDelete   = regexp.MustCompile(`(?i)^(deleted_at|deleted|is_deleted|deleted_on|deleted_date|removed_at)$`)
	fiscalPeriod = regexp.MustCompile(`(?i)^(fiscal_month|fiscal_period|fiscal_month_number|fiscal_period_number|fiscal_month_of_year)$`)
	fiscalYear   = regexp.MustCompile(`(?i)^(fiscal_year|fiscal_yr|fiscal_year_number|fiscalyear)$`)
	fiscalQtr    = regexp.MustCompile(`(?i)^(fiscal_quarter|fiscal_qtr|fiscal_quarter_number|fiscal_quarter_of_year|fiscalquarter)$`)
	fiscalWeek   = regexp.MustCompile(`(?i)^(fiscal_week|fiscal_wk|fiscal_week_number|fiscal_week_of_year|fiscalweek)$`)
	calDateName  = []string{"date", "day", "calendar_date", "cal_date", "full_date", "date_day"}
	datePrefer   = []string{"order_date", "created_at", "transaction_date", "sale_date", "invoice_date", "date", "event_date", "created_date", "booking_date"}
)

// usage is one aggregate found in a view, routine or query.
type usage struct {
	table    *Table
	agg      string
	distinct bool
	arg      sqlparse.Expr // nil for COUNT(*)
	alias    string
	filters  []sqlparse.Expr
	dates    []string // date columns its filters use
	ev       Evidence
	stmt     string // the statement's normal form, to count distinct statements
}

func (u usage) key() string {
	a := "*"
	if u.arg != nil {
		a = u.arg.String()
	}
	d := ""
	if u.distinct {
		d = "DISTINCT "
	}
	return strings.ToLower(u.table.Name) + "|" + u.agg + "(" + d + a + ")"
}

// Propose works out the measures for a catalog. It reads nothing but what
// the prober answers, and declines with a reason whenever it can't be sure.
func Propose(ctx context.Context, cat *Catalog, p Prober, opt Options) (*Result, error) {
	opt.fill()
	cat.Sort()
	res := &Result{Why: map[string]int{}, Unread: cat.Unread, Denied: cat.Denied, Tables: len(cat.Tables)}
	for _, d := range cat.Defs {
		switch d.Kind {
		case "view":
			res.Views++
		case "routine":
			res.Routines++
		case "history":
			res.Queries++
		}
	}
	d := &discoverer{ctx: ctx, cat: cat, p: p, opt: opt, res: res, unique: map[string]bool{}}
	d.mine()
	if err := d.facts(); err != nil {
		return nil, err
	}
	d.fiscal()
	d.name()
	if len(res.Why) == 0 {
		res.Why = nil
	}
	return res, nil
}

type discoverer struct {
	ctx    context.Context
	cat    *Catalog
	p      Prober
	opt    Options
	res    *Result
	uses   []usage
	unique map[string]bool
}

func (d *discoverer) skip(why string) {
	d.res.Skipped++
	d.res.Why[why]++
}

// mine reads every view, routine and query, and keeps the aggregates it
// can read with certainty.
func (d *discoverer) mine() {
	for _, def := range d.cat.Defs {
		var stmts []string
		switch {
		case def.Lang == "kql":
			// A KQL function or materialized view is one query, with no
			// CREATE around it.
			stmts = []string{def.SQL}
		case def.Kind == "view":
			body, ok := sqlparse.ViewBody(def.SQL)
			if !ok {
				d.skip("a view definition Countermark can't read")
				continue
			}
			stmts = []string{body}
		case def.Kind == "routine":
			sel, skipped := sqlparse.Statements(def.SQL)
			for i := 0; i < skipped; i++ {
				d.skip("a statement in a routine that isn't a SELECT")
			}
			stmts = sel
		default:
			stmts = []string{def.SQL}
		}
		ev := Evidence{Kind: def.Kind, Name: def.Name, Runs: def.Runs}
		for _, s := range stmts {
			parse, outside := sqlparse.Parse, "SQL outside what Countermark reads with certainty"
			if def.Lang == "kql" {
				parse, outside = sqlparse.ParseKQL, "KQL outside what Countermark reads with certainty"
			}
			sel, err := parse(s)
			if err != nil {
				d.skip(outside)
				continue
			}
			if def.Kind == "history" && ownQuery(sel) {
				// Countermark's own questions aren't evidence of anything.
				d.skip("a query Countermark sent")
				continue
			}
			before := len(d.uses)
			if why := d.usages(sel, ev); why != "" {
				d.uses = d.uses[:before]
				d.skip(why)
				continue
			}
			d.res.Parsed++
		}
	}
}

// ownQuery reports whether a query from history is one Countermark sent:
// a right answer is always named v, after k for a ranked list, and
// discovery's own counts are named countermark_n, countermark_c0 and so on.
func ownQuery(sel *sqlparse.Select) bool {
	for _, it := range sel.Items {
		if strings.HasPrefix(strings.ToLower(it.Alias), "countermark_") {
			return true
		}
	}
	switch len(sel.Items) {
	case 1:
		return strings.EqualFold(sel.Items[0].Alias, "v")
	case 2:
		return strings.EqualFold(sel.Items[0].Alias, "k") && strings.EqualFold(sel.Items[1].Alias, "v")
	}
	return false
}

// usages adds the aggregates in sel. It returns why it skipped sel, if it
// did.
func (d *discoverer) usages(sel *sqlparse.Select, ev Evidence) string {
	from := d.cat.Table(sel.From.Name)
	if from == nil {
		return "a query on a table not in the catalog, or a name in two schemas"
	}
	refs := map[string]*Table{strings.ToLower(sel.From.Ref()): from}
	for _, j := range sel.Joins {
		t := d.cat.Table(j.Table.Name)
		if t == nil {
			return "a query on a table not in the catalog, or a name in two schemas"
		}
		if j.Kind != "INNER" && j.Kind != "LEFT" {
			return "a join that may repeat rows"
		}
		ok, err := d.manyToOne(refs, t, j.Table.Ref(), j.On)
		if err != nil || !ok {
			return "a join that may repeat rows"
		}
		refs[strings.ToLower(j.Table.Ref())] = t
	}
	onFrom := func(e sqlparse.Expr) bool {
		for _, c := range sqlparse.Columns(e) {
			if c.Qual != "" && !strings.EqualFold(c.Qual, sel.From.Ref()) && !strings.EqualFold(c.Qual, from.Name) {
				return false
			}
			if _, ok := from.Col(c.Name); !ok {
				return false
			}
		}
		return true
	}
	// Postgres stores a varchar column compared with text as
	// (status)::text = 'paid'::text. On a text column that cast changes
	// nothing, so it goes, and the filter reads as anyone would write it.
	// A column named by the FROM table, orders.status or o.status, is the
	// same column as plain status, so the same filter reads the same way
	// whoever wrote it.
	fromRef := strings.ToLower(sel.From.Ref())
	plain := func(e sqlparse.Expr) sqlparse.Expr {
		return sqlparse.Map(e, func(x sqlparse.Expr) sqlparse.Expr {
			if col, ok := x.(sqlparse.Col); ok && col.Qual != "" && strings.ToLower(col.Qual) == fromRef {
				if _, ok := from.Col(col.Name); ok {
					return sqlparse.Col{Name: col.Name}
				}
			}
			c, ok := x.(sqlparse.Cast)
			if !ok || !sqlparse.TextType(c.Type) {
				return x
			}
			col, ok := c.X.(sqlparse.Col)
			if !ok {
				return x
			}
			t := refs[strings.ToLower(col.Qual)]
			if col.Qual == "" {
				t = from
			}
			if t == nil {
				return x
			}
			if cc, ok := t.Col(col.Name); ok && cc.Kind == KindText {
				return col
			}
			return x
		})
	}
	sel.Where = plain(sel.Where)
	for i := range sel.Items {
		sel.Items[i].Expr = plain(sel.Items[i].Expr)
	}
	var filters []sqlparse.Expr
	var dates []string
	for _, c := range sqlparse.Conjuncts(sel.Where) {
		if col, ok := dateRange(c, from); ok {
			dates = append(dates, col)
			continue
		}
		if hasParam(c) {
			continue // a slice the caller chose, not part of a definition
		}
		if !onFrom(c) {
			continue // a filter on a joined table: a slice
		}
		filters = append(filters, c)
	}
	found := 0
	for _, it := range sel.Items {
		agg, filter, ok := unwrapAgg(it.Expr)
		if !ok {
			continue
		}
		if agg.Arg != nil && !onFrom(agg.Arg) {
			continue
		}
		fs := append([]sqlparse.Expr{}, filters...)
		if filter != nil {
			if !onFrom(filter) {
				continue
			}
			fs = append(fs, sqlparse.Conjuncts(filter)...)
		}
		u := usage{table: from, agg: agg.Func, distinct: agg.Distinct, arg: agg.Arg, alias: it.Alias,
			filters: fs, dates: dates, ev: ev, stmt: normalStmt(sel)}
		if agg.Star {
			u.arg = nil
		}
		d.uses = append(d.uses, u)
		found++
	}
	if found == 0 {
		return "a query with no aggregate Countermark can use"
	}
	return ""
}

func normalStmt(s *sqlparse.Select) string {
	var b strings.Builder
	for _, it := range s.Items {
		b.WriteString(it.Expr.String() + ",")
	}
	b.WriteString(strings.ToLower(s.From.Name))
	if s.Where != nil {
		b.WriteString(" " + s.Where.String())
	}
	return b.String()
}

// unwrapAgg finds the aggregate in an item: SUM(x), CAST(SUM(x) AS ...),
// COALESCE(SUM(x), 0), ROUND(SUM(x), 2). SUM(CASE WHEN c THEN x END) is
// read as SUM(x) where c, and COUNT(CASE WHEN c THEN 1 END) as COUNT(*)
// where c.
func unwrapAgg(e sqlparse.Expr) (sqlparse.Agg, sqlparse.Expr, bool) {
	for {
		switch x := e.(type) {
		case sqlparse.Cast:
			e = x.X
			continue
		case sqlparse.Call:
			if (x.Name == "COALESCE" || x.Name == "ISNULL" || x.Name == "IFNULL" || x.Name == "ROUND") && len(x.Args) >= 1 {
				e = x.Args[0]
				continue
			}
			return sqlparse.Agg{}, nil, false
		case sqlparse.Agg:
			if x.Func != "SUM" && x.Func != "COUNT" && x.Func != "AVG" {
				return sqlparse.Agg{}, nil, false
			}
			if c, ok := x.Arg.(sqlparse.Case); ok && c.Operand == nil && len(c.Whens) == 1 && !x.Distinct {
				if c.Else == nil || isZeroOrNull(c.Else) {
					then := c.Whens[0][1]
					if x.Func == "COUNT" {
						if l, ok := then.(sqlparse.Lit); ok && l.Kind == "number" {
							return sqlparse.Agg{Func: "COUNT", Star: true}, c.Whens[0][0], true
						}
						return sqlparse.Agg{}, nil, false
					}
					if x.Func == "AVG" && c.Else != nil {
						return sqlparse.Agg{}, nil, false // AVG with ELSE 0 isn't AVG where c
					}
					return sqlparse.Agg{Func: x.Func, Arg: then}, c.Whens[0][0], true
				}
			}
			return x, nil, true
		}
		return sqlparse.Agg{}, nil, false
	}
}

// snake writes a name in snake case, so CustomerEmail, Customer Email and
// customer_email read the same to the name rules: KQL and SQL Server names
// are often written in Pascal case or with spaces.
func snake(name string) string {
	r := []rune(name)
	var b strings.Builder
	for i, c := range r {
		switch {
		case c == ' ' || c == '-' || c == '.':
			b.WriteByte('_')
			continue
		case unicode.IsUpper(c) && i > 0:
			prev := r[i-1]
			next := i+1 < len(r) && unicode.IsLower(r[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && next) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToLower(c))
	}
	return b.String()
}

func isZeroOrNull(e sqlparse.Expr) bool {
	l, ok := e.(sqlparse.Lit)
	return ok && (l.Kind == "null" || (l.Kind == "number" && (l.Text == "0" || l.Text == "0.0")))
}

func hasParam(e sqlparse.Expr) bool {
	found := false
	sqlparse.Walk(e, func(x sqlparse.Expr) {
		if l, ok := x.(sqlparse.Lit); ok && l.Kind == "param" {
			found = true
		}
	})
	return found
}

var dateLike = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)

// dateRange says whether c limits a date column to a range: d >= x,
// d BETWEEN a AND b, d < DATE 'x'.
func dateRange(c sqlparse.Expr, t *Table) (string, bool) {
	isDate := func(e sqlparse.Expr) (string, bool) {
		col, ok := e.(sqlparse.Col)
		if !ok {
			return "", false
		}
		tc, ok := t.Col(col.Name)
		return tc.Name, ok && tc.Kind == KindDate
	}
	bound := func(e sqlparse.Expr) bool {
		l, ok := e.(sqlparse.Lit)
		return ok && (l.Kind == "date" || l.Kind == "param" || (l.Kind == "string" && dateLike.MatchString(l.Text)))
	}
	switch x := c.(type) {
	case sqlparse.Bin:
		switch x.Op {
		case "=", "<", ">", "<=", ">=":
			if n, ok := isDate(x.L); ok && bound(x.R) {
				return n, true
			}
			if n, ok := isDate(x.R); ok && bound(x.L) {
				return n, true
			}
		}
	case sqlparse.Between:
		if n, ok := isDate(x.X); ok && bound(x.Lo) && bound(x.Hi) {
			return n, true
		}
	}
	return "", false
}

// manyToOne says whether joining t (as ref) on on gives at most one row of
// t for each row already there: every condition is an equality between a
// column of t and a column of a table already joined, and those columns of
// t are unique.
func (d *discoverer) manyToOne(refs map[string]*Table, t *Table, ref string, on sqlparse.Expr) (bool, error) {
	var tcols, filters []string
	for _, c := range sqlparse.Conjuncts(on) {
		b, ok := c.(sqlparse.Bin)
		if !ok || b.Op != "=" {
			return false, nil
		}
		l, lok := b.L.(sqlparse.Col)
		r, rok := b.R.(sqlparse.Col)
		// A condition on the joined table, like is_current = TRUE, keeps
		// only some of its rows; the key must be unique among those.
		if lit, ok := b.R.(sqlparse.Lit); lok && ok && strings.EqualFold(l.Qual, ref) && lit.Kind != "param" && lit.Kind != "null" {
			filters = append(filters, d.opt.Quote(l.Name)+" = "+sqlparse.Render(lit, d.opt.Quote))
			continue
		}
		if !lok || !rok {
			return false, nil
		}
		switch {
		case strings.EqualFold(l.Qual, ref) && refs[strings.ToLower(r.Qual)] != nil:
			tcols = append(tcols, l.Name)
		case strings.EqualFold(r.Qual, ref) && refs[strings.ToLower(l.Qual)] != nil:
			tcols = append(tcols, r.Name)
		default:
			return false, nil
		}
	}
	if len(tcols) == 0 {
		return false, nil
	}
	return d.isUnique(t, tcols, strings.Join(filters, " AND "))
}

func (d *discoverer) isUnique(t *Table, cols []string, filter string) (bool, error) {
	key := strings.ToLower(t.Name + "|" + strings.Join(cols, ",") + "|" + filter)
	if v, ok := d.unique[key]; ok {
		return v, nil
	}
	ok, err := d.p.Unique(d.ctx, t, cols, filter)
	if err != nil {
		return false, err
	}
	d.unique[key] = ok
	return ok, nil
}

func isKey(t *Table, col string) bool {
	if keyName.MatchString(col) || camelKey.MatchString(col) {
		return true
	}
	for _, k := range t.PK {
		if strings.EqualFold(k, col) {
			return true
		}
	}
	for _, f := range t.FKs {
		for _, c := range f.Cols {
			if strings.EqualFold(c, col) {
				return true
			}
		}
	}
	return false
}

// facts finds the fact tables and proposes measures on each.
func (d *discoverer) facts() error {
	var maxRows int64
	sizes := []int64{}
	for _, t := range d.cat.Tables {
		sizes = append(sizes, t.Rows)
		if t.Rows > maxRows {
			maxRows = t.Rows
		}
	}
	sort.Slice(sizes, func(i, j int) bool { return sizes[i] > sizes[j] })
	// "Among the largest": in the top third by rows, or at least a tenth
	// the size of the largest table.
	cut := int64(0)
	if len(sizes) > 0 {
		cut = sizes[(len(sizes)-1)/3]
		if tenth := maxRows / 10; tenth < cut {
			cut = tenth
		}
	}
	used := map[string]bool{}
	for _, u := range d.uses {
		used[strings.ToLower(u.table.Name)] = true
	}
	for i := range d.cat.Tables {
		t := &d.cat.Tables[i]
		var dateCols, nums []Column
		for _, c := range t.Columns {
			switch {
			case c.Kind == KindDate:
				dateCols = append(dateCols, c)
			case c.Kind == KindNumber && !isKey(t, c.Name) && !calendarName.MatchString(c.Name) && !boolName.MatchString(c.Name) &&
				!notAdditive.MatchString(snake(c.Name)):
				nums = append(nums, c)
			}
		}
		nums, err := d.dropIDs(t, nums)
		if err != nil {
			return err
		}
		hasEvidence := used[strings.ToLower(t.Name)]
		if len(dateCols) == 0 {
			if hasEvidence {
				d.res.Declined = append(d.res.Declined, Decline{What: t.Name,
					Why: "Views or queries add it up, but it has no date column, so there are no questions about years, quarters or months to ask."})
			}
			continue
		}
		if len(nums) == 0 && !hasEvidence {
			continue
		}
		if !(len(t.FKs) > 0 || t.Rows >= cut || hasEvidence) {
			continue
		}
		if t.Rows == 0 {
			why := "It has no rows, so there's nothing to check answers against."
			if t.Uncounted != "" {
				why = "It wasn't counted, so nothing is proposed on it: " + t.Uncounted
			}
			d.res.Declined = append(d.res.Declined, Decline{What: t.Name, Why: why})
			continue
		}
		if err := d.fact(t, dateCols, nums); err != nil {
			return err
		}
	}
	return nil
}

// isInteger reports whether a column holds whole numbers, by the type the
// database gives it.
func isInteger(c Column) bool {
	t := strings.ToLower(c.Type)
	return strings.Contains(t, "int") || t == "long" || strings.Contains(t, "serial")
}

// dropIDs leaves out whole-number columns where nearly every value is
// different, on a table big enough to tell: those are IDs, not numbers to
// add up. A name that says amount, quantity or the like keeps a column.
func (d *discoverer) dropIDs(t *Table, nums []Column) ([]Column, error) {
	if t.Rows < 50 {
		return nums, nil
	}
	var out []Column
	for _, c := range nums {
		if isInteger(c) && !additive.MatchString(c.Name) {
			n, err := d.p.Distinct(d.ctx, t, c.Name, int(t.Rows))
			if err != nil {
				return nil, err
			}
			if float64(n) >= 0.95*float64(t.Rows) {
				d.res.Declined = append(d.res.Declined, Decline{What: t.Short() + "." + c.Name,
					Why: "Nearly every value is different, so it's an ID, not a number to add up."})
				continue
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// candidate is one definition of a measure on a fact table.
type candidate struct {
	agg      string
	distinct bool
	arg      sqlparse.Expr
	filters  []sqlparse.Expr
	ev       []Evidence
	stmts    map[string]bool
	runs     int64
	aliases  map[string]int
}

func (c *candidate) items() int {
	n := 0
	for _, e := range c.ev {
		if e.Kind != "history" {
			n++
		}
	}
	return n + len(c.stmts)
}

func filterKey(fs []sqlparse.Expr) string {
	parts := make([]string, len(fs))
	for i, f := range fs {
		parts[i] = f.String()
	}
	sort.Strings(parts)
	return strings.Join(parts, " AND ")
}

func (d *discoverer) fact(t *Table, dateCols, nums []Column) error {
	ctx := d.ctx
	// The date columns' non-null shares, for picking the main one.
	names := []string{}
	for _, c := range dateCols {
		names = append(names, c.Name)
	}
	share, err := d.p.NonNull(ctx, t, names)
	if err != nil {
		return err
	}
	mainDate, altDates := d.mainDate(t, dateCols, share)
	if share[strings.ToLower(mainDate)] == 0 {
		d.res.Declined = append(d.res.Declined, Decline{What: t.Name, Why: mainDate + " has no values, so no question about a period has an answer."})
		return nil
	}

	// Mixed currencies: a currency column with more than one value.
	currency := ""
	for _, c := range t.Columns {
		if currencyName.MatchString(c.Name) {
			n, err := d.p.Distinct(ctx, t, c.Name, d.opt.DistinctCap)
			if err != nil {
				return err
			}
			if n > 1 {
				currency = c.Name
			}
		}
	}

	// Group the usages on this table by measure, then by filter set.
	byMeasure := map[string][]usage{}
	var order []string
	for _, u := range d.uses {
		if u.table != t {
			continue
		}
		k := u.key()
		if _, ok := byMeasure[k]; !ok {
			order = append(order, k)
		}
		byMeasure[k] = append(byMeasure[k], u)
	}
	// Schema measures: COUNT(*), SUM of each numeric column, AVG of rates.
	schema := map[string]usage{}
	add := func(agg string, col string) {
		u := usage{table: t, agg: agg}
		if col != "" {
			u.arg = sqlparse.Col{Name: col}
		}
		k := u.key()
		schema[k] = u
		if _, ok := byMeasure[k]; !ok {
			order = append(order, k)
			byMeasure[k] = nil
		}
	}
	add("COUNT", "")
	for _, c := range nums {
		if rateName.MatchString(c.Name) || unitPrice.MatchString(snake(c.Name)) {
			add("AVG", c.Name)
		} else {
			add("SUM", c.Name)
		}
	}
	sort.Strings(order)

	dims, joins, err := d.dimensions(t)
	if err != nil {
		return err
	}
	dupNote, dupAlt, err := d.duplicates(t)
	if err != nil {
		return err
	}
	for _, k := range order {
		uses := byMeasure[k]
		base, isSchema := schema[k]
		if !isSchema {
			base = uses[0]
		}
		if currency != "" && base.agg != "COUNT" && !(base.arg != nil && countLike.MatchString(argName(base.arg))) {
			d.res.Declined = append(d.res.Declined, Decline{What: t.Name + ": " + base.agg + " of " + plainArg(base.arg),
				Why: fmt.Sprintf("%s has more than one currency in %s, so adding it up would mix currencies. Write a measure that converts them first, or one per currency.", t.Short(), currency)})
			continue
		}
		p := d.proposal(t, base, uses, mainDate, altDates)
		p.Dims, p.Joins = dims, joins
		if currency != "" {
			p.Notes = append(p.Notes, "Counts rows in every currency in "+currency+".")
		}
		if base.agg == "COUNT" && base.arg == nil && dupNote != "" {
			p.Notes = append(p.Notes, dupNote)
			if dupAlt != "" {
				p.Alternatives = append(p.Alternatives, Alt{Label: "counting each " + dupAlt + " once", Expr: "COUNT(DISTINCT " + d.opt.Quote(dupAlt) + ")",
					plain: "counting each " + dupAlt + " once"})
			}
		}
		if base.agg == "AVG" && rateName.MatchString(argName(base.arg)) {
			p.Notes = append(p.Notes, "An average of a rate. Check this is what your team means by it.")
		} else if base.agg == "AVG" {
			p.Notes = append(p.Notes, "An average, not a total. Check this is what your team means by it.")
		}
		for _, c := range t.Columns {
			if c.Name == p.DateColumn && c.Zoned {
				p.Notes = append(p.Notes, p.DateColumn+" has a time zone. Periods are compared in the database session's time zone.")
			}
		}
		d.res.Proposals = append(d.res.Proposals, p)
	}
	return nil
}

func argName(e sqlparse.Expr) string {
	if c, ok := e.(sqlparse.Col); ok {
		return c.Name
	}
	return ""
}

func plainArg(e sqlparse.Expr) string {
	if e == nil {
		return "rows"
	}
	return sqlparse.Render(e, func(s string) string { return s })
}

// mainDate picks the date column filters use most, then a usual name, then
// the one with the most values.
func (d *discoverer) mainDate(t *Table, cols []Column, share map[string]float64) (string, []string) {
	used := map[string]int{}
	for _, u := range d.uses {
		if u.table != t {
			continue
		}
		for _, c := range u.dates {
			used[strings.ToLower(c)]++
		}
	}
	rank := func(c Column) (int, int, float64) {
		pref := len(datePrefer)
		for i, n := range datePrefer {
			if strings.EqualFold(c.Name, n) || strings.EqualFold(snake(c.Name), n) {
				pref = i
			}
		}
		if lateDate.MatchString(snake(c.Name)) {
			pref = len(datePrefer) + 1
		}
		return used[strings.ToLower(c.Name)], -pref, share[strings.ToLower(c.Name)]
	}
	sorted := append([]Column{}, cols...)
	sort.SliceStable(sorted, func(i, j int) bool {
		ui, pi, si := rank(sorted[i])
		uj, pj, sj := rank(sorted[j])
		if ui != uj {
			return ui > uj
		}
		if pi != pj {
			return pi > pj
		}
		if si != sj {
			return si > sj
		}
		return strings.ToLower(sorted[i].Name) < strings.ToLower(sorted[j].Name)
	})
	var alts []string
	for _, c := range sorted[1:] {
		if share[strings.ToLower(c.Name)] > 0 {
			alts = append(alts, c.Name)
		}
	}
	return sorted[0].Name, alts
}

// proposal builds the main definition and its alternatives from the
// usages of one measure.
func (d *discoverer) proposal(t *Table, base usage, uses []usage, mainDate string, altDates []string) Proposal {
	q := d.opt.Quote
	// Which filters may be part of a definition: ones in a view or routine,
	// or in two different queries. A filter seen once is a slice.
	seenIn := map[string]map[string]bool{}
	inDef := map[string]bool{}
	for _, u := range uses {
		for _, f := range u.filters {
			k := f.String()
			if u.ev.Kind != "history" {
				inDef[k] = true
			}
			if seenIn[k] == nil {
				seenIn[k] = map[string]bool{}
			}
			seenIn[k][u.stmt] = true
		}
	}
	defining := func(f sqlparse.Expr) bool {
		k := f.String()
		return inDef[k] || len(seenIn[k]) >= 2
	}
	cands := map[string]*candidate{}
	get := func(fs []sqlparse.Expr) *candidate {
		k := filterKey(fs)
		c, ok := cands[k]
		if !ok {
			c = &candidate{agg: base.agg, distinct: base.distinct, arg: base.arg, filters: fs, stmts: map[string]bool{}, aliases: map[string]int{}}
			cands[k] = c
		}
		return c
	}
	get(nil) // the unfiltered definition is always a candidate
	for _, u := range uses {
		var fs []sqlparse.Expr
		for _, f := range u.filters {
			if defining(f) {
				fs = append(fs, f)
			}
		}
		sort.Slice(fs, func(i, j int) bool { return fs[i].String() < fs[j].String() })
		c := get(fs)
		if u.ev.Kind == "history" {
			if !c.stmts[u.stmt] {
				c.stmts[u.stmt] = true
				c.ev = append(c.ev, u.ev)
			}
			c.runs += u.ev.Runs
		} else {
			c.ev = append(c.ev, u.ev)
		}
		if u.alias != "" {
			c.aliases[strings.ToLower(u.alias)]++
		}
	}
	var list []*candidate
	for _, c := range cands {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.items() != b.items() {
			return a.items() > b.items()
		}
		if a.runs != b.runs {
			return a.runs > b.runs
		}
		if len(a.filters) != len(b.filters) {
			return len(a.filters) < len(b.filters)
		}
		return filterKey(a.filters) < filterKey(b.filters)
	})
	// The agent's own example queries come first: the people who built
	// the agent wrote them. One that disagrees with another example, or
	// with a view or routine, is a conflict to settle, not a pick to make.
	var examples []*candidate
	defs := false
	for _, c := range list {
		ex, def := false, false
		for _, e := range c.ev {
			switch e.Kind {
			case "example":
				ex = true
			case "view", "routine":
				def = true
			}
		}
		if ex {
			examples = append(examples, c)
		} else if def {
			defs = true
		}
	}
	if len(examples) > 0 && examples[0] != list[0] {
		for i, c := range list {
			if c == examples[0] {
				rest := append(append([]*candidate{}, list[:i]...), list[i+1:]...)
				list = append([]*candidate{c}, rest...)
				break
			}
		}
	}
	main := list[0]
	expr := renderAgg(base, q)
	p := Proposal{Table: t.Name, Expr: expr, DateColumn: mainDate, agg: base.agg, distinct: base.distinct,
		argPlain: plainArg(base.arg), filterSQL: main.filters}
	p.Filter = renderFilters(main.filters, q)
	p.Evidence = mergeEvidence(main.ev, main.runs)
	switch {
	case len(examples) > 1:
		p.Grade, p.Conflict = "C", true
		p.Notes = append(p.Notes, fmt.Sprintf("Your agent's examples work this out %d different ways, so it isn't scored until you pick the one your team means.", len(examples)))
	case len(examples) == 1 && defs:
		p.Grade, p.Conflict = "C", true
		p.Notes = append(p.Notes, "Your agent's example works this out differently from a view or routine, so it isn't scored until you pick the one your team means.")
	case len(examples) == 1:
		p.Grade = "A"
	case len(p.Evidence) > 0:
		p.Grade = "B"
	default:
		p.Grade = "C"
	}
	// Name: the alias people use most, else one from the expression.
	alias := ""
	best := 0
	var aliases []string
	for _, c := range list {
		for a := range c.aliases {
			aliases = append(aliases, a)
		}
	}
	sort.Strings(aliases)
	for _, c := range list {
		for _, a := range aliases {
			if c.aliases[a] > best {
				alias, best = a, c.aliases[a]
			}
		}
	}
	p.Name = alias
	for _, c := range list[1:] {
		alt := Alt{Expr: expr, Filter: renderFilters(c.filters, q), Evidence: mergeEvidence(c.ev, c.runs)}
		alt.plain = filterPlain(c.filters, t)
		if alt.plain == "" {
			alt.plain = "with no filter"
		}
		alt.Label = alt.plain
		p.Alternatives = append(p.Alternatives, alt)
	}
	// A soft-delete column no view or query mentions: work out both.
	if len(main.filters) == 0 {
		for _, c := range t.Columns {
			if softDelete.MatchString(snake(c.Name)) {
				f := q(c.Name) + " IS NULL"
				plain := "leaving out deleted " + t.Short()
				if c.Kind == KindBool || strings.HasPrefix(strings.ToLower(c.Name), "is_") {
					f = q(c.Name) + " = " + boolFalse(c)
				}
				p.Alternatives = append(p.Alternatives, Alt{Label: plain, Expr: expr, Filter: f, plain: plain})
				p.Notes = append(p.Notes, t.Short()+" has "+c.Name+" and no view or query says whether deleted rows count, so both answers are worked out.")
			}
		}
	}
	for i, dc := range altDates {
		if i == 2 {
			break
		}
		p.Alternatives = append(p.Alternatives, Alt{Label: "by " + dc, Expr: expr, Filter: p.Filter, DateColumn: dc, plain: "by " + dc + " instead of " + mainDate})
	}
	return p
}

func boolFalse(c Column) string {
	if c.Kind == KindBool {
		return "FALSE"
	}
	return "0"
}

func renderAgg(u usage, q func(string) string) string {
	if u.arg == nil {
		return "COUNT(*)"
	}
	d := ""
	if u.distinct {
		d = "DISTINCT "
	}
	return u.agg + "(" + d + sqlparse.Render(u.arg, q) + ")"
}

func renderFilters(fs []sqlparse.Expr, q func(string) string) string {
	parts := make([]string, len(fs))
	for i, f := range fs {
		parts[i] = sqlparse.Render(f, q)
		if b, ok := f.(sqlparse.Bin); ok && b.Op == "OR" {
			parts[i] = "(" + parts[i] + ")"
		}
	}
	return strings.Join(parts, " AND ")
}

func mergeEvidence(ev []Evidence, runs int64) []Evidence {
	var out []Evidence
	var queries int64
	hist := 0
	for _, e := range ev {
		if e.Kind == "history" {
			hist++
			continue
		}
		out = append(out, Evidence{Kind: e.Kind, Name: e.Name})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind > out[j].Kind // views before routines
		}
		return out[i].Name < out[j].Name
	})
	queries = runs
	if hist > 0 {
		out = append(out, Evidence{Kind: "history", Runs: queries})
	}
	return out
}

// dimensions finds the fact table's dimensions, and those one many-to-one
// join away.
func (d *discoverer) dimensions(t *Table) ([]Dim, []Join, error) {
	var dims []Dim
	var joins []Join
	limit := int64(d.opt.DistinctCap)
	maxShare := int64(float64(t.Rows) * d.opt.DimShare)
	ok := func(tab *Table, c Column) (bool, error) {
		if c.Kind != KindText && c.Kind != KindBool {
			return false, nil
		}
		if n := snake(c.Name); isKey(tab, c.Name) || softDelete.MatchString(n) || flagName.MatchString(n) || privateName.MatchString(n) {
			return false, nil
		}
		n, err := d.p.Distinct(d.ctx, tab, c.Name, d.opt.DistinctCap)
		if err != nil {
			return false, err
		}
		// One value can't tell any rows apart.
		if n < 2 || n > limit || n > maxShare {
			return false, nil
		}
		if c.Kind == KindText {
			f, err := d.p.DistinctFolded(d.ctx, tab, c.Name, d.opt.DistinctCap)
			if err != nil {
				return false, err
			}
			if f != n {
				d.res.Declined = append(d.res.Declined, Decline{What: tab.Name + "." + c.Name,
					Why: "Some of its values differ only in capitals or spaces, like 'North' and 'north ', so a question about one of them has no single right answer."})
				return false, nil
			}
		}
		return true, nil
	}
	for _, c := range t.Columns {
		good, err := ok(t, c)
		if err != nil {
			return nil, nil, err
		}
		if good {
			dims = append(dims, Dim{Name: c.Name, Column: c.Name, Table: t.Name})
		}
	}
	fks, err := d.foreignKeys(t)
	if err != nil {
		return nil, nil, err
	}
	// Join each table once: two joins to one table, like film to language
	// for language_id and original_language_id, would make its columns
	// ambiguous. A key named like the column it points to comes first,
	// then the one filled in most often.
	var keyCols []string
	for _, fk := range fks {
		keyCols = append(keyCols, fk.Cols[0])
	}
	filled, err := d.p.NonNull(d.ctx, t, keyCols)
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(fks, func(i, j int) bool {
		si, sj := sameCols(fks[i].Cols, fks[i].RefCols), sameCols(fks[j].Cols, fks[j].RefCols)
		if si != sj {
			return si
		}
		if fi, fj := filled[strings.ToLower(fks[i].Cols[0])], filled[strings.ToLower(fks[j].Cols[0])]; fi != fj {
			return fi > fj
		}
		// The same on every database, whatever order it lists keys in.
		return strings.ToLower(strings.Join(fks[i].Cols, ",")) < strings.ToLower(strings.Join(fks[j].Cols, ","))
	})
	joined := map[string]string{}
	for _, fk := range fks {
		target := d.cat.Table(fk.Ref)
		if target == nil || target == t {
			continue
		}
		if first, ok := joined[strings.ToLower(target.Name)]; ok {
			d.res.Declined = append(d.res.Declined, Decline{What: "the join from " + t.Short() + " to " + target.Short() + " on " + strings.Join(fk.Cols, ", "),
				Why: t.Short() + " already joins " + target.Short() + " on " + first + ", and a second join to the same table would make its columns ambiguous."})
			continue
		}
		filter := ""
		unique, err := d.isUnique(target, fk.RefCols, "")
		if err != nil {
			return nil, nil, err
		}
		if !unique {
			// A slowly changing dimension: one row per key where it's current.
			for _, c := range target.Columns {
				if flagName.MatchString(snake(c.Name)) {
					f := d.opt.Quote(c.Name) + " = " + boolTrue(c)
					u, err := d.isUnique(target, fk.RefCols, f)
					if err != nil {
						return nil, nil, err
					}
					if u {
						filter, unique = f, true
					}
				}
			}
		}
		if !unique {
			d.res.Declined = append(d.res.Declined, Decline{What: "the join from " + t.Short() + " to " + target.Short(),
				Why: fmt.Sprintf("%s has more than one row for some %s, so joining would count %s rows more than once.", target.Short(), strings.Join(fk.RefCols, ", "), t.Short())})
			continue
		}
		j := Join{Table: target.Name, Filter: filter, Inferred: fk.Inferred}
		for i := range fk.Cols {
			j.On = append(j.On, [2]string{fk.Cols[i], fk.RefCols[i]})
		}
		added := false
		for _, c := range target.Columns {
			good, err := ok(target, c)
			if err != nil {
				return nil, nil, err
			}
			if good {
				dims = append(dims, Dim{Name: target.Short() + "." + c.Name, Column: c.Name, Table: target.Name})
				added = true
			}
		}
		if added {
			joins = append(joins, j)
			joined[strings.ToLower(target.Name)] = strings.Join(fk.Cols, ", ")
		}
	}
	return dims, joins, nil
}

// sameCols reports whether two column lists name the same columns.
func sameCols(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func boolTrue(c Column) string {
	if c.Kind == KindBool {
		return "TRUE"
	}
	return "1"
}

// foreignKeys gives the declared keys, and keys found by name that pass a
// full value check.
func (d *discoverer) foreignKeys(t *Table) ([]FK, error) {
	out := append([]FK{}, t.FKs...)
	declared := map[string]bool{}
	for _, f := range t.FKs {
		for _, c := range f.Cols {
			declared[strings.ToLower(c)] = true
		}
	}
	for _, c := range t.Columns {
		if declared[strings.ToLower(c.Name)] {
			continue
		}
		lc := strings.ToLower(c.Name)
		var stem string
		switch {
		case strings.HasSuffix(lc, "_id"):
			stem = strings.TrimSuffix(lc, "_id")
		default:
			continue
		}
		var targets []*Table
		for i := range d.cat.Tables {
			o := &d.cat.Tables[i]
			if o == t {
				continue
			}
			s := strings.ToLower(o.Short())
			if s == stem || s == stem+"s" || s == stem+"es" || (strings.HasSuffix(stem, "y") && s == stem[:len(stem)-1]+"ies") || s == "dim_"+stem {
				targets = append(targets, o)
			}
		}
		if len(targets) != 1 {
			continue // none, or the same name in two schemas: don't guess
		}
		o := targets[0]
		var key string
		if len(o.PK) == 1 {
			key = o.PK[0]
		} else if _, ok := o.Col("id"); ok {
			key = "id"
		} else if col, ok := o.Col(c.Name); ok {
			key = col.Name
		} else {
			continue
		}
		in, err := d.p.Included(d.ctx, t, []string{c.Name}, o, []string{key})
		if err != nil {
			return nil, err
		}
		if !in {
			d.res.Declined = append(d.res.Declined, Decline{What: "a key from " + t.Short() + "." + c.Name + " to " + o.Short(),
				Why: "The names match, but some values of " + c.Name + " aren't in " + o.Short() + "." + key + ", so it isn't treated as a key."})
			continue
		}
		out = append(out, FK{Cols: []string{c.Name}, Ref: o.Name, RefCols: []string{key}, Inferred: true})
	}
	return out, nil
}

// duplicates checks a table with no primary key for repeated ids.
func (d *discoverer) duplicates(t *Table) (note, alt string, err error) {
	if len(t.PK) > 0 {
		return "", "", nil
	}
	for _, name := range []string{"id", t.Short() + "_id", strings.TrimSuffix(t.Short(), "s") + "_id"} {
		c, ok := t.Col(name)
		if !ok {
			continue
		}
		u, err := d.isUnique(t, []string{c.Name}, "")
		if err != nil {
			return "", "", err
		}
		if !u {
			return t.Short() + " has rows with the same " + c.Name + ", which COUNT(*) counts more than once.", c.Name, nil
		}
		return "", "", nil
	}
	return t.Short() + " has no primary key, so repeated rows would be counted more than once.", "", nil
}

// fiscal reads the fiscal year from a calendar table, when there is one:
// its first month when every fiscal year starts on the 1st of the same
// month, or else, when the table is a clean 4-4-5, 4-5-4 or 5-4-4
// calendar with a row for every day, the table itself. Anything else is
// declined with the reason.
func (d *discoverer) fiscal() {
	start := 0
	var spec *retailcal.Spec
	var rc *model.RetailCalendar
	for i := range d.cat.Tables {
		t := &d.cat.Tables[i]
		var date, period, year, qtr, week string
		for _, c := range t.Columns {
			if c.Kind == KindDate && date == "" {
				date = c.Name
			}
			if c.Kind != KindNumber {
				continue
			}
			switch {
			case fiscalPeriod.MatchString(c.Name):
				period = c.Name
			case fiscalYear.MatchString(c.Name):
				year = c.Name
			case fiscalQtr.MatchString(c.Name):
				qtr = c.Name
			case fiscalWeek.MatchString(c.Name):
				week = c.Name
			}
		}
		for _, n := range calDateName {
			if c, ok := t.Col(n); ok && c.Kind == KindDate {
				date = c.Name
				break
			}
		}
		if date == "" || period == "" {
			continue
		}
		what := "the fiscal calendar in " + t.Short()
		minM, maxM, minD, maxD, err := d.p.FirstPeriod(d.ctx, t, date, period)
		if err != nil {
			d.res.Declined = append(d.res.Declined, Decline{What: what, Why: "Countermark couldn't read it: " + err.Error()})
			continue
		}
		if minM == 0 {
			continue
		}
		if minM == maxM && minD == 1 && maxD == 1 {
			start = minM
			break
		}
		if year == "" {
			d.res.Declined = append(d.res.Declined, Decline{What: what,
				Why: "Its fiscal periods don't start on the 1st of the same month each year, and it has no fiscal year column to read a 4-4-5 or 53-week calendar from. Countermark asks about calendar years only."})
			continue
		}
		s := retailcal.Spec{Table: t.Name, Date: date, Year: year, Period: period, Quarter: qtr, Week: week}
		rows, err := d.p.CalendarRows(d.ctx, t, s)
		if err != nil {
			d.res.Declined = append(d.res.Declined, Decline{What: what, Why: "Countermark couldn't read it: " + err.Error()})
			continue
		}
		c, err := retailcal.Check(s, rows)
		if err != nil {
			d.res.Declined = append(d.res.Declined, Decline{What: what,
				Why: "Its fiscal periods don't start on the 1st of the same month each year, and it isn't a 4-4-5, 4-5-4 or 5-4-4 calendar Countermark can read: " +
					lowerFirst(err.Error()) + " Countermark asks about calendar years only."})
			continue
		}
		spec, rc = &s, c
		break
	}
	if start > 1 {
		for i := range d.res.Proposals {
			d.res.Proposals[i].FiscalStart = start
		}
	}
	if spec != nil {
		d.useCalendar(*spec, rc)
	}
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// useCalendar gives every proposal the retail calendar, when the calendar
// has a row for every date in the proposal's table. Where it doesn't, the
// calendar is declined for that table, naming the dates it lacks.
func (d *discoverer) useCalendar(s retailcal.Spec, rc *model.RetailCalendar) {
	cal := d.cat.Table(s.Table)
	what := "quarters and periods"
	if s.Week != "" {
		what = "quarters, periods and weeks"
	}
	covered := map[string]bool{}
	for i := range d.res.Proposals {
		p := &d.res.Proposals[i]
		k := strings.ToLower(p.Table + "|" + p.DateColumn)
		ok, seen := covered[k]
		if !seen {
			t := d.cat.Table(p.Table)
			decline := func(why string) {
				d.res.Declined = append(d.res.Declined, Decline{What: "the fiscal calendar in " + cal.Short() + " for " + t.Short(), Why: why})
			}
			n, first, err := d.p.Missing(d.ctx, t, p.DateColumn, s, 5)
			switch {
			case err != nil:
				decline("Countermark couldn't check that it has every date in " + t.Short() + "." + p.DateColumn + ": " + err.Error())
			case n > 0:
				decline(retailcal.MissingReason(t.Name, p.DateColumn, s, n, first) +
					" Countermark uses a calendar table only when it has every date, so it asks about calendar years only for " + t.Short() + ".")
			default:
				ok = true
			}
			covered[k] = ok
		}
		if !ok {
			continue
		}
		c := s
		p.Calendar = &c
		p.Notes = append(p.Notes, "Fiscal "+what+" come from "+retailcal.Describe(s, rc)+", joined on "+p.DateColumn+".")
	}
}

// name gives every proposal a name: its alias, or one from what it adds
// up, made unique with the table's name.
func (d *discoverer) name() {
	ps := d.res.Proposals
	for i := range ps {
		if ps[i].Name == "" {
			ps[i].Name = defaultName(&ps[i])
		}
		ps[i].Name = cleanName(ps[i].Name)
	}
	// Two of the agent's examples that give one name to two different
	// expressions: neither is picked.
	fromExample := map[string][]int{}
	var order []string
	for i := range ps {
		if ps[i].Grade == "A" {
			k := strings.ToLower(ps[i].Name)
			if _, ok := fromExample[k]; !ok {
				order = append(order, k)
			}
			fromExample[k] = append(fromExample[k], i)
		}
	}
	for _, k := range order {
		idx := fromExample[k]
		if len(idx) < 2 {
			continue
		}
		var exprs []string
		for _, i := range idx {
			exprs = append(exprs, ps[i].Expr)
		}
		for _, i := range idx {
			ps[i].Grade, ps[i].Conflict = "C", true
			ps[i].Notes = append(ps[i].Notes, "Your agent's examples work out "+ps[i].Name+" as "+strings.Join(exprs, " and as ")+
				", so it isn't scored until you pick the one your team means.")
		}
	}
	count := map[string]int{}
	for _, p := range ps {
		count[strings.ToLower(p.Name)]++
	}
	for i := range ps {
		if count[strings.ToLower(ps[i].Name)] > 1 {
			short := ps[i].Table
			if j := strings.LastIndex(short, "."); j >= 0 {
				short = short[j+1:]
			}
			ps[i].Name = cleanName(short + "_" + ps[i].Name)
		}
	}
	// Still the same: number them, in their sorted order.
	seen := map[string]int{}
	for i := range ps {
		k := strings.ToLower(ps[i].Name)
		seen[k]++
		if seen[k] > 1 {
			ps[i].Name = fmt.Sprintf("%s_%d", ps[i].Name, seen[k])
		}
	}
	for i := range ps {
		for j := range ps[i].Alternatives {
			if ps[i].Alternatives[j].plain == "" {
				ps[i].Alternatives[j].plain = ps[i].Alternatives[j].Label
			}
		}
		ps[i].Explain = Explain(ps[i])
	}
}

func defaultName(p *Proposal) string {
	short := p.Table
	if j := strings.LastIndex(short, "."); j >= 0 {
		short = short[j+1:]
	}
	switch {
	case p.agg == "COUNT" && p.argPlain == "rows":
		return "number_of_" + short
	case p.agg == "COUNT" && p.distinct:
		return "distinct_" + p.argPlain
	case p.agg == "AVG":
		return "average_" + p.argPlain
	}
	return p.argPlain
}

var notName = regexp.MustCompile(`[^\pL\pN_ ]+`)

func cleanName(s string) string {
	s = strings.Trim(notName.ReplaceAllString(s, "_"), "_ ")
	if s == "" || !unicode.IsLetter([]rune(s)[0]) {
		s = "m_" + s
	}
	return s
}
