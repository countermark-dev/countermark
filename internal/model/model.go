// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package model holds the types shared by every part of Countermark.
// It imports nothing from the rest of the module.
package model

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Grade says how far a test can be trusted.
type Grade string

const (
	GradeA Grade = "A" // semantic layers and verified or example queries
	GradeB Grade = "B" // question files written by people
	GradeC Grade = "C" // simple counts and sums on plain tables
)

// Valid reports whether g is one of A, B or C.
func (g Grade) Valid() bool { return g == GradeA || g == GradeB || g == GradeC }

// Unit says how a number should be read and shown.
type Unit string

const (
	UnitNumber   Unit = "number"
	UnitCount    Unit = "count"
	UnitCurrency Unit = "currency"
	UnitPercent  Unit = "percent" // stored as a fraction: 0.389 means 38.9%
	UnitList     Unit = "list"
)

// Measure is a named calculation in a semantic model.
type Measure struct {
	Name        string `json:"name" yaml:"name"`
	Table       string `json:"table,omitempty" yaml:"table,omitempty"`
	Expression  string `json:"expression,omitempty" yaml:"expression,omitempty"`
	Unit        Unit   `json:"unit,omitempty" yaml:"unit,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	// Spoken, when set, is how questions name the measure, for example
	// "revenue (orders_mv)" when two metric views both have Revenue.
	Spoken string `json:"spoken,omitempty" yaml:"spoken,omitempty"`
}

// Dimension is a column people filter or group by.
type Dimension struct {
	Table  string `json:"table" yaml:"table"`
	Column string `json:"column" yaml:"column"`
	// Noun is how people name one member, for example "product category".
	Noun string `json:"noun,omitempty" yaml:"noun,omitempty"`
	// Plural is how people name several, for example "product categories".
	Plural string `json:"plural,omitempty" yaml:"plural,omitempty"`
}

// Ref returns the Table[Column] form used in queries and test files.
func (d Dimension) Ref() string { return d.Table + "[" + d.Column + "]" }

// ParseRef splits "Table[Column]" into its parts.
func ParseRef(ref string) (table, column string, ok bool) {
	i := strings.Index(ref, "[")
	if i <= 0 || !strings.HasSuffix(ref, "]") {
		return "", "", false
	}
	return strings.Trim(ref[:i], "'"), ref[i+1 : len(ref)-1], true
}

// Calendar describes the date table of a model.
type Calendar struct {
	Table       string `json:"table" yaml:"table"`
	DateColumn  string `json:"date_column" yaml:"date_column"`
	Year        string `json:"year,omitempty" yaml:"year,omitempty"`
	Quarter     string `json:"quarter,omitempty" yaml:"quarter,omitempty"`
	Month       string `json:"month,omitempty" yaml:"month,omitempty"`
	FiscalYear  string `json:"fiscal_year,omitempty" yaml:"fiscal_year,omitempty"`
	FiscalQtr   string `json:"fiscal_quarter,omitempty" yaml:"fiscal_quarter,omitempty"`
	FiscalStart int    `json:"fiscal_start_month,omitempty" yaml:"fiscal_start_month,omitempty"` // 1 to 12, 0 when there's no fiscal calendar
	// First and Last bound the dates that have data.
	First time.Time `json:"first" yaml:"first"`
	Last  time.Time `json:"last" yaml:"last"`
	// How values are written in the year, quarter and month columns, learned
	// from the data. Empty means the sample model's: FY2026, FQ1, Q1, 2006-01.
	// The year formats take one number: "FY%d", "%d", or "FY%02d" for two digits.
	FiscalYearFormat string `json:"fiscal_year_format,omitempty" yaml:"fiscal_year_format,omitempty"`
	FiscalQtrFormat  string `json:"fiscal_quarter_format,omitempty" yaml:"fiscal_quarter_format,omitempty"`
	QuarterFormat    string `json:"quarter_format,omitempty" yaml:"quarter_format,omitempty"`
	// MonthFormat is a Go time layout, like "2006-01" or "January".
	MonthFormat string `json:"month_format,omitempty" yaml:"month_format,omitempty"`
	// FiscalNamedByStart is true when fiscal 2025 starts in 2025, not ends in it.
	FiscalNamedByStart bool `json:"fiscal_named_by_start,omitempty" yaml:"fiscal_named_by_start,omitempty"`
	// FiscalPeriod and FiscalWeek are the fields for a retail calendar's
	// fiscal periods and weeks, when it has them.
	FiscalPeriod string `json:"fiscal_period,omitempty" yaml:"fiscal_period,omitempty"`
	FiscalWeek   string `json:"fiscal_week,omitempty" yaml:"fiscal_week,omitempty"`
	// Retail is a 4-4-5, 4-5-4 or 5-4-4 calendar read from a calendar
	// table. With it, fiscal years, quarters, periods and weeks are the
	// table's, and FiscalStart is 0. Fiscal years are named as the table
	// names them.
	Retail *RetailCalendar `json:"retail,omitempty" yaml:"retail,omitempty"`
}

// RetailCalendar is a calendar of fiscal years of 52 or 53 weeks, each cut
// into periods of whole weeks.
type RetailCalendar struct {
	// Pattern is the weeks in each quarter's periods: "4-4-5", "4-5-4" or
	// "5-4-4", or "4-4-4-4" for 13 periods of 4 weeks.
	Pattern string       `json:"pattern" yaml:"pattern"`
	Periods int          `json:"periods" yaml:"periods"` // in a year: 12 or 13
	Years   []RetailYear `json:"years" yaml:"years"`
}

// RetailYear is one fiscal year of a retail calendar.
type RetailYear struct {
	Year    int            `json:"year" yaml:"year"`
	Start   time.Time      `json:"start" yaml:"start"`
	End     time.Time      `json:"end" yaml:"end"` // the last day, not the day after
	Weeks   int            `json:"weeks" yaml:"weeks"`
	Periods []RetailPeriod `json:"periods" yaml:"periods"`
}

// RetailPeriod is one fiscal period.
type RetailPeriod struct {
	Number  int       `json:"number" yaml:"number"`
	Quarter int       `json:"quarter,omitempty" yaml:"quarter,omitempty"` // 0 when quarters aren't known
	Start   time.Time `json:"start" yaml:"start"`
	End     time.Time `json:"end" yaml:"end"`
	Weeks   int       `json:"weeks" yaml:"weeks"`
}

// FiscalYearValue writes a fiscal year, given as the calendar year it ends in.
func (c *Calendar) FiscalYearValue(endYear int) string {
	y := endYear
	if c.FiscalNamedByStart {
		y--
	}
	return yearFormat(c.FiscalYearFormat, "FY%d", y)
}

// FiscalQtrValue writes a fiscal quarter number.
func (c *Calendar) FiscalQtrValue(q int) string { return numFormat(c.FiscalQtrFormat, "FQ%d", q) }

// QuarterValue writes a calendar quarter number.
func (c *Calendar) QuarterValue(q int) string { return numFormat(c.QuarterFormat, "Q%d", q) }

// MonthValue writes a month. MonthHasYear says whether the year is part of it.
func (c *Calendar) MonthValue(t time.Time) string {
	f := c.MonthFormat
	if f == "" {
		f = "2006-01"
	}
	return t.Format(f)
}

// MonthHasYear reports whether month values include the year. When they
// don't, a month question also filters on the year column.
func (c *Calendar) MonthHasYear() bool {
	return c.MonthFormat == "" || strings.Contains(c.MonthFormat, "2006") || strings.Contains(c.MonthFormat, "06")
}

func yearFormat(f, def string, y int) string {
	if f == "" {
		f = def
	}
	if strings.Contains(f, "%02d") {
		return fmt.Sprintf(f, y%100)
	}
	return fmt.Sprintf(f, y)
}

func numFormat(f, def string, n int) string {
	if f == "" {
		f = def
	}
	return fmt.Sprintf(f, n)
}

// HasFiscal reports whether the model has a fiscal calendar that differs from the calendar year.
func (c *Calendar) HasFiscal() bool {
	return c != nil && c.FiscalStart > 1 && c.FiscalYear != "" && c.FiscalQtr != ""
}

// HasRetail reports whether the model has a retail calendar read from a
// calendar table.
func (c *Calendar) HasRetail() bool {
	return c != nil && c.Retail != nil && len(c.Retail.Years) > 0 && c.FiscalYear != ""
}

// ExampleQuery is a question with a query someone already checked, such as a
// Fabric data agent example query, Genie example SQL or a Cortex verified query.
type ExampleQuery struct {
	Number   int    `json:"number" yaml:"number"`
	Question string `json:"question" yaml:"question"`
	Dialect  string `json:"dialect" yaml:"dialect"`
	Text     string `json:"text" yaml:"text"`
	// Unit of the answer, when known.
	Unit Unit `json:"unit,omitempty" yaml:"unit,omitempty"`
}

// Table is a plain table used in table mode.
type Table struct {
	Name    string   `json:"name" yaml:"name"`
	Columns []Column `json:"columns" yaml:"columns"`
}

// Column is one column of a plain table.
type Column struct {
	Name    string `json:"name" yaml:"name"`
	Numeric bool   `json:"numeric" yaml:"numeric"`
	// Key marks identifiers worth a distinct count.
	Key bool `json:"key" yaml:"key"`
}

// Catalog is everything a source knows: measures, dimensions, dates, example queries.
type Catalog struct {
	Name       string         `json:"name" yaml:"name"`
	Measures   []Measure      `json:"measures" yaml:"measures"`
	Dimensions []Dimension    `json:"dimensions" yaml:"dimensions"`
	Calendar   *Calendar      `json:"calendar,omitempty" yaml:"calendar,omitempty"`
	Examples   []ExampleQuery `json:"examples,omitempty" yaml:"examples,omitempty"`
	Tables     []Table        `json:"tables,omitempty" yaml:"tables,omitempty"`
}

// Measure finds a measure by name.
func (c *Catalog) Measure(name string) (Measure, bool) {
	for _, m := range c.Measures {
		if strings.EqualFold(m.Name, name) {
			return m, true
		}
	}
	return Measure{}, false
}

// Agg is an aggregation used by table-mode queries.
type Agg string

const (
	AggCount    Agg = "count"
	AggSum      Agg = "sum"
	AggDistinct Agg = "distinct"
)

// Query is a structured query that every engine can compile.
// Exactly one of Measure or Table is set.
type Query struct {
	Measure string `json:"measure,omitempty" yaml:"measure,omitempty"`
	// Filters maps Table[Column] to a value. Keys are kept sorted when written.
	Filters map[string]string `json:"filters,omitempty" yaml:"filters,omitempty"`
	// Top asks for the N members of By with the highest value of Measure.
	Top *Top `json:"top,omitempty" yaml:"top,omitempty"`
	// Change asks for the relative change of Measure from one period to another.
	Change *Change `json:"change,omitempty" yaml:"change,omitempty"`
	// Table mode.
	Table  string `json:"table,omitempty" yaml:"table,omitempty"`
	Agg    Agg    `json:"agg,omitempty" yaml:"agg,omitempty"`
	Column string `json:"column,omitempty" yaml:"column,omitempty"`
}

// Top is a ranked list.
type Top struct {
	By string `json:"by" yaml:"by"` // Table[Column]
	N  int    `json:"n" yaml:"n"`
}

// Change compares a measure across two values of one column, usually years.
type Change struct {
	On   string `json:"on" yaml:"on"` // Table[Column]
	From string `json:"from" yaml:"from"`
	To   string `json:"to" yaml:"to"`
}

// FilterKeys returns the filter columns in a stable order: other columns first,
// then date columns, the way people write queries.
func (q Query) FilterKeys() []string {
	keys := make([]string, 0, len(q.Filters))
	for k := range q.Filters {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		di, dj := isDateRef(keys[i]), isDateRef(keys[j])
		if di != dj {
			return !di
		}
		return keys[i] < keys[j]
	})
	return keys
}

func isDateRef(ref string) bool {
	t, _, _ := ParseRef(ref)
	t = strings.ToLower(t)
	return strings.Contains(t, "date") || strings.Contains(t, "calendar")
}

// Key is a stable text form of the query, used to spot two sources asking the same thing.
func (q Query) Key() string {
	var b strings.Builder
	if q.Table != "" {
		fmt.Fprintf(&b, "table:%s:%s:%s", q.Table, q.Agg, q.Column)
	} else {
		b.WriteString("measure:" + strings.ToLower(q.Measure))
	}
	for _, k := range q.FilterKeys() {
		fmt.Fprintf(&b, "|%s=%s", strings.ToLower(k), strings.ToLower(q.Filters[k]))
	}
	if q.Top != nil {
		fmt.Fprintf(&b, "|top:%s:%d", strings.ToLower(q.Top.By), q.Top.N)
	}
	if q.Change != nil {
		fmt.Fprintf(&b, "|change:%s:%s:%s", strings.ToLower(q.Change.On), q.Change.From, q.Change.To)
	}
	return b.String()
}

// Value is one cell of a result table.
type Value struct {
	Num  *float64 `json:"num,omitempty"`
	Text string   `json:"text,omitempty"`
}

// ResultTable is what an engine returns.
type ResultTable struct {
	Columns []string  `json:"columns"`
	Rows    [][]Value `json:"rows"`
}

// Answer is an expected answer: one number or an ordered list of names.
type Answer struct {
	Num  *float64 `json:"num,omitempty"`
	List []string `json:"list,omitempty"`
}

// IsZero reports whether the answer is empty.
func (a Answer) IsZero() bool { return a.Num == nil && len(a.List) == 0 }

// NumAnswer is a helper for a numeric answer.
func NumAnswer(v float64) Answer { return Answer{Num: &v} }

// Status marks tests that are kept out of a run.
type Status string

const (
	StatusActive   Status = ""
	StatusConflict Status = "conflict"
	// StatusStale: a relative question ("last month") whose right answer is
	// for an earlier period and couldn't be worked out again. Not asked.
	StatusStale Status = "stale"
)

// Test is one entry in tests/countermark.tests.yaml.
type Test struct {
	ID         string    `json:"id" yaml:"id"`
	Grade      Grade     `json:"grade" yaml:"grade"`
	Source     string    `json:"source" yaml:"source"`
	Kind       string    `json:"kind,omitempty" yaml:"kind,omitempty"` // single, filtered, change, top, fiscal, relative, example, file, table
	Question   string    `json:"question" yaml:"question"`
	Phrasings  []string  `json:"phrasings,omitempty" yaml:"phrasings,omitempty"`
	Query      *Query    `json:"query,omitempty" yaml:"query,omitempty"`
	QueryText  string    `json:"query_text,omitempty" yaml:"query_text,omitempty"`
	Unit       Unit      `json:"unit,omitempty" yaml:"unit,omitempty"`
	Expected   Answer    `json:"expected" yaml:"expected"`
	Tolerance  string    `json:"tolerance,omitempty" yaml:"tolerance,omitempty"`
	ComputedBy string    `json:"computed_by,omitempty" yaml:"computed_by,omitempty"`
	ComputedAt time.Time `json:"computed_at,omitempty" yaml:"computed_at,omitempty"`
	Status     Status    `json:"status,omitempty" yaml:"status,omitempty"`
	ConflictOf string    `json:"conflict_with,omitempty" yaml:"conflict_with,omitempty"`
	Notes      string    `json:"notes,omitempty" yaml:"notes,omitempty"`
	// Evidence says where a discovered measure's definition was found:
	// "Found in 3 views and 412 of your team's queries".
	Evidence string `json:"evidence,omitempty" yaml:"evidence,omitempty"`
	// Hash of what the test was built from, so gen can tell what changed.
	SourceHash string `json:"source_hash,omitempty" yaml:"source_hash,omitempty"`
	// Alternates are the answers common mistakes give. A wrong answer that
	// matches one is labelled with that mistake.
	Alternates []Alternate `json:"alternates,omitempty" yaml:"alternates,omitempty"`
	// Readings is set on a question whose measure was found from the
	// table's columns alone and has other plausible definitions. When one
	// of them gives a different number (an alternate with cause
	// "definition" that gen kept), the result is two readings, not a pass
	// or a fail, whatever the agent said.
	Readings bool `json:"two_readings,omitempty" yaml:"two_readings,omitempty"`
	// Relative is set on questions like "last month", whose right answer
	// depends on today's date.
	Relative *Relative `json:"relative,omitempty" yaml:"relative,omitempty"`
	// Origin is "history" for a question gen took from query history, and
	// HistoryQueries how many queries from history it is based on. The
	// text of those queries is never kept.
	Origin         string `json:"origin,omitempty" yaml:"origin,omitempty"`
	HistoryQueries int64  `json:"history_queries,omitempty" yaml:"history_queries,omitempty"`
}

// OriginHistory marks a test gen took from query history.
const OriginHistory = "history"

// FromHistory reports whether gen took the test from query history.
func (t Test) FromHistory() bool { return t.Origin == OriginHistory }

// HistoryNote is all a tests file or a report says about where a question
// from history came from: "based on 412 queries from history".
func HistoryNote(queries int64) string {
	if queries == 1 {
		return "based on 1 query from history"
	}
	return fmt.Sprintf("based on %d queries from history", queries)
}

// HistoryPeriod is the period a question from history asks about. Unit is
// empty when history kept no dates: gen then asks about the latest full
// year.
type HistoryPeriod struct {
	Unit string `json:"unit,omitempty"` // year, quarter, month, fiscal_year or fiscal_quarter
	Year int    `json:"year,omitempty"` // the calendar year, or the fiscal year by the year it ends in
	N    int    `json:"n,omitempty"`    // the quarter or month in the year
}

// HistoryPick is one question picked from query history: a measure, at
// most one filter value or grouping, and a period, with how many queries
// from history asked it. It holds no query text.
type HistoryPick struct {
	Measure string        `json:"measure"`
	Dim     string        `json:"dimension,omitempty"` // the dimension filtered or grouped by
	Value   string        `json:"value,omitempty"`     // the filter value; empty for a grouping
	Top     bool          `json:"top,omitempty"`       // a ranked list by Dim
	Period  HistoryPeriod `json:"period"`
	Queries int64         `json:"queries"`
}

// MeasureName returns the measure the test is about, if any.
func (t Test) MeasureName() string {
	if t.Query != nil {
		return t.Query.Measure
	}
	return ""
}

// GenOptions control question writing.
type GenOptions struct {
	Max       int
	Phrasings int
	Seed      int64
	// Now is used for relative periods such as "last month".
	Now time.Time
	// Values maps Table[Column] to sampled real values.
	Values map[string][]string
	// Plan sets how many tests of each kind to write. Empty means a default mix.
	Plan map[string]int
	// Taken holds query keys other sources already cover. Sources add to it.
	Taken map[string]bool
	// History holds the questions picked from query history, most asked
	// first. Each source writes the ones about its measures before the
	// rest of its plan.
	History []HistoryPick
}

// AgentInfo is what an agent says about itself.
type AgentInfo struct {
	Kind     string         `json:"kind"`
	Name     string         `json:"name"`
	Platform string         `json:"platform"`
	Location string         `json:"location,omitempty"` // workspace, space or account
	Sources  []string       `json:"sources,omitempty"`
	Examples []ExampleQuery `json:"examples,omitempty"`
}

// Reply is what an agent said.
type Reply struct {
	Text string `json:"text"`
	// Numbers is set when the agent returned structured results.
	Numbers []float64 `json:"numbers,omitempty"`
	// Rows is set when the agent returned a result table.
	Rows *ResultTable `json:"rows,omitempty"`
	// Query is the agent's own query, when the platform shares it.
	Query   string `json:"query,omitempty"`
	Dialect string `json:"dialect,omitempty"`
}

// Verdict is the result of one test.
type Verdict string

const (
	Pass    Verdict = "pass"
	Fail    Verdict = "fail"
	Unclear Verdict = "unclear"
	// Ambiguous: the answer matched another definition of the measure, one
	// with less evidence. Shown in its own section, not in the score.
	Ambiguous Verdict = "ambiguous"
	Errored   Verdict = "error"
)

// Result is one asked question.
type Result struct {
	TestID     string  `json:"test_id"`
	Question   string  `json:"question"`
	Verdict    Verdict `json:"verdict"`
	Got        Answer  `json:"got"`
	GotText    string  `json:"got_text,omitempty"` // the number as the agent wrote it
	Reply      string  `json:"reply"`
	AgentQuery string  `json:"agent_query,omitempty"`
	// AgentDialect is the agent query's language: "dax", "snowflake-sql",
	// "python". Empty when the agent didn't say.
	AgentDialect string `json:"agent_dialect,omitempty"`
	Cause        string `json:"cause,omitempty"`
	CauseAgent   string `json:"cause_agent,omitempty"` // what the agent used
	CauseRight   string `json:"cause_right,omitempty"` // what it should have used
	CauseText    string `json:"cause_detail,omitempty"`
	// AgentQueryValue is what the agent's own query returned when
	// Countermark ran it on the data, read-only. AgentQueryNote says what
	// that shows, or why it wasn't run.
	AgentQueryValue *float64      `json:"agent_query_value,omitempty"`
	AgentQueryNote  string        `json:"agent_query_note,omitempty"`
	Diff            []Span        `json:"diff,omitempty"` // parts of the agent's query that differ
	OffBy           float64       `json:"off_by,omitempty"`
	Error           string        `json:"error,omitempty"`
	Duration        time.Duration `json:"duration_ns"`
	// Attempts holds every answer when the question was asked more than once
	// (run --repeat). The fields above are then the combined result: a pass
	// only when every attempt passed, otherwise the first attempt that didn't.
	Attempts []Attempt `json:"attempts,omitempty"`
	// Answers is how many different answers the attempts gave. 2 or more
	// means the answer flipped between runs.
	Answers int `json:"answers,omitempty"`
	// Phrasings holds the answers to the test's other phrasings, when run
	// asked them (run --phrasings). They never change the verdict above,
	// which is always the main question's.
	Phrasings []PhrasingAnswer `json:"phrasings,omitempty"`
}

// PhrasingSensitive reports whether another phrasing of the question got a
// different answer from the main question.
func (r Result) PhrasingSensitive() bool {
	for _, p := range r.Phrasings {
		if p.Differs {
			return true
		}
	}
	return false
}

// PhrasingAnswer is the answer to one other phrasing of a question.
type PhrasingAnswer struct {
	Question string  `json:"question"`
	Verdict  Verdict `json:"verdict"`
	Got      Answer  `json:"got"`
	GotText  string  `json:"got_text,omitempty"`
	Reply    string  `json:"reply,omitempty"`
	Error    string  `json:"error,omitempty"`
	// Differs is set when this phrasing's answer is a clear number (or
	// list) that matches none of the main question's answers, within the
	// tolerance the scorer uses.
	Differs bool `json:"differs,omitempty"`
}

// Flipped reports whether a repeated question got different answers.
func (r Result) Flipped() bool { return r.Answers > 1 }

// Attempt is one of the answers to a question asked more than once.
type Attempt struct {
	Verdict Verdict `json:"verdict"`
	Got     Answer  `json:"got"`
	GotText string  `json:"got_text,omitempty"`
	Reply   string  `json:"reply,omitempty"`
	Error   string  `json:"error,omitempty"`
}

// Span marks a byte range in a query.
type Span struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Counts are the totals of a run.
type Counts struct {
	Pass      int `json:"pass"`
	Fail      int `json:"fail"`
	Unclear   int `json:"unclear"`
	Ambiguous int `json:"ambiguous"`
	Errors    int `json:"errors"`
	GradeC    int `json:"grade_c"`
	Conflicts int `json:"conflicts"`
	Skipped   int `json:"skipped"`
}

// Scored is the number of tests in the score.
func (c Counts) Scored() int { return c.Pass + c.Fail + c.Unclear }

// Run is one `countermark run`, saved in .countermark/runs.
type Run struct {
	ID        string        `json:"id"`
	Version   string        `json:"version"`
	Agent     AgentInfo     `json:"agent"`
	StartedAt time.Time     `json:"started_at"`
	Duration  time.Duration `json:"duration_ns"`
	Headline  []Grade       `json:"headline_grades"`
	Tolerance string        `json:"tolerance"`
	Gate      int           `json:"gate"`
	// Repeat is how many times each question was asked. 0 and 1 both mean once.
	Repeat int `json:"repeat,omitempty"`
	// Phrasings is the most other phrasings run asked for each question
	// (run --phrasings). 0 means only the main question was asked.
	Phrasings  int               `json:"phrasings,omitempty"`
	Score      int               `json:"score"`
	Counts     Counts            `json:"counts"`
	Tests      []Test            `json:"tests"`
	Results    []Result          `json:"results"`
	Finished   bool              `json:"finished"`
	SourceInfo map[string]string `json:"sources,omitempty"`
	// Provenance says what the run was made from, so countermark verify
	// can show nothing changed since.
	Provenance *Provenance `json:"provenance,omitempty"`
}

// Provenance is what a run was made from: the Countermark version, the
// config and test files, and the data, each as a fingerprint.
type Provenance struct {
	Version      string `json:"countermark_version"`
	ConfigSHA256 string `json:"config_sha256"`
	TestsSHA256  string `json:"tests_sha256"`
	// Data has one fingerprint per table the tests read.
	Data []DataPrint `json:"data"`
}

// DataPrint fingerprints one table: the whole-table value of each measure
// on it, worked out when the run started, and a hash of them all.
type DataPrint struct {
	Table  string         `json:"table"`
	Values []MeasureValue `json:"values"`
	SHA256 string         `json:"sha256"`
}

// MeasureValue is one measure's value over a whole table. Value is nil when
// the query failed or gave no number, and Error says why.
type MeasureValue struct {
	Measure string   `json:"measure"`
	Value   *float64 `json:"value"`
	Error   string   `json:"error,omitempty"`
}

// TruthSource reads one source of truth.
type TruthSource interface {
	Kind() string
	Grade() Grade
	Discover(ctx context.Context) (*Catalog, error)
	Tests(ctx context.Context, cat *Catalog, opt GenOptions) ([]Test, error)
}

// QueryEngine runs queries on a platform.
type QueryEngine interface {
	Dialect() string
	Compile(q Query) (string, error)
	Execute(ctx context.Context, text string) (*ResultTable, error)
	SampleValues(ctx context.Context, dim Dimension, n int) ([]string, error)
}

// BatchEngine is a QueryEngine that can run many queries in fewer calls.
// Each query gets its own result or error, in order.
type BatchEngine interface {
	ExecuteBatch(ctx context.Context, texts []string) ([]*ResultTable, []error)
}

// AgentClient talks to the agent under test.
type AgentClient interface {
	Describe(ctx context.Context) (*AgentInfo, error)
	Ask(ctx context.Context, question string) (*Reply, error)
}

// Alternate is the answer a common mistake gives: the other calendar, the
// change given as a count, the period before or after.
type Alternate struct {
	// Cause is the score package's cause key for the mistake.
	Cause string `json:"cause" yaml:"cause"`
	// Agent and Right name what was mixed up: "fiscal 2026" for "calendar 2026".
	Agent string `json:"agent" yaml:"agent"`
	Right string `json:"right" yaml:"right"`
	// Query gives the value; when Less is set, the value is Query minus Less.
	Query     *Query `json:"query,omitempty" yaml:"query,omitempty"`
	Less      *Query `json:"less,omitempty" yaml:"less,omitempty"`
	QueryText string `json:"query_text,omitempty" yaml:"query_text,omitempty"`
	LessText  string `json:"less_text,omitempty" yaml:"less_text,omitempty"`
	// Unit is the value's unit when it differs from the test's.
	Unit  Unit     `json:"unit,omitempty" yaml:"unit,omitempty"`
	Value *float64 `json:"value,omitempty" yaml:"value,omitempty"`
}

// Relative says which period a relative question was answered for.
type Relative struct {
	// Unit is "month" or "quarter"; Offset is -1 for "last".
	Unit   string `json:"unit" yaml:"unit"`
	Offset int    `json:"offset" yaml:"offset"`
	// Period is the one the right answer is for: "2027-01", "2026-Q4".
	Period string `json:"period" yaml:"period"`
	// AsOf is the date the period was worked out from.
	AsOf string `json:"as_of" yaml:"as_of"`
	// Calendar is the date table, so the query can be rebuilt for another period.
	Calendar *Calendar `json:"calendar,omitempty" yaml:"calendar,omitempty"`
}
