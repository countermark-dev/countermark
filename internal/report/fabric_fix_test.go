// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// For a Fabric data agent, the fix says where the instructions go and that
// the agent must be published. Other platforms keep the general wording.
func TestFabricFixSaysWhere(t *testing.T) {
	base := fullDemo(t)
	r := *base
	r.Results = append([]model.Result(nil), base.Results...)
	n := 0
	for i, res := range r.Results {
		if res.Verdict == model.Fail {
			r.Results[i].Cause, r.Results[i].CauseAgent, r.Results[i].CauseRight = score.CausePeriod, "October 2026", "November 2026"
			n++
		}
	}
	if n == 0 {
		t.Fatal("the demo has no failures")
	}
	r.Agent.Kind = "fabric"
	v := Build(Input{Run: &r, Currency: "$"})
	if len(v.Failures) == 0 {
		t.Fatal("no failures in the view")
	}
	for _, f := range v.Failures {
		if !strings.Contains(f.Fix, FabricWhere) {
			t.Errorf("fix: %s", f.Fix)
		}
		if !strings.Contains(f.Prompt, "In Fabric, add to the data agent's instructions that today is the current date") || !strings.Contains(f.Prompt, "publish the agent") {
			t.Errorf("prompt: %s", f.Prompt)
		}
	}
	r.Agent.Kind = "foundry"
	for _, f := range Build(Input{Run: &r, Currency: "$"}).Failures {
		if strings.Contains(f.Fix+f.Prompt, "Fabric") || !strings.Contains(f.Prompt, "Update the agent's instructions so") {
			t.Errorf("foundry: %s | %s", f.Fix, f.Prompt)
		}
	}
}
