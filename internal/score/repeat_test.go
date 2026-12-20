// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

func numTest() model.Test {
	return model.Test{ID: "t-0001", Grade: model.GradeA, Question: "Total revenue in 2024?",
		Unit: model.UnitCurrency, Expected: model.NumAnswer(1000)}
}

func attempt(v model.Verdict, n float64, text string) model.Result {
	return model.Result{TestID: "t-0001", Verdict: v, Got: model.NumAnswer(n), GotText: text, Reply: "It was " + text + ".", Duration: time.Second}
}

func TestCombineAllRight(t *testing.T) {
	r := Combine(numTest(), []model.Result{
		attempt(model.Pass, 1000, "1,000"), attempt(model.Pass, 1001, "1,001"), attempt(model.Pass, 1000, "1,000"),
	}, DefaultTolerance)
	if r.Verdict != model.Pass || len(r.Attempts) != 3 || r.Answers != 1 || r.Flipped() || r.Duration != 3*time.Second {
		t.Fatalf("all right: %+v", r)
	}
}

func TestCombineFlip(t *testing.T) {
	r := Combine(numTest(), []model.Result{
		attempt(model.Pass, 1000, "1,000"), attempt(model.Fail, 1200, "1,200"), attempt(model.Pass, 1000, "1,000"),
	}, DefaultTolerance)
	if r.Verdict != model.Fail || r.GotText != "1,200" || r.Answers != 2 || !r.Flipped() {
		t.Fatalf("one wrong run: %+v", r)
	}
	if r.Cause != CauseFlip || r.CauseAgent != "2" || r.CauseRight != "3" {
		t.Fatalf("cause: %q %q %q", r.Cause, r.CauseAgent, r.CauseRight)
	}
	why, fix := causeOfResult(r).Explain()
	if why == "" || fix == "" || !strings.Contains(why, "Gave 2 different answers in 3 runs.") {
		t.Fatalf("explain: %q / %q", why, fix)
	}
}

func TestCombineSameWrongAnswer(t *testing.T) {
	// Wrong every time, the same way: a plain failure, not a flip.
	r := Combine(numTest(), []model.Result{
		{TestID: "t-0001", Verdict: model.Fail, Got: model.NumAnswer(1200), Cause: CauseFiscal},
		{TestID: "t-0001", Verdict: model.Fail, Got: model.NumAnswer(1200), Cause: CauseFiscal},
	}, DefaultTolerance)
	if r.Verdict != model.Fail || r.Answers != 1 || r.Flipped() || r.Cause != CauseFiscal {
		t.Fatalf("same wrong answer: %+v", r)
	}
}

func TestCombinePicksFailOverUnclear(t *testing.T) {
	r := Combine(numTest(), []model.Result{
		{TestID: "t-0001", Verdict: model.Unclear, Reply: "Hard to say."},
		{TestID: "t-0001", Verdict: model.Errored, Error: "timed out"},
		attempt(model.Fail, 900, "900"),
	}, DefaultTolerance)
	// A reply with no number and a number: 2 answers. The error isn't one.
	if r.Verdict != model.Fail || r.GotText != "900" || r.Answers != 2 {
		t.Fatalf("mixed: %+v", r)
	}
}

func TestDistinctAnswersLists(t *testing.T) {
	tt := model.Test{ID: "t-1", Unit: model.UnitList, Expected: model.Answer{List: []string{"North", "South"}}}
	n := DistinctAnswers(tt, []model.Attempt{
		{Verdict: model.Pass, Got: model.Answer{List: []string{"North", "South"}}},
		{Verdict: model.Pass, Got: model.Answer{List: []string{"north", "south"}}},
		{Verdict: model.Fail, Got: model.Answer{List: []string{"South", "North"}}},
	}, DefaultTolerance)
	if n != 2 {
		t.Fatalf("lists: %d answers, want 2", n)
	}
}

func TestConsistencyOf(t *testing.T) {
	tests := []model.Test{
		{ID: "a", Grade: model.GradeA}, {ID: "b", Grade: model.GradeA}, {ID: "c", Grade: model.GradeA},
		{ID: "d", Grade: model.GradeA}, {ID: "e", Grade: model.GradeC},
	}
	one := []model.Attempt{{Verdict: model.Pass}}
	results := []model.Result{
		{TestID: "a", Verdict: model.Pass, Attempts: one, Answers: 1},
		{TestID: "b", Verdict: model.Fail, Attempts: one, Answers: 2},
		{TestID: "c", Verdict: model.Fail, Attempts: one, Answers: 1},
		{TestID: "d", Verdict: model.Errored, Attempts: one},
		{TestID: "e", Verdict: model.Fail, Attempts: one, Answers: 3}, // grade C: not in the score
	}
	if ConsistencyOf(1, tests, results, nil) != nil {
		t.Fatal("asked once: want no consistency")
	}
	c := ConsistencyOf(3, tests, results, []model.Grade{model.GradeA, model.GradeB})
	if c.Asked != 3 || c.RightEvery != 1 || c.Flipped != 1 || c.FlipRate != 33 || c.Same != 67 ||
		len(c.FlipIDs) != 1 || c.FlipIDs[0] != "b" {
		t.Fatalf("consistency: %+v", c)
	}
}

func causeOfResult(r model.Result) Cause {
	return Cause{Key: r.Cause, Agent: r.CauseAgent, Right: r.CauseRight}
}
