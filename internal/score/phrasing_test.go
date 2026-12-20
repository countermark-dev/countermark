// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func revenueTest() model.Test {
	return model.Test{ID: "t-0001", Grade: model.GradeA, Question: "What was revenue in 2025?",
		Phrasings: []string{"Revenue 2025?", "what's our revenue 2025"},
		Unit:      model.UnitCurrency, Expected: model.NumAnswer(1200000)}
}

// judged asks the scorer what it makes of a reply, the way run does.
func judged(t model.Test, q, reply string) model.PhrasingAnswer {
	pt := t
	pt.Question = q
	r := Judge(pt, &model.Reply{Text: reply}, DefaultTolerance)
	return model.PhrasingAnswer{Question: q, Verdict: r.Verdict, Got: r.Got, GotText: r.GotText, Reply: r.Reply}
}

func mainResult(t model.Test, reply string) model.Result {
	return Judge(t, &model.Reply{Text: reply}, DefaultTolerance)
}

func differs(ps []model.PhrasingAnswer) []bool {
	out := make([]bool, len(ps))
	for i, p := range ps {
		out[i] = p.Differs
	}
	return out
}

func TestPhrasingsSameNumberWrittenDifferently(t *testing.T) {
	tt := revenueTest()
	main := mainResult(tt, "Revenue in 2025 was $1.2M.")
	got := CheckPhrasings(tt, main, []model.PhrasingAnswer{
		judged(tt, tt.Phrasings[0], "It was $1,200,000."),
		judged(tt, tt.Phrasings[1], "That comes to 1.2 million dollars."),
	}, DefaultTolerance)
	for i, p := range got {
		if p.Differs {
			t.Errorf("phrasing %d (%q, got %v) differs from $1.2M", i, p.Reply, p.Got.Num)
		}
	}
	main.Phrasings = got
	if main.PhrasingSensitive() || !PhrasingCompared(main) {
		t.Errorf("sensitive %v, compared %v", main.PhrasingSensitive(), PhrasingCompared(main))
	}
}

func TestPhrasingsDifferentNumber(t *testing.T) {
	tt := revenueTest()
	main := mainResult(tt, "It was $1,200,000.")
	got := CheckPhrasings(tt, main, []model.PhrasingAnswer{
		judged(tt, tt.Phrasings[0], "It was $1,200,000."),
		judged(tt, tt.Phrasings[1], "It was $1,350,000."),
	}, DefaultTolerance)
	if d := differs(got); d[0] || !d[1] {
		t.Fatalf("differs = %v, want [false true]", d)
	}
	main.Phrasings = got
	if !main.PhrasingSensitive() {
		t.Error("not phrasing-sensitive")
	}
	// The verdict is still the main question's.
	if main.Verdict != model.Pass {
		t.Errorf("verdict %s", main.Verdict)
	}
}

func TestPhrasingsWithinTolerance(t *testing.T) {
	tt := revenueTest()
	main := mainResult(tt, "It was $1,200,000.")
	// 0.5% of 1,200,000 is 6,000.
	got := CheckPhrasings(tt, main, []model.PhrasingAnswer{
		judged(tt, tt.Phrasings[0], "It was $1,205,000."),
		judged(tt, tt.Phrasings[1], "It was $1,207,000."),
	}, DefaultTolerance)
	if d := differs(got); d[0] || !d[1] {
		t.Fatalf("differs = %v, want [false true]", d)
	}
	// A test's own tolerance wins.
	tt.Tolerance = "1%"
	got = CheckPhrasings(tt, main, got, DefaultTolerance)
	if d := differs(got); d[0] || d[1] {
		t.Fatalf("with a 1%% tolerance, differs = %v", d)
	}
}

func TestPhrasingsNeverFire(t *testing.T) {
	tt := revenueTest()
	good := mainResult(tt, "It was $1,200,000.")
	cases := map[string]struct {
		main model.Result
		ps   []model.PhrasingAnswer
	}{
		"no other phrasing": {good, nil},
		"phrasing got no answer": {good, []model.PhrasingAnswer{
			{Question: tt.Phrasings[0], Verdict: model.Errored, Error: "HTTP 400"}}},
		"phrasing unclear": {good, []model.PhrasingAnswer{
			judged(tt, tt.Phrasings[0], "I don't have enough information to answer that.")}},
		"phrasing empty": {good, []model.PhrasingAnswer{judged(tt, tt.Phrasings[0], "")}},
		"main unclear": {mainResult(tt, "Which year do you mean?"), []model.PhrasingAnswer{
			judged(tt, tt.Phrasings[0], "It was $1,350,000.")}},
		"main got no answer": {model.Result{TestID: tt.ID, Verdict: model.Errored, Error: "timeout"}, []model.PhrasingAnswer{
			judged(tt, tt.Phrasings[0], "It was $1,350,000.")}},
	}
	for name, c := range cases {
		got := CheckPhrasings(tt, c.main, c.ps, DefaultTolerance)
		r := c.main
		r.Phrasings = got
		if r.PhrasingSensitive() {
			t.Errorf("%s: phrasing-sensitive", name)
		}
		if PhrasingCompared(r) {
			t.Errorf("%s: counted as compared", name)
		}
	}
}

func TestPhrasingsClearsStaleMarks(t *testing.T) {
	tt := revenueTest()
	p := judged(tt, tt.Phrasings[0], "It was $1,200,000.")
	p.Differs = true
	got := CheckPhrasings(tt, mainResult(tt, "It was $1.2M."), []model.PhrasingAnswer{p}, DefaultTolerance)
	if got[0].Differs {
		t.Error("a phrasing that matches is still marked")
	}
}

// With run --repeat a phrasing is compared with every run's answer: a
// changing answer is a flip, not a wording problem.
func TestPhrasingsWithRepeat(t *testing.T) {
	tt := revenueTest()
	runs := []model.Result{mainResult(tt, "It was $1,200,000."), mainResult(tt, "It was $1,350,000."), mainResult(tt, "Which year?")}
	main := Combine(tt, runs, DefaultTolerance)
	got := CheckPhrasings(tt, main, []model.PhrasingAnswer{
		judged(tt, tt.Phrasings[0], "It was $1,350,000."),
		judged(tt, tt.Phrasings[1], "It was $900,000."),
	}, DefaultTolerance)
	if d := differs(got); d[0] || !d[1] {
		t.Fatalf("differs = %v, want [false true]", d)
	}
}

func TestPhrasingsLists(t *testing.T) {
	tt := model.Test{ID: "t-0002", Grade: model.GradeA, Question: "What were the top 2 countries by revenue in 2025?",
		Unit: model.UnitList, Expected: model.Answer{List: []string{"Canada", "Mexico"}}}
	main := mainResult(tt, "Canada and Mexico.")
	got := CheckPhrasings(tt, main, []model.PhrasingAnswer{
		judged(tt, "Top 2 countries by revenue, 2025?", "canada and mexico."),
		judged(tt, "which 2 countries had the highest revenue 2025", "Mexico and Canada."),
	}, DefaultTolerance)
	if d := differs(got); d[0] || !d[1] {
		t.Fatalf("differs = %v, want [false true]", d)
	}
}

func TestPhrasingOf(t *testing.T) {
	tt := revenueTest()
	c := tt
	c.ID, c.Grade = "t-0003", model.GradeC
	tests := []model.Test{tt, {ID: "t-0002", Grade: model.GradeA}, c}
	sens := mainResult(tt, "It was $1,200,000.")
	sens.TestID = tt.ID
	sens.Phrasings = CheckPhrasings(tt, sens, []model.PhrasingAnswer{judged(tt, tt.Phrasings[0], "It was $2M.")}, DefaultTolerance)
	same := mainResult(tt, "It was $1,200,000.")
	same.TestID = "t-0002"
	same.Phrasings = []model.PhrasingAnswer{judged(tt, tt.Phrasings[0], "It was $1.2M.")}
	notScored := sens
	notScored.TestID = "t-0003"
	results := []model.Result{sens, same, notScored}
	headline := []model.Grade{model.GradeA, model.GradeB}

	if PhrasingOf(0, tests, results, headline) != nil {
		t.Error("a run that asked no other phrasings has a phrasing summary")
	}
	p := PhrasingOf(2, tests, results, headline)
	if p == nil || p.Max != 2 || p.Checked != 2 || p.Sensitive != 1 || p.Rate != 50 || len(p.SensitiveIDs) != 1 || p.SensitiveIDs[0] != tt.ID {
		t.Fatalf("summary: %+v", p)
	}
	empty := PhrasingOf(2, tests, nil, headline)
	if empty == nil || empty.Checked != 0 || empty.Sensitive != 0 {
		t.Fatalf("no results: %+v", empty)
	}
}
