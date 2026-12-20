// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen_test

import (
	"reflect"
	"testing"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// TestMergeKeepsAddedPhrasings: phrasings added to the tests file by hand
// stay when gen writes the test again, whether or not its source changed.
func TestMergeKeepsAddedPhrasings(t *testing.T) {
	q := &model.Query{Measure: "Revenue", Filters: map[string]string{"Date[Year]": "2025"}}
	fresh := model.Test{Source: "semantic-model:S", Question: "What was revenue in 2025?", Query: q, SourceHash: "new",
		Phrasings: []string{"Revenue 2025?", "what's our revenue 2025"}}
	old := fresh
	old.ID, old.SourceHash = "t-0007", "old"
	old.Phrasings = []string{"Revenue 2025?", "what's our revenue 2025", "What were our sales in 2025?", "  ", "revenue 2025 ?"}

	// The source changed: the test is written again, with the added phrasing.
	out, changes := gen.Merge([]model.Test{old}, []model.Test{fresh})
	if len(out) != 1 || len(changes) != 1 || changes[0].What != "changed" || out[0].ID != "t-0007" {
		t.Fatalf("merge: %+v %+v", out, changes)
	}
	want := []string{"Revenue 2025?", "what's our revenue 2025", "What were our sales in 2025?"}
	if !reflect.DeepEqual(out[0].Phrasings, want) {
		t.Errorf("changed test phrasings %q, want %q", out[0].Phrasings, want)
	}

	// Nothing changed: the test stays as it was, hand edits and all.
	old.SourceHash = "new"
	out, changes = gen.Merge([]model.Test{old}, []model.Test{fresh})
	if len(changes) != 0 || !reflect.DeepEqual(out[0].Phrasings, old.Phrasings) {
		t.Errorf("unchanged test phrasings %q, changes %+v", out[0].Phrasings, changes)
	}

	// A test written by hand keeps its phrasings.
	mine := model.Test{ID: "t-0100", Source: "manual", Question: "How many orders in 2025?", Phrasings: []string{"Orders 2025?"}}
	out, _ = gen.Merge([]model.Test{mine}, nil)
	if len(out) != 1 || !reflect.DeepEqual(out[0].Phrasings, mine.Phrasings) {
		t.Errorf("hand-written test: %+v", out)
	}
}
