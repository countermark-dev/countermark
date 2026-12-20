// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// repeatedDemo is the full demo as if each question had been asked three
// times: the first two failures with a number gave a different answer in
// the middle run, everything else gave the same answer every time.
func repeatedDemo(t *testing.T) *model.Run {
	t.Helper()
	base := fullDemo(t)
	r := *base
	r.Repeat = 3
	r.Results = make([]model.Result, len(base.Results))
	flips := 0
	for i, res := range base.Results {
		a := model.Attempt{Verdict: res.Verdict, Got: res.Got, GotText: res.GotText, Reply: res.Reply, Error: res.Error}
		res.Attempts = []model.Attempt{a, a, a}
		res.Answers = 1
		if res.Verdict == model.Errored {
			res.Answers = 0
		}
		if res.Verdict == model.Fail && res.Got.Num != nil && flips < 2 {
			flips++
			other := a
			other.Got = model.NumAnswer(*res.Got.Num * 3)
			other.GotText = "a different number"
			res.Attempts[1] = other
			res.Answers = 2
			res.Cause, res.CauseAgent, res.CauseRight = score.CauseFlip, "2", "3"
		}
		r.Results[i] = res
	}
	if flips != 2 {
		t.Fatalf("the demo has %d failures with a number, want 2 or more", flips)
	}
	return &r
}

func TestRepeatedView(t *testing.T) {
	r := repeatedDemo(t)
	v := Build(Input{Run: r, Currency: "$", Sample: true})
	c := v.Consistency
	if v.Repeat != 3 || c == nil || c.Repeat != 3 || c.Flipped != 2 || len(c.Flips) != 2 || c.Asked == 0 || c.RightEvery != v.Counts.Pass {
		t.Fatalf("consistency: repeat %d %+v", v.Repeat, c)
	}
	for _, f := range c.Flips {
		if len(f.Answers) != 3 || f.Answers[1] != "a different number" || f.Question == "" {
			t.Errorf("flip %s: %q", f.ID, f.Answers)
		}
	}
	found := 0
	for _, f := range v.Failures {
		if f.Cause != "different answers between runs" {
			continue
		}
		found++
		if len(f.Runs) != 3 || !strings.Contains(f.Why, "Gave 2 different answers in 3 runs.") ||
			!strings.Contains(f.Prompt, "Asked 3 times, it answered") || !strings.Contains(f.Prompt, "--repeat 3`") ||
			!strings.Contains(f.Prompt, "gives the same answer every time") {
			t.Errorf("flip failure %s:\nwhy %q\nprompt %q", f.ID, f.Why, f.Prompt)
		}
	}
	if found != 2 {
		t.Errorf("%d flip failures, want 2", found)
	}
	agreed, disagreed := 0, 0
	for _, row := range v.Tests {
		if row.Agreed == nil {
			continue
		}
		if *row.Agreed {
			agreed++
		} else {
			disagreed++
		}
	}
	if disagreed != 2 || agreed == 0 {
		t.Errorf("rows: %d agreed, %d disagreed", agreed, disagreed)
	}

	var html, md, js bytes.Buffer
	in := Input{Run: r, Currency: "$", Sample: true}
	for f, b := range map[Format]*bytes.Buffer{HTML: &html, Markdown: &md, JSON: &js} {
		if err := Write(b, f, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"Asked 3 times each", "Right every time", "Flip rate", "a different number", "runs disagreed", "same in all 3 runs", "Tested with Countermark"} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("html has no %q", want)
		}
	}
	for _, want := range []string{"**Right every time:**", "**Flip rate:**", "| Flipped | Question | Each run's answer |", "Tested with [Countermark](https://countermark.sh)"} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown has no %q", want)
		}
	}
	var j JSONReport
	if err := json.Unmarshal(js.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	if j.Repeat != 3 || j.Consistency == nil || j.Consistency.Flipped != 2 || len(j.Consistency.Flips) != 2 || !j.Credit {
		t.Errorf("json: repeat %d %+v credit %v", j.Repeat, j.Consistency, j.Credit)
	}
}

func TestNoCredit(t *testing.T) {
	in := input(t)
	in.NoCredit = true
	var html, md, js bytes.Buffer
	for f, b := range map[Format]*bytes.Buffer{HTML: &html, Markdown: &md, JSON: &js} {
		if err := Write(b, f, in); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(html.String(), "Tested with Countermark") || strings.Contains(md.String(), "Tested with") {
		t.Error("report.credit off, but the link is there")
	}
	var j JSONReport
	if err := json.Unmarshal(js.Bytes(), &j); err != nil || j.Credit || j.Consistency != nil || j.Repeat != 0 {
		t.Errorf("json: %v credit %v consistency %v", err, j.Credit, j.Consistency)
	}
}
