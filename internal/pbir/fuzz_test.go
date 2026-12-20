// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pbir

import (
	"testing"

	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
)

// FuzzParse checks that no visual or filter makes Parse, Build, the members
// query or the questions panic: a report holds whatever its authors made.
func FuzzParse(f *testing.F) {
	for p, v := range fabrictest.ReportFiles() {
		if len(p) > 12 && p[len(p)-12:] == "/visual.json" {
			f.Add(v, "")
		}
	}
	f.Add(cardJSON, filterJSON("Advanced", `{"Comparison":{"ComparisonKind":2,"Left":{"Column":{"Expression":{"SourceRef":{"Source":"s"}},"Property":"Amount"}},"Right":{"Literal":{"Value":"10L"}}}}`))
	f.Add(cardJSON, filterJSON("RelativeDate", `{"Between":{"Expression":{"Column":{"Expression":{"SourceRef":{"Source":"s"}},"Property":"Date"}},"LowerBound":{"DateSpan":{"Expression":{"Now":{}},"TimeUnit":0}},"UpperBound":{"DateSpan":{"Expression":{"Now":{}},"TimeUnit":0}}}}`))
	f.Fuzz(func(t *testing.T, visual, filter string) {
		r, err := Parse(one(filter, visual))
		if err != nil {
			return
		}
		plans, _ := Build(r, fixtureOptions())
		for _, p := range plans {
			_ = p.MembersQuery()
			_, _ = p.Questions(nil)
		}
	})
}
