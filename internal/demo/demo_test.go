// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"context"
	"testing"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/run"
	"github.com/countermark-dev/countermark/internal/score"
)

var headline = []model.Grade{model.GradeA, model.GradeB}

func runDemo(t *testing.T, s Size, fixed bool) ([]model.Test, []model.Result, model.Counts, int) {
	t.Helper()
	ctx := context.Background()
	eng := NewEngine()
	out, err := gen.Generate(ctx, gen.Input{
		Sources: Sources(s), Engine: eng, ComputedBy: ComputedBy, Options: Options(s),
		Tolerance: score.DefaultTolerance, Now: Clock,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failed) > 0 {
		t.Fatalf("%d answers failed, first: %v", len(out.Failed), out.Failed[0].Err)
	}
	var asked []model.Test
	for _, tt := range out.Tests {
		if tt.Status != model.StatusConflict {
			asked = append(asked, tt)
		}
	}
	plan := Plan(out.Tests, s.Mistakes, headline)
	agent := NewAgent(out.Tests, plan, fixed)
	o := run.Ask(ctx, agent, asked, run.Options{Concurrency: 4, Explain: Explainer()})
	if o.Unreachable != nil {
		t.Fatal(o.Unreachable)
	}
	c, sc := score.Summarize(out.Tests, o.Results, headline)
	return out.Tests, o.Results, c, sc
}

func TestQuickDemoNumbers(t *testing.T) {
	tests, results, c, sc := runDemo(t, Quick, false)
	logGroups(t, results)
	if got := len(results); got != 48 {
		t.Errorf("asked %d questions, want 48", got)
	}
	want := model.Counts{Pass: 37, Fail: 8, Unclear: 3, Conflicts: 1}
	if c != want || sc != 77 {
		t.Errorf("quick demo: got %+v score %d, want %+v score 77", c, sc, want)
	}
	_ = tests
}

func TestFullDemoNumbers(t *testing.T) {
	_, results, c, sc := runDemo(t, Full, false)
	logGroups(t, results)
	if got := len(results); got != 176 {
		t.Errorf("asked %d questions, want 176", got)
	}
	want := model.Counts{Pass: 133, Fail: 24, Unclear: 7, GradeC: 12, Conflicts: 1}
	if c != want || sc != 81 {
		t.Errorf("full demo: got %+v score %d, want %+v score 81", c, sc, want)
	}
}

func TestFixedAgentScoresHigher(t *testing.T) {
	_, _, c, sc := runDemo(t, Quick, true)
	if c.Fail != 0 || c.Unclear != 0 || sc != 100 {
		t.Errorf("fixed sample agent: got %+v score %d, want no failures and 100", c, sc)
	}
}

func logGroups(t *testing.T, results []model.Result) {
	for _, g := range score.GroupFailures(results) {
		t.Logf("%3d  %s", len(g.TestIDs), g.Cause.Short())
	}
}
