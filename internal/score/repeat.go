// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// MaxRepeat is the most times run --repeat asks each question.
const MaxRepeat = 5

// Combine turns the answers to one question asked several times into one
// result. The question passes only when every attempt passed. Otherwise the
// result is the first attempt that failed, then the first unclear one, then
// the first that got no answer. Every attempt is kept in Attempts, and
// Answers counts how many different answers they gave.
//
// A failure whose attempts gave different answers gets the flip cause, so
// "Why it failed" says the answer changed between runs.
func Combine(t model.Test, attempts []model.Result, tol Tolerance) model.Result {
	if len(attempts) == 0 {
		return model.Result{TestID: t.ID, Question: t.Question, Verdict: model.Errored, Error: "not asked"}
	}
	pick := -1
	for _, want := range []model.Verdict{model.Fail, model.Ambiguous, model.Unclear, model.Errored} {
		for i, a := range attempts {
			if a.Verdict == want {
				pick = i
				break
			}
		}
		if pick >= 0 {
			break
		}
	}
	if pick < 0 {
		pick = 0 // every attempt passed
	}
	out := attempts[pick]
	out.Attempts = make([]model.Attempt, len(attempts))
	var took time.Duration
	for i, a := range attempts {
		out.Attempts[i] = model.Attempt{Verdict: a.Verdict, Got: a.Got, GotText: a.GotText, Reply: a.Reply, Error: a.Error}
		took += a.Duration
	}
	out.Duration = took
	out.Answers = DistinctAnswers(t, out.Attempts, tol)
	if out.Verdict == model.Fail && out.Answers > 1 {
		answered := 0
		for _, a := range out.Attempts {
			if a.Verdict != model.Errored {
				answered++
			}
		}
		out.Cause, out.CauseAgent, out.CauseRight = CauseFlip, fmt.Sprint(out.Answers), fmt.Sprint(answered)
	}
	return out
}

// DistinctAnswers counts the different answers among attempts. Numbers
// within the test's tolerance of each other count as the same answer; every
// reply with no clear number counts as one answer; attempts that got no
// answer at all don't count.
func DistinctAnswers(t model.Test, attempts []model.Attempt, tol Tolerance) int {
	if t.Tolerance != "" {
		if tt, err := ParseTolerance(t.Tolerance); err == nil {
			tol = tt
		}
	}
	allowed := 0.0
	if t.Expected.Num != nil {
		allowed = tol.Allowed(*t.Expected.Num, t.Unit)
	}
	var nums []float64
	lists := map[string]bool{}
	none := false
	for _, a := range attempts {
		switch {
		case a.Verdict == model.Errored:
		case a.Got.Num != nil:
			same := false
			for _, n := range nums {
				if math.Abs(n-*a.Got.Num) <= allowed {
					same = true
					break
				}
			}
			if !same {
				nums = append(nums, *a.Got.Num)
			}
		case len(a.Got.List) > 0:
			lists[strings.ToLower(strings.Join(a.Got.List, "\x00"))] = true
		default:
			none = true
		}
	}
	n := len(nums) + len(lists)
	if none {
		n++
	}
	return n
}

// Consistency is how often repeated questions got the same answer.
type Consistency struct {
	Repeat int // times each question was asked
	// Asked is the questions in the score that got an answer.
	Asked int
	// RightEvery is the questions that were right in every run.
	RightEvery int
	// Flipped is the questions whose runs gave different answers.
	Flipped  int
	FlipRate int // Flipped as a percent of Asked
	Same     int // 100 minus the flip rate: questions that gave one answer every time, as a percent
	FlipIDs  []string
	RightIDs []string
}

// ConsistencyOf works out consistency for a run that asked each question
// more than once. It returns nil for a run that asked each question once.
func ConsistencyOf(repeat int, tests []model.Test, results []model.Result, headline []model.Grade) *Consistency {
	if repeat <= 1 {
		return nil
	}
	in := map[string]bool{}
	for _, t := range tests {
		in[t.ID] = InScore(t, headline)
	}
	c := &Consistency{Repeat: repeat}
	for _, r := range results {
		if !in[r.TestID] || r.Verdict == model.Errored || len(r.Attempts) == 0 {
			continue
		}
		c.Asked++
		if r.Verdict == model.Pass {
			c.RightEvery++
			c.RightIDs = append(c.RightIDs, r.TestID)
		}
		if r.Flipped() {
			c.Flipped++
			c.FlipIDs = append(c.FlipIDs, r.TestID)
		}
	}
	c.FlipRate = Percent(c.Flipped, c.Asked)
	c.Same = Percent(c.Asked-c.Flipped, c.Asked)
	return c
}
