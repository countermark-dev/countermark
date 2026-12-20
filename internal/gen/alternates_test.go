// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

func fullDemo(t *testing.T) []model.Test {
	t.Helper()
	out, err := gen.Generate(context.Background(), gen.Input{
		Sources: demo.Sources(demo.Full), Engine: demo.NewEngine(), ComputedBy: demo.ComputedBy, Options: demo.Options(demo.Full),
		Tolerance: score.DefaultTolerance, Now: demo.Clock,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out.Tests
}

func find(t *testing.T, tests []model.Test, question string) model.Test {
	t.Helper()
	for _, tt := range tests {
		if tt.Question == question {
			return tt
		}
	}
	t.Fatalf("no test asks %q", question)
	return model.Test{}
}

// The replies from a live Foundry run over the demo data. Its agent read
// "2026" as fiscal 2026, gave a change as a count, and answered "last month"
// for the month before. Each is now named, not labelled "wrong measure".
func TestLiveRunMistakesAreNamed(t *testing.T) {
	tests := fullDemo(t)
	cases := []struct {
		question, reply string
		verdict         model.Verdict
		cause, agent    string
	}{
		{"What was the sales amount for Gloves in calendar year 2026?", "247,345.05 was the sales amount for Gloves in FY2026.", model.Fail, score.CauseFiscal, "fiscal 2026"},
		{"How many units did we sell in Germany in calendar year 2026?", "5494 units sold in Germany in FY2026.", model.Fail, score.CauseFiscal, "fiscal 2026"},
		{"By what percent did the sales amount change from calendar year 2025 to 2026?", "$1,096,129.17 higher in 2026 than in 2025 (up 14.4%).", model.Fail, score.CauseFiscal, "fiscal 2025 to 2026"},
		{"By what percent did the number of customers change from calendar year 2024 to 2025?", "345 more customers in 2025 than in 2024 (6,915 vs 6,570).", model.Unclear, score.CauseChangeCount, "a count"},
		{"What was the gross margin last month?", "39.0% was the gross margin last month.", model.Fail, score.CausePeriod, "December 2026"},
		// A question file has no query to work an alternate from; the reply's own words say fiscal.
		{"Gross margin for the United States in 2026", "38.54% gross margin for the United States in FY2026.", model.Fail, score.CauseFiscal, "fiscal 2026"},
	}
	for _, c := range cases {
		tt := find(t, tests, c.question)
		res := score.Judge(tt, &model.Reply{Text: c.reply, Dialect: "python"}, score.DefaultTolerance)
		if res.Verdict != c.verdict || res.Cause != c.cause || res.CauseAgent != c.agent {
			t.Errorf("%q: %s %s (%s), want %s %s (%s)", c.question, res.Verdict, res.Cause, res.CauseAgent, c.verdict, c.cause, c.agent)
		}
	}
	unclear := score.Judge(find(t, tests, cases[3].question), &model.Reply{Text: cases[3].reply}, score.DefaultTolerance)
	if unclear.CauseText != "answered the change as a count, not a percent" {
		t.Errorf("reason %q", unclear.CauseText)
	}
}

func TestQuestionWording(t *testing.T) {
	tests := fullDemo(t)
	tt := find(t, tests, "What was the sales amount for Gloves in calendar year 2026?")
	bare := false
	for _, p := range tt.Phrasings {
		bare = bare || strings.HasSuffix(p, " in 2026")
	}
	if !bare {
		t.Errorf("no phrasing keeps the bare year: %q", tt.Phrasings)
	}
	var change, relative int
	for _, tt := range tests {
		switch tt.Kind {
		case gen.KindChange:
			change++
			if !strings.HasPrefix(tt.Question, "By what percent did ") {
				t.Errorf("change question %q", tt.Question)
			}
		case gen.KindRelative:
			relative++
			if tt.Relative == nil || tt.Relative.AsOf != "2027-02-03" || tt.Relative.Calendar == nil {
				t.Errorf("%s has no reference date: %+v", tt.ID, tt.Relative)
			}
		}
	}
	if change == 0 || relative == 0 {
		t.Fatalf("%d change and %d relative questions", change, relative)
	}
}

func TestPeriods(t *testing.T) {
	jan := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		unit   string
		offset int
		key    string
		label  string
	}{
		{gen.PeriodMonth, -1, "2026-12", "December 2026"},
		{gen.PeriodMonth, 0, "2027-01", "January 2027"},
		{gen.PeriodQuarter, -1, "2026-Q4", "Q4 2026"},
		{gen.PeriodQuarter, 1, "2027-Q2", "Q2 2027"},
	} {
		s := gen.PeriodStart(c.unit, jan, c.offset)
		if gen.PeriodKey(c.unit, s) != c.key || gen.PeriodLabel(c.unit, s) != c.label {
			t.Errorf("%s %d: %s %s", c.unit, c.offset, gen.PeriodKey(c.unit, s), gen.PeriodLabel(c.unit, s))
		}
	}
}

func TestRebase(t *testing.T) {
	tt := find(t, fullDemo(t), "What was the gross margin last month?")
	if _, changed := gen.Rebase(tt, demo.Clock); changed {
		t.Fatal("rebased in the same month")
	}
	later := demo.Clock.AddDate(0, 1, 0) // March 2027: last month is February
	nt, changed := gen.Rebase(tt, later)
	if !changed || nt.Relative.Period != "2027-02" || !nt.Expected.IsZero() || nt.QueryText != "" {
		t.Fatalf("rebase: %v %+v", changed, nt.Relative)
	}
	if nt.Query.Key() == tt.Query.Key() {
		t.Error("the query still asks about January")
	}
	answered, failed, err := gen.Answer(context.Background(), demo.NewEngine(), demo.ComputedBy, later, []model.Test{nt}, nil)
	if err != nil || len(failed) != 0 || len(answered) != 1 || answered[0].Expected.Num == nil {
		t.Fatalf("answer: %v %v %v", err, failed, answered)
	}
	if *answered[0].Expected.Num == *tt.Expected.Num {
		t.Error("the right answer didn't change with the period")
	}
}

func TestMergeKeepsFreshAlternates(t *testing.T) {
	v := 1.0
	old := model.Test{ID: "t-0001", Source: "s", Question: "q", Query: &model.Query{Measure: "M"}, SourceHash: "h", Notes: "edited by hand"}
	fresh := old
	fresh.ID, fresh.Notes = "", ""
	fresh.Alternates = []model.Alternate{{Cause: score.CauseFiscal, Value: &v}}
	out, _ := gen.Merge([]model.Test{old}, []model.Test{fresh})
	if len(out) != 1 || out[0].Notes != "edited by hand" || len(out[0].Alternates) != 1 {
		t.Errorf("merge: %+v", out)
	}
}
