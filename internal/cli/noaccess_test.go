// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// When the agent says it can't reach its data, the run names that cause and
// its fix, not "questions weren't answered".
func TestUnansweredNoAccess(t *testing.T) {
	j := askJob{Info: &model.AgentInfo{Name: "Sales Agent"}, ResumeHint: "countermark run --resume"}
	errs := []model.Result{
		{TestID: "t-1", Verdict: model.Errored, Cause: score.CauseNoAccess, Error: `the agent can't access the data: "I can’t access the sales data to calculate this."`},
		{TestID: "t-2", Verdict: model.Errored, Error: "timed out"},
	}
	e := unansweredProblem(j, errs, 20)
	p := e.Problem
	if e.Code != ExitUnreachable || e.ErrCode != "no-access" || p.What != "Agent can't access the data: 1 of 20 questions" {
		t.Fatalf("%d %s %q", e.Code, e.ErrCode, p.What)
	}
	if !strings.Contains(p.Why[0], "I can’t access the sales data") || len(p.Fixes) != 1 || !strings.Contains(p.Fixes[0].Text, "semantic model") || p.Fixes[0].Command != "countermark run --resume" {
		t.Fatalf("%+v", p)
	}
	if e := unansweredProblem(j, errs[1:], 20); e.ErrCode != "unanswered" {
		t.Fatalf("other errors: %s", e.ErrCode)
	}
}
