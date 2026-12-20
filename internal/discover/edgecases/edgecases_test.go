// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package edgecases

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

var update = flag.Bool("update", false, "rewrite each case's golden.json")

const dir = "../../../testdata/edge-cases"

// TestEdgeCases runs every case in the catalogue. A discovery case checks
// what the case says discovery must do, then that the whole output matches
// its golden.json exactly. An answer case checks how each reply is scored.
func TestEdgeCases(t *testing.T) {
	cases, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range cases {
		t.Run(c.Folder(), func(t *testing.T) {
			switch c.Kind {
			case "answer":
				runAnswers(t, c)
			case "period":
				runPeriod(t, c)
			case "dashboard":
				runDashboard(t, c)
			case "history":
				runHistory(t, c)
			case "report":
				runReport(t, c)
			default:
				runDiscovery(t, c)
			}
		})
	}
}

func runAnswers(t *testing.T, c *Case) {
	if len(c.Answers) == 0 {
		t.Fatal("an answer case with no answers")
	}
	for _, a := range c.Answers {
		test := model.Test{ID: "t", Question: a.Question, Unit: model.Unit(a.Unit), Expected: model.NumAnswer(a.Expected), Grade: model.GradeA}
		r := score.Judge(test, &model.Reply{Text: a.Reply}, score.DefaultTolerance)
		if string(r.Verdict) != a.Verdict {
			t.Errorf("%q to %q: %s, want %s (%s %s)", a.Reply, a.Question, r.Verdict, a.Verdict, r.Cause, r.CauseText)
		}
		if (len(a.Phrasings) > 0) != (a.Sensitive != nil) {
			t.Errorf("%q: phrasings need sensitive, and sensitive needs phrasings", a.Question)
			continue
		}
		if a.Sensitive == nil {
			continue
		}
		// The phrasing check, the way run --phrasings does it: each
		// phrasing judged on its own, then compared with the main answer.
		var ps []model.PhrasingAnswer
		for _, p := range a.Phrasings {
			pt := test
			pt.Question = p.Question
			pr := score.Judge(pt, &model.Reply{Text: p.Reply}, score.DefaultTolerance)
			ps = append(ps, model.PhrasingAnswer{Question: p.Question, Verdict: pr.Verdict, Got: pr.Got, GotText: pr.GotText, Reply: pr.Reply})
		}
		r.Phrasings = score.CheckPhrasings(test, r, ps, score.DefaultTolerance)
		if r.PhrasingSensitive() != *a.Sensitive {
			t.Errorf("%q with its phrasings: phrasing-sensitive %v, want %v (%+v)", a.Reply, r.PhrasingSensitive(), *a.Sensitive, r.Phrasings)
		}
		// The main question's verdict never changes.
		if string(r.Verdict) != a.Verdict {
			t.Errorf("%q: the phrasing check changed the verdict to %s", a.Reply, r.Verdict)
		}
	}
}

func runDiscovery(t *testing.T, c *Case) {
	cat, db, err := c.Build()
	if err != nil {
		t.Fatal(err)
	}
	res, err := discover.Propose(context.Background(), cat, db, discover.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Every main definition and alternative gives a number on the fixture,
	// worked out directly, before a KQL case's proposals are written in KQL.
	for _, p := range res.Proposals {
		tab := db.Tables[strings.ToLower(p.Table)]
		if _, _, err := tab.Aggregate(p.Expr, p.Filter); err != nil {
			t.Errorf("%s: %s where %s: %v", p.Name, p.Expr, p.Filter, err)
		}
	}
	c.Finish(res)
	Check(t, c, res)

	got, err := json.MarshalIndent(Golden(res), "", "  ")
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
		t.Errorf("discovery's output changed. Got:\n%s", got)
	}
}

// periodEngine answers every query with the value for the period it asks
// about, or NULL for the month with no data.
type periodEngine struct{ empty string }

func (periodEngine) Dialect() string { return "test" }
func (periodEngine) Compile(q model.Query) (string, error) {
	keys := make([]string, 0, len(q.Filters))
	for k, v := range q.Filters {
		keys = append(keys, k+"="+v)
	}
	sort.Strings(keys)
	return q.Measure + "|" + strings.Join(keys, "&"), nil
}
func (e periodEngine) Execute(_ context.Context, text string) (*model.ResultTable, error) {
	if e.empty != "" && strings.Contains(text, e.empty) {
		return &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{{}}}}, nil
	}
	v := 1.0
	return &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{{Num: &v}}}}, nil
}
func (periodEngine) SampleValues(context.Context, model.Dimension, int) ([]string, error) {
	return nil, nil
}

func runPeriod(t *testing.T, c *Case) {
	p := c.Period
	if p == nil {
		t.Fatal("a period case with no period")
	}
	day := func(s string) time.Time {
		d, err := time.Parse("2006-01-02", s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	first, last, now := day(p.First), day(p.Last), day(p.Now)
	cat := &model.Catalog{Name: "orders",
		Measures: []model.Measure{{Name: "revenue", Table: "orders", Unit: model.UnitCurrency, Spoken: "revenue"},
			{Name: "orders", Table: "orders", Unit: model.UnitCount, Spoken: "orders"}},
		Calendar: &model.Calendar{Table: "orders", DateColumn: "order_date", Year: "order_date.year", Quarter: "order_date.quarter",
			Month: "order_date.month", QuarterFormat: "%d", MonthFormat: "2006-01", First: first, Last: last}}
	tests := gen.ModelQuestions(cat, "test", model.GenOptions{Max: 200, Now: now, Seed: 1}, map[string]bool{})
	if len(tests) == 0 {
		t.Fatal("no questions")
	}
	switch p.Check {
	case "partial":
		// Every period a question asks about ends on or before the last
		// day with data.
		for _, x := range tests {
			if x.Query == nil {
				continue
			}
			var year, quarter int
			var month time.Time
			for k, v := range x.Query.Filters {
				switch {
				case strings.HasSuffix(k, ".year]"):
					fmt.Sscan(v, &year)
				case strings.HasSuffix(k, ".quarter]"):
					fmt.Sscan(v, &quarter)
				case strings.HasSuffix(k, ".month]"):
					month, _ = time.Parse("2006-01", v)
				}
			}
			var end time.Time
			switch {
			case !month.IsZero():
				end = month.AddDate(0, 1, -1)
			case year > 0 && quarter > 0:
				end = time.Date(year, time.Month(quarter*3)+1, 0, 0, 0, 0, 0, time.UTC)
			case year > 0:
				end = time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
			default:
				continue
			}
			if end.After(last) {
				t.Errorf("asks about a period that ends %s, after the data ends %s: %s", end.Format("2006-01-02"), p.Last, x.Question)
			}
		}
	case "empty":
		// The month with no rows: its sum is NULL, its count is 0.
		empty := "2025-03"
		var monthly []model.Test
		for _, x := range tests {
			if x.Query == nil {
				continue
			}
			for k, v := range x.Query.Filters {
				if strings.HasSuffix(k, ".month]") && v == empty && x.Query.Measure == "revenue" {
					monthly = append(monthly, x)
				}
			}
		}
		if len(monthly) == 0 {
			// Ask about it directly, as a filtered question would.
			monthly = []model.Test{{ID: "t-empty", Question: "What was revenue in March 2025?", Unit: model.UnitCurrency,
				Query: &model.Query{Measure: "revenue", Filters: map[string]string{"orders[order_date.month]": empty}}}}
		}
		kept, failed, err := gen.Answer(context.Background(), periodEngine{empty: "order_date.month]=" + empty}, "test", now, monthly, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(kept) != 0 || len(failed) != len(monthly) {
			t.Fatalf("kept %d, dropped %d of %d questions about an empty month", len(kept), len(failed), len(monthly))
		}
		for _, f := range failed {
			if !strings.Contains(f.Err.Error(), "returned nothing") {
				t.Errorf("dropped for %v, want: returned nothing", f.Err)
			}
		}
	default:
		t.Fatalf("check %q isn't partial or empty", p.Check)
	}
}
