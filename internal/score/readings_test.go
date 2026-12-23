// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestTwoReadings(t *testing.T) {
	other := 4200.0
	test := model.Test{ID: "t-1", Question: "What was sales in 2025?", Unit: model.UnitCurrency, Expected: num(5000), Readings: true,
		Alternates: []model.Alternate{{Cause: CauseDefinition, Agent: "NetSalesAmount", Right: "SalesAmount", Value: &other}}}
	for _, reply := range []string{"Sales were $5,000 in 2025.", "Sales were $4,200 in 2025.", "Sales were $9,999 in 2025."} {
		r := Judge(test, &model.Reply{Text: reply}, DefaultTolerance)
		if r.Verdict != model.Ambiguous {
			t.Errorf("%q: verdict %s, want two readings (ambiguous)", reply, r.Verdict)
		}
		if !strings.Contains(r.CauseText, "5000") || !strings.Contains(r.CauseText, "4200") {
			t.Errorf("%q: the reason doesn't give both values: %q", reply, r.CauseText)
		}
	}
	// No other reading left (gen drops ones that give the same number):
	// scored as usual.
	test.Alternates = nil
	if r := Judge(test, &model.Reply{Text: "Sales were $5,000 in 2025."}, DefaultTolerance); r.Verdict != model.Pass {
		t.Errorf("one reading: verdict %s, want pass", r.Verdict)
	}
	// Not a two-readings question: another definition only explains a
	// wrong answer, as before.
	test.Readings = false
	test.Alternates = []model.Alternate{{Cause: CauseDefinition, Agent: "NetSalesAmount", Right: "SalesAmount", Value: &other}}
	if r := Judge(test, &model.Reply{Text: "Sales were $5,000 in 2025."}, DefaultTolerance); r.Verdict != model.Pass {
		t.Errorf("evidence measure: verdict %s, want pass", r.Verdict)
	}
}
