// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package edgecases

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/discover"
)

// GoldenProposal is what golden.json keeps of a proposal: everything that
// ends up in countermark.yaml and in the sentence people read.
type GoldenProposal struct {
	Sentence string `json:"sentence"`
	discover.Proposal
}

// GoldenResult is what golden.json keeps.
type GoldenResult struct {
	Proposals []GoldenProposal   `json:"proposals"`
	Declined  []discover.Decline `json:"declined,omitempty"`
	Parsed    int                `json:"parsed"`
	Skipped   int                `json:"skipped"`
	Why       map[string]int     `json:"skipped_why,omitempty"`
}

// Golden is the part of a result golden.json compares.
func Golden(r *discover.Result) GoldenResult {
	g := GoldenResult{Declined: r.Declined, Parsed: r.Parsed, Skipped: r.Skipped, Why: r.Why}
	for _, p := range r.Proposals {
		g.Proposals = append(g.Proposals, GoldenProposal{Sentence: discover.Sentence(p), Proposal: p})
	}
	return g
}

func norm(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func matches(p discover.Proposal, m MainDef) bool {
	if m.Table != "" && !strings.EqualFold(p.Table, m.Table) {
		return false
	}
	if m.Expr != "" && norm(p.Expr) != norm(m.Expr) {
		return false
	}
	if norm(p.Filter) != norm(m.Filter) && !(m.Filter == "" && m.Expr == "" && m.Name != "") {
		return false
	}
	if m.Name != "" && !strings.EqualFold(p.Name, m.Name) {
		return false
	}
	if m.DateColumn != "" && !strings.EqualFold(p.DateColumn, m.DateColumn) {
		return false
	}
	if m.Grade != "" && p.Grade != m.Grade {
		return false
	}
	return true
}

// Check tests a result against what the case expects. Integration tests
// call it with results from real databases.
func Check(t *testing.T, c *Case, res *discover.Result) {
	t.Helper()
	e := c.Expect
	if strings.Join(res.Denied, ",") != strings.Join(c.Denied, ",") || strings.Join(res.Unread, ",") != strings.Join(c.Unread, ",") {
		t.Errorf("what couldn't be read isn't shown: denied %v, unread %v", res.Denied, res.Unread)
	}
	if e.None && len(res.Proposals) > 0 {
		t.Errorf("proposed %d measures, want none: %+v", len(res.Proposals), res.Proposals)
	}
	for _, m := range e.Main {
		found := false
		for _, p := range res.Proposals {
			if matches(p, m) {
				found = true
			}
		}
		if !found {
			t.Errorf("no main definition %+v in %s", m, summary(res))
		}
	}
	for _, m := range e.NotMain {
		for _, p := range res.Proposals {
			if matches(p, m) {
				t.Errorf("the trap %+v became a main definition: %s", m, discover.Sentence(p))
			}
		}
	}
	for _, d := range e.Declined {
		found := false
		for _, x := range res.Declined {
			if strings.Contains(strings.ToLower(x.What+" "+x.Why), strings.ToLower(d)) {
				found = true
			}
		}
		if !found {
			t.Errorf("no decline mentions %q: %+v", d, res.Declined)
		}
	}
	if e.Skipped != nil && res.Skipped != *e.Skipped {
		t.Errorf("skipped %d statements, want %d: %v", res.Skipped, *e.Skipped, res.Why)
	}
	for _, col := range e.NoDimension {
		for _, p := range res.Proposals {
			for _, d := range p.Dims {
				if strings.EqualFold(d.Name, col) {
					t.Errorf("%s is a dimension of %s", col, p.Name)
				}
			}
		}
	}
	for _, col := range e.Dimensions {
		found := false
		for _, p := range res.Proposals {
			for _, d := range p.Dims {
				if strings.EqualFold(d.Name, col) {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("%s isn't a dimension of any proposal: %s", col, summary(res))
		}
	}
	if e.Fiscal != nil {
		for _, p := range res.Proposals {
			if p.FiscalStart != *e.Fiscal {
				t.Errorf("%s has fiscal_start_month %d, want %d", p.Name, p.FiscalStart, *e.Fiscal)
			}
		}
	}
	if e.Calendar != nil {
		for _, p := range res.Proposals {
			got := ""
			if p.Calendar != nil {
				got = p.Calendar.Table
			}
			if !strings.EqualFold(got, *e.Calendar) {
				t.Errorf("%s joins the calendar %q for fiscal questions, want %q", p.Name, got, *e.Calendar)
			}
		}
	}
	for _, a := range e.Alternatives {
		found := false
		for _, p := range res.Proposals {
			if a.Table != "" && !strings.EqualFold(p.Table, a.Table) {
				continue
			}
			for _, alt := range p.Alternatives {
				if (a.Expr == "" || norm(alt.Expr) == norm(a.Expr)) && norm(alt.Filter) == norm(a.Filter) &&
					(a.DateColumn == "" || strings.EqualFold(alt.DateColumn, a.DateColumn)) {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("no alternative %+v in %s", a, summary(res))
		}
	}
	for _, n := range e.Notes {
		found := false
		for _, p := range res.Proposals {
			for _, x := range p.Notes {
				if strings.Contains(strings.ToLower(x), strings.ToLower(n)) {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("no note mentions %q: %s", n, summary(res))
		}
	}
}

func summary(r *discover.Result) string {
	var b strings.Builder
	for _, p := range r.Proposals {
		b.WriteString("\n  " + discover.Sentence(p) + " [" + p.Table + ": " + p.Expr)
		if p.Filter != "" {
			b.WriteString(" WHERE " + p.Filter)
		}
		b.WriteString(", by " + p.DateColumn + "]")
	}
	return b.String()
}
