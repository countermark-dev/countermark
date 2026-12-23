// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package edgecases loads the edge-case catalogue in testdata/edge-cases:
// one numbered folder per case, each with a case.yaml that says what the
// case is, the trap in it, what Countermark must do, the fixture data, and
// what discovery must propose. Unit tests run every case in memory, CI
// loads the same fixtures into Postgres, SQL Server and DuckDB, and the
// website's /docs/edge-cases page is generated from the same files.
package edgecases

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/memdb"
	"github.com/countermark-dev/countermark/internal/engines/kql"
)

// Case is one entry of the catalogue.
type Case struct {
	ID          int    `yaml:"id" json:"id"`
	Slug        string `yaml:"slug" json:"slug"`
	Title       string `yaml:"title" json:"title"`
	Description string `yaml:"description" json:"description"`
	Trap        string `yaml:"trap" json:"trap"`
	Must        string `yaml:"must" json:"must"`
	// Kind is "discovery" (a fixture database), "answer" (agent replies),
	// "period" (which periods questions ask about), "dashboard" (an AI/BI
	// dashboard's widgets made into questions), "history" (questions
	// taken from query history) or "report" (a Power BI report's visuals).
	Kind string `yaml:"kind" json:"kind"`
	// Dialect is "kql" for a KQL database: views are materialized views,
	// routines stored functions and history .show queries, all written in
	// KQL, and what discovery must propose is written in KQL too. Empty
	// is SQL.
	Dialect  string     `yaml:"dialect" json:"dialect,omitempty"`
	Tables   []TableDef `yaml:"tables" json:"-"`
	Views    []DefSQL   `yaml:"views" json:"-"`
	Routines []DefSQL   `yaml:"routines" json:"-"`
	History  []DefSQL   `yaml:"history" json:"-"`
	// Examples are the agent's own example queries, each named by its
	// question, as discover --examples reads them.
	Examples []DefSQL `yaml:"examples" json:"-"`
	// Unread and Denied are what a sign-in with less permission sees.
	Unread  []string `yaml:"unread" json:"-"`
	Denied  []string `yaml:"denied" json:"-"`
	Expect  Expect   `yaml:"expect" json:"-"`
	Answers []Answer `yaml:"answers" json:"-"`
	Period  *Period  `yaml:"period" json:"-"`
	// Dashboard is a dashboard case's definition and what must come of it.
	Dashboard *Dashboard `yaml:"dashboard" json:"-"`
	// Measures are the measures in countermark.yaml a history case matches
	// its history to, written as under engine:.
	Measures any     `yaml:"measures" json:"-"`
	Report   *Report `yaml:"report" json:"-"`
	// Dir is the case's folder.
	Dir string `yaml:"-" json:"dir"`
	// Test is the test that runs it.
	Test string `yaml:"-" json:"test"`
}

// Folder is the case's folder name, like 001-fan-out-join.
func (c *Case) Folder() string { return fmt.Sprintf("%03d-%s", c.ID, c.Slug) }

// TableDef is a fixture table.
type TableDef struct {
	Name     string        `yaml:"name"`
	PK       []string      `yaml:"pk"`
	FKs      []discover.FK `yaml:"fks"`
	Columns  []ColumnDef   `yaml:"columns"`
	Generate *Generate     `yaml:"generate"`
	Rows     [][]any       `yaml:"rows"`
	View     bool          `yaml:"view"`
}

// ColumnDef is a fixture column. Type is one of int, decimal, text, date,
// timestamp, timestamptz and bool.
type ColumnDef struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`
}

// Generate makes rows: Count rows, each column from a rule:
//
//	seq            1, 2, 3, ...
//	seq 100        100, 101, ...
//	days 2024-01-01 [step]   one date per row, step days apart
//	cycle a|b|c    a, b, c, a, ...; "null" is a NULL
//	mod 7 a|b|c    cycle, but stepping every 7 rows
//	runs a*28|b*35 a for 28 rows, then b for 35, then again from a;
//	               1-52*7 is 1 for 7 rows, 2 for 7, up to 52
type Generate struct {
	Count  int               `yaml:"count"`
	Values map[string]string `yaml:"values"`
}

// DefSQL is a view, a routine or a query from history.
type DefSQL struct {
	Name string `yaml:"name"`
	SQL  string `yaml:"sql"`
	Runs int64  `yaml:"runs"`
	// Dialects limits where CI creates it, when its SQL isn't portable.
	Dialects []string `yaml:"dialects"`
}

// Expect is what discovery must do with the fixture.
type Expect struct {
	// Main lists proposals that must exist, by table, expr and filter.
	Main []MainDef `yaml:"main"`
	// NotMain lists definitions that must never be the main one.
	NotMain []MainDef `yaml:"not_main"`
	// Declined lists text that must appear in a decline.
	Declined []string `yaml:"declined"`
	// Skipped is how many statements must be skipped, when set.
	Skipped *int `yaml:"skipped"`
	// NoDimension lists columns that must not be dimensions.
	NoDimension []string `yaml:"no_dimension"`
	// Dimensions lists dimensions that must be offered.
	Dimensions []string `yaml:"dimensions"`
	// Fiscal is the fiscal start month every proposal must have.
	Fiscal *int `yaml:"fiscal_start_month"`
	// Calendar is the calendar table every proposal must join for fiscal
	// questions; empty means none may.
	Calendar *string `yaml:"calendar"`
	// Alternatives lists alternatives that must be worked out.
	Alternatives []MainDef `yaml:"alternatives"`
	// Notes lists text that must appear in some proposal's notes.
	Notes []string `yaml:"notes"`
	// None says discovery must propose nothing at all.
	None bool `yaml:"none"`
	// History is what gen --from-history must make of a history case.
	History *HistoryExpect `yaml:"history"`
	// On replaces these expectations on one database, by flavor name, for
	// a case where that database's own rules change the right answer. A
	// golden.<flavor>.json beside golden.json goes with it.
	On map[string]Expect `yaml:"on"`
}

// For is the case as it runs on one database: its expectations there.
func (c *Case) For(flavor string) *Case {
	e, ok := c.Expect.On[flavor]
	if !ok {
		return c
	}
	cc := *c
	cc.Expect = e
	return &cc
}

// GoldenFile is the golden file for the case on one database.
func (c *Case) GoldenFile(flavor string) string {
	if _, ok := c.Expect.On[flavor]; ok {
		return "golden." + flavor + ".json"
	}
	return "golden.json"
}

// HistoryExpect is what gen --from-history must do with a history case.
type HistoryExpect struct {
	// Questions is how many questions must come from history.
	Questions *int `yaml:"questions"`
	// Values must each be in some question from history; NotValues in none.
	Values    []string `yaml:"values"`
	NotValues []string `yaml:"not_values"`
	// LeftOut lists reasons that must each have left something out.
	LeftOut []string `yaml:"left_out"`
	// Max is the cap, when the case sets one.
	Max int `yaml:"max"`
	// Capped is how many the cap must leave out, when set.
	Capped *int `yaml:"capped"`
}

// MainDef names a definition.
type MainDef struct {
	Name       string `yaml:"name"`
	Table      string `yaml:"table"`
	Expr       string `yaml:"expr"`
	Filter     string `yaml:"filter"`
	DateColumn string `yaml:"date_column"`
	Grade      string `yaml:"grade"`
}

// Period is the dates a period case's data covers, and the check to run:
// "partial" or "empty".
type Period struct {
	First string `yaml:"first"`
	Last  string `yaml:"last"`
	Now   string `yaml:"now"`
	Check string `yaml:"check"`
}

// Dashboard is a serialized AI/BI dashboard, written as YAML, the columns
// its datasets return, and what must come of it: the questions it must
// give and how many widgets must be skipped for each reason.
type Dashboard struct {
	Definition map[string]any `yaml:"definition"`
	// Columns every dataset returns. A dataset whose SQL names a table
	// called missing fails on the warehouse.
	Columns   []ColumnDef    `yaml:"columns"`
	Questions []string       `yaml:"questions"`
	Skipped   map[string]int `yaml:"skipped"`
	// NotSent lists text no query sent to the warehouse may hold.
	NotSent []string `yaml:"not_sent"`
}

// Report is a Power BI report in PBIR files and what Countermark must make
// of its visuals. Files holds the report's files by path; definition.pbir,
// definition/report.json and definition/pages/pages.json are filled in when
// a case leaves them out. Each list holds text that must appear somewhere:
// in a question, in a DAX query, or in the reason a visual was skipped.
type Report struct {
	Now       string            `yaml:"now"`
	Files     map[string]string `yaml:"files"`
	Questions []string          `yaml:"questions"`
	DAX       []string          `yaml:"dax"`
	NotDAX    []string          `yaml:"not_dax"`
	Skipped   []string          `yaml:"skipped"`
}

// Answer is an agent reply and what scoring must make of it.
type Answer struct {
	Question string  `yaml:"question"`
	Unit     string  `yaml:"unit"`
	Expected float64 `yaml:"expected"`
	Reply    string  `yaml:"reply"`
	Verdict  string  `yaml:"verdict"` // pass, fail or unclear
	// Phrasings are other ways of asking the same question and the reply
	// each got. Sensitive is what the phrasing check must say: whether any
	// of them got a different answer from Reply.
	Phrasings []PhrasingReply `yaml:"phrasings"`
	Sensitive *bool           `yaml:"sensitive"`
}

// PhrasingReply is another phrasing of a question and the agent's reply.
type PhrasingReply struct {
	Question string `yaml:"question"`
	Reply    string `yaml:"reply"`
}

// Load reads every case in dir, in order of ID.
func Load(dir string) ([]*Case, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []*Case
	seen := map[int]string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "case.yaml"))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		var c Case
		dec := yaml.NewDecoder(strings.NewReader(string(b)))
		dec.KnownFields(true)
		if err := dec.Decode(&c); err != nil {
			return nil, fmt.Errorf("%s/case.yaml: %w", e.Name(), err)
		}
		c.Dir = filepath.ToSlash(filepath.Join("testdata/edge-cases", e.Name()))
		if c.Folder() != e.Name() {
			return nil, fmt.Errorf("%s: its folder should be %s, from its id and slug", e.Name(), c.Folder())
		}
		if prev, ok := seen[c.ID]; ok {
			return nil, fmt.Errorf("%s and %s have the same id", prev, e.Name())
		}
		seen[c.ID] = e.Name()
		for _, f := range []struct{ k, v string }{{"title", c.Title}, {"description", c.Description}, {"trap", c.Trap}, {"must", c.Must}} {
			if strings.TrimSpace(f.v) == "" {
				return nil, fmt.Errorf("%s: no %s", e.Name(), f.k)
			}
		}
		switch c.Kind {
		case "discovery", "answer", "period", "history", "report":
		case "dashboard":
			if c.Dashboard == nil || c.Dashboard.Definition == nil {
				return nil, fmt.Errorf("%s: a dashboard case with no dashboard definition", e.Name())
			}
		default:
			return nil, fmt.Errorf("%s: kind is %q, not discovery, answer, period, dashboard, history or report", e.Name(), c.Kind)
		}
		if c.Dialect != "" && (c.Dialect != "kql" || c.Kind != "discovery") {
			return nil, fmt.Errorf("%s: dialect is %q; only a discovery case may have one, and it must be kql", e.Name(), c.Dialect)
		}
		c.Test = "TestEdgeCases/" + c.Folder()
		out = append(out, &c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Kind maps a fixture type to what discovery sees.
func Kind(typ string) (discover.Kind, bool) {
	switch typ {
	case "int", "decimal":
		return discover.KindNumber, false
	case "text":
		return discover.KindText, false
	case "date", "timestamp":
		return discover.KindDate, false
	case "timestamptz":
		return discover.KindDate, true
	case "bool":
		return discover.KindBool, false
	}
	return discover.KindOther, false
}

// Build makes the catalog discovery reads and the in-memory database its
// prober counts, from the case's fixture.
func (c *Case) Build() (*discover.Catalog, *memdb.DB, error) {
	cat := &discover.Catalog{Unread: c.Unread, Denied: c.Denied}
	db := &memdb.DB{Tables: map[string]*memdb.Table{}}
	for _, td := range c.Tables {
		rows, err := td.Data()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", td.Name, err)
		}
		t := discover.Table{Name: td.Name, Rows: int64(len(rows)), PK: td.PK, FKs: td.FKs, View: td.View}
		for _, cd := range td.Columns {
			k, zoned := Kind(cd.Type)
			if k == discover.KindOther {
				return nil, nil, fmt.Errorf("%s.%s: type %q isn't one the fixtures know", td.Name, cd.Name, cd.Type)
			}
			t.Columns = append(t.Columns, discover.Column{Name: cd.Name, Type: cd.Type, Kind: k, Zoned: zoned})
		}
		cat.Tables = append(cat.Tables, t)
		db.Tables[strings.ToLower(td.Name)] = &memdb.Table{Table: t, Data: rows}
	}
	for _, v := range c.Views {
		cat.Defs = append(cat.Defs, discover.Def{Kind: "view", Name: v.Name, SQL: v.SQL, Lang: c.Dialect})
	}
	for _, r := range c.Routines {
		cat.Defs = append(cat.Defs, discover.Def{Kind: "routine", Name: r.Name, SQL: r.SQL, Lang: c.Dialect})
	}
	for _, h := range c.History {
		runs := h.Runs
		if runs == 0 {
			runs = 1
		}
		cat.Defs = append(cat.Defs, discover.Def{Kind: "history", SQL: h.SQL, Runs: runs, Lang: c.Dialect})
	}
	for _, e := range c.Examples {
		cat.Defs = append(cat.Defs, discover.Def{Kind: "example", Name: e.Name, SQL: e.SQL, Lang: c.Dialect})
	}
	return cat, db, nil
}

// Finish writes the proposals in the case's dialect, as the CLI does for
// a source in it: in KQL for a KQL case. A SQL case is left as it is.
func (c *Case) Finish(res *discover.Result) {
	if c.Dialect == "kql" {
		discover.ToKQL(res, kql.Ident)
	}
}

// Data gives the table's rows, generated then explicit, each in column
// order, typed: float64, string, bool, time.Time or nil.
func (td *TableDef) Data() ([][]memdb.Value, error) {
	var rows [][]memdb.Value
	if g := td.Generate; g != nil {
		for k := range g.Values {
			found := false
			for _, c := range td.Columns {
				if c.Name == k {
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("generate names %s, which isn't a column", k)
			}
		}
		for i := 0; i < g.Count; i++ {
			row := make([]memdb.Value, len(td.Columns))
			for j, c := range td.Columns {
				rule, ok := g.Values[c.Name]
				if !ok {
					continue
				}
				v, err := generated(rule, i, c.Type)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", c.Name, err)
				}
				row[j] = v
			}
			rows = append(rows, row)
		}
	}
	for _, r := range td.Rows {
		if len(r) != len(td.Columns) {
			return nil, fmt.Errorf("a row has %d values for %d columns", len(r), len(td.Columns))
		}
		row := make([]memdb.Value, len(r))
		for j, v := range r {
			x, err := typed(v, td.Columns[j].Type)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", td.Columns[j].Name, err)
			}
			row[j] = x
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func generated(rule string, i int, typ string) (memdb.Value, error) {
	f := strings.Fields(rule)
	if len(f) == 0 {
		return nil, fmt.Errorf("an empty rule")
	}
	switch f[0] {
	case "seq":
		start := 1
		if len(f) > 1 {
			n, err := strconv.Atoi(f[1])
			if err != nil {
				return nil, err
			}
			start = n
		}
		return typed(start+i, typ)
	case "days":
		if len(f) < 2 {
			return nil, fmt.Errorf("days needs a start date")
		}
		d, err := time.Parse("2006-01-02", f[1])
		if err != nil {
			return nil, err
		}
		step := 1
		if len(f) > 2 {
			if step, err = strconv.Atoi(f[2]); err != nil {
				return nil, err
			}
		}
		t := d.AddDate(0, 0, i*step)
		if typ == "timestamp" || typ == "timestamptz" {
			t = t.Add(23*time.Hour + 30*time.Minute) // late in the day: time zones move it
		}
		return t, nil
	case "cycle", "mod":
		every := 1
		vals := f[1:]
		if f[0] == "mod" {
			if len(f) < 3 {
				return nil, fmt.Errorf("mod needs a step and values")
			}
			n, err := strconv.Atoi(f[1])
			if err != nil {
				return nil, err
			}
			every, vals = n, f[2:]
		}
		parts := strings.Split(strings.Join(vals, " "), "|")
		v := parts[(i/every)%len(parts)]
		if v == "null" {
			return nil, nil
		}
		return typed(v, typ)
	case "runs":
		v, err := runValue(strings.Join(f[1:], " "), i)
		if err != nil {
			return nil, err
		}
		return typed(v, typ)
	}
	return nil, fmt.Errorf("the rule %q isn't one of seq, days, cycle, mod and runs", rule)
}

// runValue is row i's value in a runs rule: each part is value*count, or
// first-last*count for each whole number from first to last in turn.
func runValue(spec string, i int) (string, error) {
	type run struct {
		v string
		n int
	}
	var runs []run
	total := 0
	for _, part := range strings.Split(spec, "|") {
		v, c, ok := strings.Cut(strings.TrimSpace(part), "*")
		n, err := strconv.Atoi(c)
		if !ok || err != nil || n < 1 {
			return "", fmt.Errorf("runs needs value*count, not %q", part)
		}
		if a, b, isRange := strings.Cut(v, "-"); isRange {
			lo, err1 := strconv.Atoi(a)
			hi, err2 := strconv.Atoi(b)
			if err1 != nil || err2 != nil || hi < lo {
				return "", fmt.Errorf("runs has a range %q that isn't first-last", v)
			}
			for x := lo; x <= hi; x++ {
				runs = append(runs, run{strconv.Itoa(x), n})
				total += n
			}
			continue
		}
		runs = append(runs, run{v, n})
		total += n
	}
	i %= total
	for _, r := range runs {
		if i < r.n {
			return r.v, nil
		}
		i -= r.n
	}
	return "", fmt.Errorf("runs: no value for row %d", i)
}

func typed(v any, typ string) (memdb.Value, error) {
	if v == nil {
		return nil, nil
	}
	s := fmt.Sprint(v)
	if s == "null" {
		return nil, nil
	}
	switch typ {
	case "int", "decimal":
		return strconv.ParseFloat(s, 64)
	case "bool":
		return strconv.ParseBool(s)
	case "date":
		return time.Parse("2006-01-02", s)
	case "timestamp", "timestamptz":
		for _, l := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
			if t, err := time.Parse(l, s); err == nil {
				return t, nil
			}
		}
		return nil, fmt.Errorf("%q isn't a time", s)
	}
	return s, nil
}
