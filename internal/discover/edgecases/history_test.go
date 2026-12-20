// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package edgecases

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/discover/memdb"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// A history case runs gen --from-history on its fixture: the history is
// read with the same parser and rules a database's history is, matched to
// the case's measures, each value checked against the fixture's rows, and
// the questions written the way gen writes them. golden.json keeps the
// questions from history and what was left out, never the history's SQL.

// HistoryGolden is what golden.json keeps for a history case.
type HistoryGolden struct {
	Statements int               `json:"statements_read"`
	Questions  []HistoryQuestion `json:"questions"`
	Capped     int               `json:"capped,omitempty"`
	LeftOut    map[string]int    `json:"left_out,omitempty"`
	// Usual counts the usual questions written beside them.
	Usual int `json:"usual_questions"`
}

// HistoryQuestion is one question from history.
type HistoryQuestion struct {
	Question string `json:"question"`
	Kind     string `json:"kind"`
	Notes    string `json:"notes"`
	queries  int64
}

// caseSource is the case's measures as a source of truth.
type caseSource struct {
	cat   *model.Catalog
	label string
}

func (s caseSource) Kind() string       { return "edge-measures" }
func (s caseSource) Grade() model.Grade { return model.GradeA }
func (s caseSource) Discover(context.Context) (*model.Catalog, error) {
	return s.cat, nil
}
func (s caseSource) Tests(_ context.Context, cat *model.Catalog, opt model.GenOptions) ([]model.Test, error) {
	return gen.ModelQuestions(cat, s.label, opt, opt.Taken), nil
}

// fixtureEngine answers every question with 1, samples values from the
// fixture, and checks values against it.
type fixtureEngine struct {
	vals map[string][]string // Table[column] to its distinct values, sorted
}

func (fixtureEngine) Dialect() string                       { return "test" }
func (fixtureEngine) Compile(q model.Query) (string, error) { return q.Key(), nil }
func (fixtureEngine) Execute(context.Context, string) (*model.ResultTable, error) {
	v := 1.0
	return &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{{Num: &v}}}}, nil
}
func (e fixtureEngine) SampleValues(_ context.Context, d model.Dimension, n int) ([]string, error) {
	v := e.vals[d.Ref()]
	return v[:min(n, len(v))], nil
}
func (e fixtureEngine) HasValues(_ context.Context, d model.Dimension, values []string) ([]string, error) {
	var out []string
	for _, v := range values {
		for _, x := range e.vals[d.Ref()] {
			if x == v {
				out = append(out, v)
			}
		}
	}
	return out, nil
}

func cellText(v memdb.Value) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return model.FormatPlain(x)
	case time.Time:
		return x.Format("2006-01-02")
	}
	return fmt.Sprint(v)
}

func runHistory(t *testing.T, c *Case) {
	cat, db, err := c.Build()
	if err != nil {
		t.Fatal(err)
	}
	ms, err := sqlm.ParseMeasures("postgres", c.Measures)
	if err != nil || len(ms) == 0 {
		t.Fatalf("a history case needs measures: %v", err)
	}
	eng := fixtureEngine{vals: map[string][]string{}}
	var srcs []model.TruthSource
	for _, g := range sqlm.Groups(ms) {
		mc := g.Catalog()
		tab := db.Tables[strings.ToLower(g.Table)]
		if tab == nil {
			t.Fatalf("no fixture table %s", g.Table)
		}
		col := func(name string) int {
			for i, cc := range tab.Table.Columns {
				if strings.EqualFold(cc.Name, name) {
					return i
				}
			}
			t.Fatalf("%s has no column %s", g.Table, name)
			return -1
		}
		di := col(g.Date)
		for _, r := range tab.Data {
			d, ok := r[di].(time.Time)
			if !ok {
				continue
			}
			if mc.Calendar.First.IsZero() || d.Before(mc.Calendar.First) {
				mc.Calendar.First = d
			}
			if d.After(mc.Calendar.Last) {
				mc.Calendar.Last = d
			}
		}
		for _, d := range mc.Dimensions {
			i := col(d.Column)
			seen := map[string]bool{}
			var vals []string
			for _, r := range tab.Data {
				if s := cellText(r[i]); s != "" && !seen[s] {
					seen[s] = true
					vals = append(vals, s)
				}
			}
			sort.Strings(vals)
			eng.vals[d.Ref()] = vals
		}
		srcs = append(srcs, caseSource{cat: mc, label: "postgres:" + g.Table})
	}
	exp := c.Expect.History
	if exp == nil {
		exp = &HistoryExpect{}
	}
	now := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	out, err := gen.Generate(context.Background(), gen.Input{Sources: srcs, Engine: eng, ComputedBy: "test",
		Options: model.GenOptions{Max: 60, Phrasings: 1, Seed: 7, Now: now}, Tolerance: score.DefaultTolerance, Now: now,
		History: &gen.HistoryInput{Source: history.Catalog(cat), Measures: history.Measures(ms), Max: exp.Max}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := out.History
	g := HistoryGolden{Statements: h.Statements, Capped: h.Capped, LeftOut: h.Dropped, Questions: []HistoryQuestion{}}
	for _, x := range out.Tests {
		if !x.FromHistory() {
			g.Usual++
			continue
		}
		g.Questions = append(g.Questions, HistoryQuestion{Question: x.Question, Kind: x.Kind, Notes: x.Notes, queries: x.HistoryQueries})
	}
	// Most asked first, as history ranks them.
	sort.SliceStable(g.Questions, func(i, j int) bool {
		a, b := g.Questions[i], g.Questions[j]
		if a.queries != b.queries {
			return a.queries > b.queries
		}
		return a.Question < b.Question
	})

	if exp.Questions != nil && len(g.Questions) != *exp.Questions {
		t.Errorf("%d questions from history, want %d: %+v", len(g.Questions), *exp.Questions, g.Questions)
	}
	if exp.Capped != nil && g.Capped != *exp.Capped {
		t.Errorf("the cap left out %d, want %d", g.Capped, *exp.Capped)
	}
	for _, v := range exp.Values {
		found := false
		for _, q := range g.Questions {
			if strings.Contains(q.Question, v) {
				found = true
			}
		}
		if !found {
			t.Errorf("no question from history has %q: %+v", v, g.Questions)
		}
	}
	for _, v := range exp.NotValues {
		for _, q := range g.Questions {
			if strings.Contains(q.Question, v) {
				t.Errorf("a question from history has %q: %s", v, q.Question)
			}
		}
	}
	for _, why := range exp.LeftOut {
		if g.LeftOut[why] == 0 {
			t.Errorf("nothing was left out for %q: %v", why, g.LeftOut)
		}
	}
	// What gen writes never holds the history's SQL.
	for _, hq := range c.History {
		for _, x := range out.Tests {
			if strings.Contains(x.Question+" "+x.Notes, hq.SQL) || strings.Contains(x.QueryText, hq.SQL) {
				t.Errorf("a test holds the SQL from history: %s", x.ID)
			}
		}
	}

	got, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join(dir, c.Folder(), "golden.json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v: run go test ./internal/discover/edgecases -update to write it, then read it", err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != string(got) {
		t.Errorf("the questions from history changed. Got:\n%s", got)
	}
}
