// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

// The five replies a Fabric data agent gave in the live test when called by
// a service principal that had no access to its semantic model. None is an
// answer: each is its own cause, not a wrong or unclear answer.
var fabricNoAccess = []string{
	"I can’t retrieve this because I don’t have access to the required sales-data artifact. Please grant access to artifact **63acb575-33f9-47b8-b441-104dc2eb0145**.",
	"I can’t retrieve the sales data because access is currently denied. Grant access to artifact `63acb575-33f9-47b8-b441-104dc2eb0145` and I’ll calculate last month’s revenue.",
	"I couldn’t retrieve the value because access to the sales data artifact is denied. Please grant access to artifact **63acb575-33f9-47b8-b441-104dc2eb0145**.",
	"I can’t access the sales data to calculate this. Please grant access to artifact **63acb575-33f9-47b8-b441-104dc2eb0145** and retry.",
	"I can’t access the sales data artifact needed to calculate last month’s customer count. Please confirm access to artifact **63acb575-33f9-47b8-b441-104dc2eb0145**.",
	// From a later run, as a workspace Member, that the first pattern missed.
	"I can’t retrieve the 2026 order total because the sales data artifact isn’t accessible.",
	"I can’t retrieve 2026 revenue because the sales-data artifact is currently unavailable. Please grant access and retry.",
	"I can’t retrieve the customer count because the sales-data artifact isn’t accessible. Please grant access and retry.",
}

// Replies from the same run that say only that the query failed. That can be
// any error, so they stay unclear.
var fabricQueryFailed = []string{
	"I couldn’t retrieve the sales amount because the data query could not be completed.",
	"I couldn’t retrieve the value because the sales-data query could not be completed.",
	"I couldn’t retrieve the average order value because the data query could not be completed.",
	"I couldn’t retrieve the revenue data because the query failed.",
	"I couldn’t retrieve the sales data to calculate this.",
	"I couldn’t retrieve the returns rate for Canada in 2024 because the data query failed.",
	"I couldn’t retrieve the 2024 revenue because the data query failed.",
	"I couldn’t retrieve the 2024 order total because the data query failed.",
	"I couldn’t retrieve the gross margin for last month because the sales query did not complete.",
	"I couldn’t retrieve the average order value for last quarter because the data query failed.",
	"I couldn’t retrieve the customer count for last month because the sales-data query could not be completed.",
}

func TestQueryFailedStaysUnclear(t *testing.T) {
	// The year is in the question, as it was in the run, so it isn't an answer.
	rev := model.Test{ID: "t-1", Question: "What was revenue in 2024?", Unit: model.UnitCurrency, Expected: num(997602.64)}
	for _, text := range fabricQueryFailed {
		if res := Judge(rev, &model.Reply{Text: text}, DefaultTolerance); res.Verdict != model.Unclear || res.Cause == CauseNoAccess {
			t.Errorf("%q: %s cause %q, want unclear", text, res.Verdict, res.Cause)
		}
	}
}

func TestNoAccessIsItsOwnCause(t *testing.T) {
	rev := model.Test{ID: "t-1", Question: "What was revenue last month?", Unit: model.UnitCurrency, Expected: num(997602.64)}
	list := model.Test{ID: "t-2", Question: "Top 3 products?", Expected: model.Answer{List: []string{"A", "B", "C"}}}
	for _, text := range fabricNoAccess {
		for _, tc := range []model.Test{rev, list} {
			res := Judge(tc, &model.Reply{Text: text}, DefaultTolerance)
			if res.Verdict != model.Errored || res.Cause != CauseNoAccess || res.Got.Num != nil {
				t.Errorf("%s %q: %s cause %q got %v", tc.ID, text, res.Verdict, res.Cause, res.Got)
				continue
			}
			if !strings.HasPrefix(res.Error, "the agent can't access the data: \"I can") && !strings.HasPrefix(res.Error, "the agent can't access the data: \"I couldn") {
				t.Errorf("error: %s", res.Error)
			}
		}
	}
	c := Cause{Key: CauseNoAccess}
	why, fix := c.Explain()
	if c.Long() != "Agent can't access the data" || !c.Named() || !strings.Contains(why, "doesn't have access") || !strings.Contains(fix, "semantic model") || !strings.Contains(fix, "run --resume") {
		t.Errorf("labels: %q %q %q", c.Long(), why, fix)
	}
}

// Other replies keep their verdicts: a plain refusal is unclear, and words
// about access in a real answer don't stop it being scored.
func TestNoAccessLeavesOtherReplies(t *testing.T) {
	cnt := model.Test{ID: "t-3", Question: "How many orders in 2025?", Unit: model.UnitCount, Expected: num(1204)}
	for text, want := range map[string]model.Verdict{
		"Sorry, I can't answer that.":                                  model.Unclear,
		"There were 1,204 orders. Access to the report is in the app.": model.Pass,
		"There were 1,204 orders; every manager has access to them.":   model.Pass,
		"I don't know.": model.Unclear} {
		if res := Judge(cnt, &model.Reply{Text: text}, DefaultTolerance); res.Verdict != want || res.Cause == CauseNoAccess {
			t.Errorf("%q: %s cause %q, want %s", text, res.Verdict, res.Cause, want)
		}
	}
}
