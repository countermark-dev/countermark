// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/countermark-dev/countermark/internal/model"
)

// Cause keys. They're stable: they go in run files and JSON output.
const (
	CauseWrongMeasure = "wrong-measure"
	CauseFiscal       = "fiscal-calendar"
	CauseFilterValue  = "filter-value"
	CauseMissedFilter = "missed-filter"
	CauseUnits        = "units"
	CauseDoubleCount  = "double-count"
	CauseRounding     = "rounding"
	// CauseChangeCount: a percent change answered as a count. Unclear, not
	// fail: the question can be read either way.
	CauseChangeCount = "change-count"
	// CausePeriod: "last month" answered for another month.
	CausePeriod  = "other-period"
	CauseUnknown = "unknown"
	// CauseUnreadable: the agent shared a Python query that Countermark
	// couldn't read, so it names no cause.
	CauseUnreadable = "unreadable"
	// CauseNoAnswer: the agent's query is readable but works nothing out.
	CauseNoAnswer = "no-answer"
	// CauseUnclear: the agent's query was read and nothing in it explains
	// the number.
	CauseUnclear = "unclear"
	// CauseFlip: the question was asked more than once (run --repeat) and
	// the answers differed. Agent holds the number of different answers,
	// Right the number of runs that got an answer.
	CauseFlip = "flipped"
	// CauseNoAccess: the agent said it can't reach the data, so the
	// question wasn't answered. The result is Errored, not Fail: the
	// identity the agent runs as needs access, the agent isn't wrong.
	CauseNoAccess = "no-access"
	// CauseDefinition: the answer matches another definition of the
	// measure that the database also supports, with less evidence. The
	// result is Ambiguous, not Fail. Agent holds the definition the agent
	// used, Right the one the evidence supports.
	CauseDefinition = "definition"
	// CauseMisreported: the agent's own query, run on the data, gives the
	// right answer, but the reply says something else. Agent holds the
	// number in the reply, Right the number the query gives.
	CauseMisreported = "misreported"
)

// Named reports whether the cause says what went wrong, rather than
// that it couldn't be worked out.
func (c Cause) Named() bool {
	switch c.Key {
	case "", CauseUnknown, CauseUnreadable, CauseNoAnswer, CauseUnclear:
		return false
	}
	return true
}

// Cause explains one failure.
type Cause struct {
	Key   string
	Agent string // what the agent used, for example "Sales Amount" or "UK"
	Right string // what it should have used
	Spans []model.Span
}

// GroupKey groups failures with the same cause and the same mix-up.
// Mistakes about periods group by kind and direction, not by the periods.
func (c Cause) GroupKey() string {
	switch {
	case c.Key == CauseFiscal && c.periods():
		if c.calendarAsked() {
			return c.Key + "|fiscal|calendar"
		}
		return c.Key + "|calendar|fiscal"
	case c.Key == CausePeriod, c.Key == CauseChangeCount, c.Key == CauseFlip:
		return c.Key
	}
	return c.Key + "|" + c.Agent + "|" + c.Right
}

// calendarAsked reports whether the question asked about the calendar year.
func (c Cause) calendarAsked() bool { return strings.HasPrefix(c.Right, "calendar") }

// Short is the terminal form: `wrong measure (Sales Amount ≠ Revenue)`.
func (c Cause) Short() string {
	switch c.Key {
	case CauseWrongMeasure:
		return fmt.Sprintf("wrong measure (%s ≠ %s)", c.Agent, c.Right)
	case CauseFilterValue:
		return fmt.Sprintf("filter value (%q ≠ %q)", c.Agent, c.Right)
	case CauseFiscal:
		if c.periods() {
			return fmt.Sprintf("answered for %s, asked about %s", c.Agent, c.Right)
		}
		return "fiscal year read as calendar year"
	case CausePeriod:
		return fmt.Sprintf("answered for %s, not %s", c.Agent, c.Right)
	case CauseChangeCount:
		return "change as a count, not a percent"
	case CauseMissedFilter:
		return fmt.Sprintf("missed a filter (%s)", c.Right)
	case CauseUnits:
		if c.Agent != "" {
			return fmt.Sprintf("units (%s, not %s)", c.Agent, c.Right)
		}
		return "units"
	case CauseDoubleCount:
		return "double count (rows, not distinct)"
	case CauseRounding:
		return "rounding"
	case CauseUnreadable:
		return "couldn't read the Python query"
	case CauseFlip:
		return "different answers between runs"
	case CauseNoAccess:
		return "agent can't access the data"
	case CauseNoAnswer:
		return "the query works nothing out"
	case CauseUnclear:
		return "nothing in the query explains it"
	case CauseDefinition:
		return fmt.Sprintf("another definition (%s, not %s)", c.Agent, c.Right)
	case CauseMisreported:
		return fmt.Sprintf("its query gives %s, the reply says %s", c.Right, c.Agent)
	default:
		return "unknown"
	}
}

// Long is the report heading: `Wrong measure: Sales Amount used for revenue`.
func (c Cause) Long() string {
	switch c.Key {
	case CauseWrongMeasure:
		return fmt.Sprintf("Wrong measure: %s used for %s", c.Agent, lowerFirst(c.Right))
	case CauseFilterValue:
		return fmt.Sprintf("Filter value: %q vs %q", c.Agent, c.Right)
	case CauseFiscal:
		if c.periods() && c.calendarAsked() {
			return "Calendar year read as fiscal year"
		}
		return "Fiscal year read as calendar year"
	case CausePeriod:
		return "Answered for a different period"
	case CauseChangeCount:
		return "Answered the change as a count, not a percent"
	case CauseMissedFilter:
		return fmt.Sprintf("Missed a filter on %s", c.Right)
	case CauseUnits:
		if c.Agent != "" {
			return fmt.Sprintf("Units: %s instead of %s", c.Agent, c.Right)
		}
		return "Units"
	case CauseDoubleCount:
		return "Double count: counted rows, not distinct values"
	case CauseRounding:
		return "Rounding"
	case CauseUnreadable:
		return "Unclear: couldn't read this Python query."
	case CauseFlip:
		return "Different answers between runs"
	case CauseNoAccess:
		return "Agent can't access the data"
	case CauseNoAnswer:
		return "Unclear: the agent's query doesn't work out an answer"
	case CauseUnclear:
		return "Unclear: nothing in the agent's query explains the number"
	case CauseDefinition:
		return fmt.Sprintf("Another definition: the answer matches %s, the evidence supports %s", c.Agent, c.Right)
	case CauseMisreported:
		return "Misreported: the agent's query is right, the reply isn't"
	default:
		return "Cause unknown: the agent didn't share its query"
	}
}

// Label is the plain cause name used in tables: `wrong measure`.
func (c Cause) Label() string {
	switch c.Key {
	case CauseFiscal:
		return "fiscal vs calendar year"
	case CauseMissedFilter:
		return "missed filter"
	case CauseDoubleCount:
		return "double count"
	case CausePeriod:
		return "different period"
	case CauseChangeCount:
		return "change as a count"
	case CauseUnreadable:
		return "unreadable query"
	case CauseNoAnswer:
		return "no answer in query"
	case CauseFlip:
		return "different answers between runs"
	case CauseNoAccess:
		return "agent can't access the data"
	case CauseDefinition:
		return "another definition"
	case CauseMisreported:
		return "misreported result"
	default:
		return strings.ReplaceAll(c.Key, "-", " ")
	}
}

// Explain is the "Why" and "Fix" lines shown under a failure in the report.
func (c Cause) Explain() (why, fix string) {
	switch c.Key {
	case CauseWrongMeasure:
		return fmt.Sprintf("The agent used %s where the question needs %s.", c.Agent, c.Right),
			fmt.Sprintf("tell the agent %q, or add this as an example query.", c.Right+" means the ["+c.Right+"] measure")
	case CauseFilterValue:
		return fmt.Sprintf("The agent filtered on %q, but the data says %q.", c.Agent, c.Right),
			fmt.Sprintf("tell the agent that %q is written %q in the data.", c.Agent, c.Right)
	case CauseFiscal:
		if c.periods() {
			why = fmt.Sprintf("The agent answered for %s, but the question asks about %s.", c.Agent, c.Right)
			if c.calendarAsked() {
				return why, "tell the agent that a year on its own means the calendar year, and to answer for the fiscal year only when the question says fiscal."
			}
			return why, "tell the agent which month the fiscal year starts in, and that quarters mean fiscal quarters."
		}
		return "The agent used calendar dates where the business uses a fiscal year.",
			"tell the agent which month the fiscal year starts in, and that quarters mean fiscal quarters."
	case CausePeriod:
		return fmt.Sprintf("The agent answered for %s, but the question means %s.", c.Agent, c.Right),
			`tell the agent that "last month" and "last quarter" mean the full period before the one today is in.`
	case CauseChangeCount:
		return "The question asks for a percent change. The agent gave the difference as a count.",
			"tell the agent to give changes as a percent, or ask for the count in the question."
	case CauseMissedFilter:
		return fmt.Sprintf("The agent's query has no filter on %s.", c.Right),
			"add an example query that filters this way."
	case CauseUnits:
		return "The number is in the wrong unit.", "tell the agent how this measure is formatted."
	case CauseDoubleCount:
		return "The agent counted every row instead of distinct values.", "tell the agent to count distinct values for this measure."
	case CauseRounding:
		return "The answer was rounded too far.", "ask the agent to give more precise numbers."
	case CauseUnreadable:
		return "Countermark couldn't read this Python query, so it doesn't guess a cause.", "look at the agent's query and reply."
	case CauseFlip:
		return fmt.Sprintf("Gave %s different answers in %s runs. Asked the same question, the agent doesn't always take the same path to the answer.", c.Agent, c.Right),
			"make the agent's instructions say exactly how to answer this kind of question, then ask it again with --repeat to check it gives one answer every time."
	case CauseNoAccess:
		return "The agent said it doesn't have access to the data it needs, so it didn't answer.", NoAccessFix + " Then ask again: countermark run --resume."
	case CauseDefinition:
		return fmt.Sprintf("The agent's number matches the measure %s. The evidence supports %s.", c.Agent, c.Right),
			"decide which definition your team means, tell the agent, and keep that one in countermark.yaml."
	case CauseNoAnswer:
		return "The agent's query doesn't work out an answer, so there's nothing in it to compare.", "look at the reply: the agent may be missing data it needs."
	case CauseUnclear:
		return "Countermark read the agent's query and found nothing that explains the number.", "look at the reply, then add an example query for this question."
	case CauseMisreported:
		return fmt.Sprintf("The agent's own query, run on your data, gives %s, the right answer. The reply says %s.", c.Right, c.Agent),
			"tell the agent to report the number its query returns, without rounding, converting or rewording it."
	default:
		return "The agent didn't share its query, so the cause can't be worked out.", "look at the reply, then add an example query for this question."
	}
}

// periods reports whether Agent and Right name periods ("fiscal 2026"),
// not just "calendar" and "fiscal".
func (c Cause) periods() bool {
	return strings.ContainsAny(c.Agent, "0123456789") && strings.ContainsAny(c.Right, "0123456789")
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if len(r) > 1 && unicode.IsUpper(r[1]) {
		return s // keeps acronyms like "AOV"
	}
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

// Explainer labels failure causes by comparing each test's query with the
// agent's. measures maps measure names to their definitions, when known.
func Explainer(measures map[string]string) func(t model.Test, r model.Result) Cause {
	return func(t model.Test, r model.Result) Cause {
		return ExplainFailure(t, t.QueryText, r, measures)
	}
}

// ExplainFailure labels the cause of a failed result by comparing queries, then numbers.
// measures maps measure names to their definitions, when known, so a measure
// reference can be compared with what the agent wrote out by hand.
func ExplainFailure(t model.Test, expectedQuery string, res model.Result, measures map[string]string) Cause {
	if strings.TrimSpace(res.AgentQuery) == "" {
		return Cause{Key: CauseUnknown}
	}
	if pythonDialect(res.AgentDialect) {
		return explainPython(t, expectedQuery, res, measures)
	}
	if strings.TrimSpace(expectedQuery) == "" {
		return Cause{Key: CauseUnknown}
	}
	exp := features(expectedQuery)
	got := features(res.AgentQuery)
	if !queryDialect(res.AgentDialect) || len(got.aggs) == 0 {
		// The agent's query isn't DAX, SQL or Python, or has no aggregation
		// to compare. Comparing it would only invent a cause, so look at the
		// numbers alone.
		return numberCause(t, res)
	}

	// The measure or aggregation.
	if !sameStrings(exp.aggKeys(), got.aggKeys()) && !writtenOut(exp, got, measures) {
		e, g := exp.firstAgg(), got.firstAgg()
		// Look inside a measure's definition: [Customers] is DISTINCTCOUNT(Sales[CustomerKey]).
		inner := e
		if def, ok := measures[e.arg]; ok && e.fn == "measure" {
			if d := features(def).firstAgg(); d.fn != "" {
				inner = d
			}
		}
		if inner.fn == "distinctcount" && (g.fn == "count" || g.fn == "countrows") && sameColumn(inner.arg, g.arg) {
			return Cause{Key: CauseDoubleCount, Agent: g.display(), Right: e.display(), Spans: []model.Span{g.span}}
		}
		if e.fn == "distinctcount" && (g.fn == "count" || g.fn == "countrows") {
			return Cause{Key: CauseDoubleCount, Agent: g.display(), Right: e.display(), Spans: []model.Span{g.span}}
		}
		if e.fn == "distinct" && g.fn == "count" {
			return Cause{Key: CauseDoubleCount, Agent: g.display(), Right: e.display(), Spans: []model.Span{g.span}}
		}
		c := Cause{Key: CauseWrongMeasure, Agent: g.display(), Right: e.display()}
		if g.span.End > 0 {
			c.Spans = []model.Span{g.span}
		}
		if isRate(t, e) && !isRate(t, g) && t.Unit == model.UnitPercent && !answeredAsRate(res) {
			c.Key = CauseUnits
			c.Agent, c.Right = "a count", "a rate"
		}
		return c
	}

	// Filters.
	for _, col := range exp.filterCols() {
		ef := exp.filters[col]
		gf, ok := got.filters[col]
		if ok {
			if !strings.EqualFold(ef.value, gf.value) {
				return Cause{Key: CauseFilterValue, Agent: gf.value, Right: ef.value, Spans: []model.Span{gf.span}}
			}
			continue
		}
		if isFiscalCol(col) {
			if cal := got.calendarFilters(); len(cal) > 0 {
				c := Cause{Key: CauseFiscal, Agent: "calendar", Right: "fiscal"}
				for _, f := range cal {
					c.Spans = append(c.Spans, f.span)
				}
				return c
			}
		}
		return Cause{Key: CauseMissedFilter, Right: ef.display}
	}

	// Same query shape: look at the numbers.
	return numberCause(t, res)
}

// queryDialect reports whether Countermark can compare a query in this
// dialect with the expected one. Unknown (empty) is tried.
func queryDialect(d string) bool {
	d = strings.ToLower(d)
	return d == "" || d == "dax" || strings.Contains(d, "sql")
}

// answeredAsRate reports whether the agent's number reads as a rate: written
// with a percent sign, or a fraction between -1 and 1.
func answeredAsRate(res model.Result) bool {
	if strings.Contains(res.GotText, "%") {
		return true
	}
	return res.Got.Num != nil && math.Abs(*res.Got.Num) <= 1
}

// numberCause labels a failure from the numbers alone: off by a power of
// ten is units, a few percent is rounding, if the number as the agent wrote
// it is the right answer rounded to the digits it shows.
func numberCause(t model.Test, res model.Result) Cause {
	if res.Got.Num != nil && t.Expected.Num != nil {
		g, e := *res.Got.Num, *t.Expected.Num
		if e != 0 && g != 0 {
			ratio := math.Abs(g / e)
			for _, f := range []float64{1e3, 1e6, 1e9, 100, 1e-2, 1e-3, 1e-6} {
				if math.Abs(ratio-f)/f < 0.01 {
					return Cause{Key: CauseUnits}
				}
			}
			if math.Abs(g-e)/math.Abs(e) < 0.05 && roundsTo(e, g, res.GotText) {
				return Cause{Key: CauseRounding}
			}
		}
	}
	return Cause{Key: CauseUnknown}
}

// writtenNumberRe finds the digits of a number as the agent wrote it.
var writtenNumberRe = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?`)

// roundsTo says whether got, written as text, is right rounded to the
// significant digits text shows: "100" for 96.4 is, "13.86%" for 13.94% isn't.
// With no text to go by, it says yes.
func roundsTo(right, got float64, text string) bool {
	digits := strings.ReplaceAll(writtenNumberRe.FindString(text), ",", "")
	if strings.Contains(digits, ".") {
		digits = strings.TrimLeft(strings.ReplaceAll(digits, ".", ""), "0")
	} else {
		digits = strings.TrimRight(strings.TrimLeft(digits, "0"), "0")
	}
	if digits == "" {
		return true
	}
	half := 0.5 * math.Pow(10, math.Floor(math.Log10(math.Abs(got)))-float64(len(digits))+1)
	return math.Abs(got-right) <= half*(1+1e-9)
}

func isRate(t model.Test, a agg) bool {
	return strings.Contains(strings.ToLower(a.display()), "rate") || strings.Contains(strings.ToLower(a.display()), "%")
}

func isFiscalCol(col string) bool { return strings.Contains(col, "fiscal") }

func sameColumn(a, b string) bool { return normCol(a) == normCol(b) }

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// agg is one measure reference or aggregation in a query.
type agg struct {
	fn   string // "measure", "sum", "count", "distinctcount", ...
	arg  string // measure name or column
	span model.Span
}

func (a agg) key() string { return a.fn + ":" + strings.ToLower(a.arg) }

func (a agg) display() string {
	if a.fn == "measure" {
		return a.arg
	}
	_, col, ok := model.ParseRef(strings.ReplaceAll(a.arg, "'", ""))
	if !ok {
		if i := strings.LastIndex(a.arg, "."); i >= 0 {
			col = a.arg[i+1:]
		} else {
			col = a.arg
		}
	}
	return splitWords(strings.Trim(col, "`\"[]"))
}

// splitWords turns SalesAmount or sales_amount into "Sales Amount".
func splitWords(s string) string {
	s = strings.ReplaceAll(s, "_", " ")
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(rs[i-1]) {
			b.WriteRune(' ')
		}
		if i == 0 || rs[i-1] == ' ' {
			r = unicode.ToUpper(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

type filter struct {
	value   string
	display string
	span    model.Span
}

type queryFeatures struct {
	aggs    []agg
	filters map[string]filter // normalised column to filter
}

func (q queryFeatures) aggKeys() []string {
	seen := map[string]bool{}
	var out []string
	for _, a := range q.aggs {
		if !seen[a.key()] {
			seen[a.key()] = true
			out = append(out, a.key())
		}
	}
	sort.Strings(out)
	return out
}

func (q queryFeatures) firstAgg() agg {
	if len(q.aggs) == 0 {
		return agg{}
	}
	return q.aggs[0]
}

func (q queryFeatures) filterCols() []string {
	out := make([]string, 0, len(q.filters))
	for k := range q.filters {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (q queryFeatures) calendarFilters() []filter {
	var out []filter
	for _, col := range q.filterCols() {
		if isFiscalCol(col) {
			continue
		}
		if strings.Contains(col, "quarter") || strings.Contains(col, "month") || strings.Contains(col, "date") || strings.HasSuffix(col, "year]") || strings.HasSuffix(col, ".year") {
			out = append(out, q.filters[col])
		}
	}
	return out
}

var (
	// SUM(Sales[SalesAmount]), DISTINCTCOUNT(Sales[CustomerKey]), COUNT(DISTINCT customer_id), MEASURE(revenue)
	aggRe = regexp.MustCompile(`(?i)\b(sumx|sum|countrows|countx|count|distinctcount|average|avg|min|max|measure)\s*\(\s*(distinct\s+)?([^()]*?)\s*\)`)
	// 'Product'[Category] = "Bikes", Product[Category] IN {"Bikes"}, p.category = 'Bikes', "Fiscal Quarter" = 'FQ3'
	filterRe = regexp.MustCompile(`(?i)((?:'[^']+'|[A-Za-z_][\w]*)\[[^\]]+\]|(?:[A-Za-z_][\w]*\.)?(?:"[^"]+"|` + "`[^`]+`" + `|[A-Za-z_][\w]*))\s*(=|\bIN\b)\s*(\{[^}]*\}|\([^)]*\)|"[^"]*"|'[^']*'|-?\d+(?:\.\d+)?)`)
	// A measure reference [Revenue] that isn't a column: not after a table name or quote.
	measureRe = regexp.MustCompile(`\[[^\]]+\]`)
)

func features(q string) queryFeatures {
	f := queryFeatures{filters: map[string]filter{}}
	covered := make([]bool, len(q))
	for _, m := range aggRe.FindAllStringSubmatchIndex(q, -1) {
		fn := strings.ToLower(q[m[2]:m[3]])
		arg := q[m[6]:m[7]]
		if m[4] >= 0 && fn == "count" {
			fn = "distinctcount"
		}
		if fn == "avg" {
			fn = "average"
		}
		if fn == "measure" {
			arg = strings.Trim(arg, "`\"[] ")
		}
		f.aggs = append(f.aggs, agg{fn: fn, arg: strings.TrimSpace(arg), span: model.Span{Start: m[0], End: m[1]}})
		for i := m[0]; i < m[1]; i++ {
			covered[i] = true
		}
	}
	for _, m := range measureRe.FindAllStringIndex(q, -1) {
		if covered[m[0]] {
			continue
		}
		if m[0] > 0 {
			prev := rune(q[m[0]-1])
			if prev == '\'' || prev == '_' || unicode.IsLetter(prev) || unicode.IsDigit(prev) {
				continue // a column: Table[Col] or 'Table'[Col]
			}
		}
		f.aggs = append(f.aggs, agg{fn: "measure", arg: q[m[0]+1 : m[1]-1], span: model.Span{Start: m[0], End: m[1]}})
	}
	for _, m := range filterRe.FindAllStringSubmatchIndex(q, -1) {
		col := normCol(q[m[2]:m[3]])
		if col == "" || strings.EqualFold(col, "row") {
			continue
		}
		val := strings.Trim(q[m[6]:m[7]], `"'{}() `)
		f.filters[col] = filter{value: val, display: displayCol(q[m[2]:m[3]]), span: model.Span{Start: m[0], End: m[1]}}
	}
	return f
}

// normCol makes 'Date'[Fiscal Quarter], Date[FiscalQuarter] and date.fiscal_quarter compare equal.
func normCol(s string) string {
	s = strings.ToLower(s)
	s = strings.NewReplacer("'", "", "\"", "", "`", "", " ", "", "_", "").Replace(s)
	if i := strings.Index(s, "["); i >= 0 {
		return s // table[column]
	}
	if i := strings.LastIndex(s, "."); i >= 0 {
		return s[:i] + "[" + s[i+1:] + "]"
	}
	return "[" + s + "]"
}

func displayCol(s string) string {
	s = strings.NewReplacer("'", "", "\"", "", "`", "").Replace(s)
	if i := strings.Index(s, "["); i >= 0 {
		return strings.TrimSuffix(s[i+1:], "]")
	}
	if i := strings.LastIndex(s, "."); i >= 0 {
		return splitWords(s[i+1:])
	}
	return s
}

// writtenOut reports whether the agent wrote a measure's definition out by
// hand, like DISTINCTCOUNT(Sales[CustomerKey]) for [Customers]. That is the
// same measure, not a wrong one.
func writtenOut(exp, got queryFeatures, measures map[string]string) bool {
	if len(exp.aggKeys()) != 1 || len(got.aggKeys()) != 1 {
		return false
	}
	e := exp.firstAgg()
	def, ok := measures[e.arg]
	if !ok || e.fn != "measure" {
		return false
	}
	// Only a one-aggregation definition can be written out this way. A ratio
	// like DIVIDE(SUM(a), SUM(b)) shares its first part with a plain SUM(a).
	df := features(def)
	if len(df.aggKeys()) != 1 {
		return false
	}
	return df.firstAgg().key() == got.firstAgg().key()
}
