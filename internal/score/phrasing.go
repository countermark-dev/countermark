// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"math"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// MaxPhrasings is the most other phrasings run --phrasings asks for each
// question.
const MaxPhrasings = 10

// CheckPhrasings compares the answers to a question's other phrasings with
// the answers to its main question, and marks each phrasing whose answer
// differs. It returns the phrasings with Differs set.
//
// A phrasing differs when its answer is a clear number (or list) that
// matches none of the main question's clear answers. With run --repeat the
// main question has several answers, and a phrasing that matches any of them
// doesn't differ: a changing answer is a flip, not a wording problem.
// Numbers within the test's tolerance count as the same, the same rule the
// scorer uses, so "$1.2M" and "1,200,000" match for a right answer of
// 1,200,000. Phrasings that got no answer or no clear number are never
// marked, and nothing is marked when the main question has no clear answer.
func CheckPhrasings(t model.Test, main model.Result, phrasings []model.PhrasingAnswer, tol Tolerance) []model.PhrasingAnswer {
	out := append([]model.PhrasingAnswer(nil), phrasings...)
	for i := range out {
		out[i].Differs = false
	}
	ref := mainAnswers(main)
	if len(ref) == 0 {
		return out
	}
	allowed := allowedFor(t, tol)
	for i, p := range out {
		if !isClear(p.Verdict, p.Got) {
			continue
		}
		same := false
		for _, a := range ref {
			if sameAnswer(a, p.Got, allowed) {
				same = true
				break
			}
		}
		out[i].Differs = !same
	}
	return out
}

// PhrasingCompared reports whether a result's phrasings were compared with
// its main question: the main question and at least one other phrasing got
// a clear answer.
func PhrasingCompared(r model.Result) bool {
	if len(mainAnswers(r)) == 0 {
		return false
	}
	for _, p := range r.Phrasings {
		if isClear(p.Verdict, p.Got) {
			return true
		}
	}
	return false
}

// mainAnswers is every clear answer the main question got: one, or one per
// attempt with run --repeat.
func mainAnswers(r model.Result) []model.Answer {
	var out []model.Answer
	if len(r.Attempts) > 0 {
		for _, a := range r.Attempts {
			if isClear(a.Verdict, a.Got) {
				out = append(out, a.Got)
			}
		}
		return out
	}
	if isClear(r.Verdict, r.Got) {
		out = append(out, r.Got)
	}
	return out
}

// isClear reports whether an answer is a number or a list the reply stated
// plainly: not an error and not an unclear reply.
func isClear(v model.Verdict, a model.Answer) bool {
	if v == model.Errored || v == model.Unclear {
		return false
	}
	return a.Num != nil || len(a.List) > 0
}

// allowedFor is how far apart two numbers can be and still count as the
// same answer to t: the test's tolerance, else the run's, around the right
// answer.
func allowedFor(t model.Test, tol Tolerance) float64 {
	if t.Tolerance != "" {
		if tt, err := ParseTolerance(t.Tolerance); err == nil {
			tol = tt
		}
	}
	if t.Expected.Num != nil {
		return tol.Allowed(*t.Expected.Num, t.Unit)
	}
	return 0
}

// sameAnswer reports whether two answers are the same: numbers within
// allowed of each other, or the same names in the same order, ignoring case.
func sameAnswer(a, b model.Answer, allowed float64) bool {
	switch {
	case a.Num != nil && b.Num != nil:
		return math.Abs(*a.Num-*b.Num) <= allowed
	case len(a.List) > 0 && len(b.List) > 0:
		return strings.EqualFold(strings.Join(a.List, "\x00"), strings.Join(b.List, "\x00"))
	}
	return false
}

// Phrasing is how often the other phrasings of a question got the same
// answer as the question itself.
type Phrasing struct {
	// Max is the most other phrasings asked for each question.
	Max int
	// Checked is the questions in the score whose phrasings were compared
	// (PhrasingCompared).
	Checked int
	// Sensitive is the questions where another phrasing got a different
	// answer.
	Sensitive int
	// Rate is the phrasing consistency rate: the questions whose phrasings
	// all agreed, as a percent of Checked.
	Rate         int
	SensitiveIDs []string
}

// PhrasingOf works out phrasing consistency for a run that asked other
// phrasings. It returns nil for a run that asked only the main questions.
func PhrasingOf(max int, tests []model.Test, results []model.Result, headline []model.Grade) *Phrasing {
	if max <= 0 {
		return nil
	}
	in := map[string]bool{}
	for _, t := range tests {
		in[t.ID] = InScore(t, headline)
	}
	p := &Phrasing{Max: max}
	for _, r := range results {
		if !in[r.TestID] || !PhrasingCompared(r) {
			continue
		}
		p.Checked++
		if r.PhrasingSensitive() {
			p.Sensitive++
			p.SensitiveIDs = append(p.SensitiveIDs, r.TestID)
		}
	}
	p.Rate = Percent(p.Checked-p.Sensitive, p.Checked)
	return p
}
