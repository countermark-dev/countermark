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
		"I don't know.": model.Unclear,
	} {
		if res := Judge(cnt, &model.Reply{Text: text}, DefaultTolerance); res.Verdict != want || res.Cause == CauseNoAccess {
			t.Errorf("%q: %s cause %q, want %s", text, res.Verdict, res.Cause, want)
		}
	}
}
