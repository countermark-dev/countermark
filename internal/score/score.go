// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"math"
	"sort"

	"github.com/countermark-dev/countermark/internal/model"
)

// InScore reports whether a test counts towards the score.
func InScore(t model.Test, headline []model.Grade) bool {
	if t.Status == model.StatusConflict || t.Status == model.StatusStale {
		return false
	}
	for _, g := range headline {
		if t.Grade == g {
			return true
		}
	}
	return false
}

// Summarize counts results and works out the score:
// pass / (pass + fail + unclear) x 100 over the headline grades.
func Summarize(tests []model.Test, results []model.Result, headline []model.Grade) (model.Counts, int) {
	byID := make(map[string]model.Result, len(results))
	for _, r := range results {
		byID[r.TestID] = r
	}
	var c model.Counts
	conflictPairs := map[string]bool{}
	for _, t := range tests {
		if t.Status == model.StatusConflict {
			a, b := t.ID, t.ConflictOf
			if b < a {
				a, b = b, a
			}
			conflictPairs[a+"|"+b] = true
			continue
		}
		if t.Status == model.StatusStale {
			c.Skipped++
			continue
		}
		if !InScore(t, headline) {
			c.GradeC++
			continue
		}
		r, ok := byID[t.ID]
		if !ok {
			c.Skipped++
			continue
		}
		switch r.Verdict {
		case model.Pass:
			c.Pass++
		case model.Fail:
			c.Fail++
		case model.Unclear:
			c.Unclear++
		case model.Ambiguous:
			c.Ambiguous++
		default:
			c.Errors++
			c.Skipped++
		}
	}
	c.Conflicts = len(conflictPairs)
	return c, Percent(c.Pass, c.Scored())
}

// Percent rounds part/whole x 100 to a whole number.
func Percent(part, whole int) int {
	if whole == 0 {
		return 0
	}
	return int(math.Round(float64(part) * 100 / float64(whole)))
}

// Group is a set of failures with the same cause.
type Group struct {
	Cause   Cause
	TestIDs []string
}

// GroupFailures groups failed results by cause, biggest first. Ties keep a stable order.
func GroupFailures(results []model.Result) []Group {
	idx := map[string]int{}
	var groups []Group
	for _, r := range results {
		if r.Verdict != model.Fail {
			continue
		}
		c := Cause{Key: r.Cause, Agent: r.CauseAgent, Right: r.CauseRight}
		if c.Key == "" {
			c.Key = CauseUnknown
		}
		k := c.GroupKey()
		i, ok := idx[k]
		if !ok {
			i = len(groups)
			idx[k] = i
			groups = append(groups, Group{Cause: c})
		}
		groups[i].TestIDs = append(groups[i].TestIDs, r.TestID)
	}
	sort.SliceStable(groups, func(a, b int) bool {
		if len(groups[a].TestIDs) != len(groups[b].TestIDs) {
			return len(groups[a].TestIDs) > len(groups[b].TestIDs)
		}
		// Causes that couldn't be worked out go last among equals.
		return groups[a].Cause.Named() && !groups[b].Cause.Named()
	})
	return groups
}

// MeasureScore is how one measure did.
type MeasureScore struct {
	Measure string
	Tests   int
	Pass    int
	Percent int
}

// WeakestMeasures lists measures in the score, lowest pass rate first.
func WeakestMeasures(tests []model.Test, results []model.Result, headline []model.Grade, n int) []MeasureScore {
	byID := map[string]model.Result{}
	for _, r := range results {
		byID[r.TestID] = r
	}
	agg := map[string]*MeasureScore{}
	var order []string
	for _, t := range tests {
		m := t.MeasureName()
		if m == "" || !InScore(t, headline) {
			continue
		}
		r, ok := byID[t.ID]
		if !ok || r.Verdict == model.Errored {
			continue
		}
		ms, ok := agg[m]
		if !ok {
			ms = &MeasureScore{Measure: m}
			agg[m] = ms
			order = append(order, m)
		}
		ms.Tests++
		if r.Verdict == model.Pass {
			ms.Pass++
		}
	}
	out := make([]MeasureScore, 0, len(order))
	for _, m := range order {
		ms := agg[m]
		ms.Percent = Percent(ms.Pass, ms.Tests)
		out = append(out, *ms)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Percent != out[b].Percent {
			return out[a].Percent < out[b].Percent
		}
		return out[a].Tests > out[b].Tests
	})
	if n > 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

// Band puts a score in a coarse band for usage data, never the exact score.
func Band(score int) string {
	switch {
	case score >= 85:
		return "85-100"
	case score >= 70:
		return "70-84"
	case score >= 50:
		return "50-69"
	default:
		return "0-49"
	}
}
