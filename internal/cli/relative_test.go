// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// shiftRelative makes the relative tests look as if they were worked out a
// month earlier, with a right answer that is now wrong for today.
func shiftRelative(t *testing.T, path string, breakCalendar bool) int {
	t.Helper()
	tests, err := gen.ReadTests(path)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for i := range tests {
		r := tests[i].Relative
		if r == nil || tests[i].Status != model.StatusActive {
			continue // a conflict isn't asked, so it isn't worked out again
		}
		r.Period, r.AsOf = "1999-01", "1999-02-01"
		v := 123456.0
		tests[i].Expected = model.NumAnswer(v)
		if breakCalendar {
			c := *r.Calendar
			c.Month, c.Quarter, c.Year = "NoSuchColumn", "NoSuchColumn", "NoSuchColumn"
			r.Calendar = &c
		}
		n++
	}
	if err := gen.WriteTests(path, tests); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRelativeQuestionsAreWorkedOutAgain(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "init", "--yes", "--agent", "demo"); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}
	r := cm(t, "run", "--gate", "0", "--json")
	if r.code != 0 {
		t.Fatalf("run: %d %s", r.code, r.err)
	}
	var before struct{ Counts model.Counts }
	json.Unmarshal([]byte(r.out), &before)

	n := shiftRelative(t, "tests/countermark.tests.yaml", false)
	if n == 0 {
		t.Fatal("the demo has no relative questions")
	}
	r = cm(t, "run", "--gate", "0")
	if r.code != 0 || !strings.Contains(r.err, "about last month or last quarter") || !strings.Contains(r.err, "worked out again for today's date") {
		t.Fatalf("run after a period change: %d\n%s\n%s", r.code, r.out, r.err)
	}
	after := store{dir: RunsDir}.latest(nil)
	if after == nil {
		t.Fatal("no saved run")
	}
	if after.Counts != before.Counts {
		t.Errorf("scored against the old answers: %+v, before %+v", after.Counts, before.Counts)
	}
	for _, tt := range after.Tests {
		if tt.Relative != nil && tt.Status == model.StatusActive && (tt.Relative.Period == "1999-01" || *tt.Expected.Num == 123456) {
			t.Errorf("%s kept the old period's answer", tt.ID)
		}
	}

	// When the answer can't be worked out again, the test isn't asked.
	shiftRelative(t, "tests/countermark.tests.yaml", true)
	r = cm(t, "run", "--gate", "0")
	if !strings.Contains(r.err, "skipped: the right answer") && !strings.Contains(r.err, "skipped: the right answers") {
		t.Fatalf("no stale line: %d\n%s", r.code, r.err)
	}
	r = cm(t, "run", "--gate", "0", "--json")
	var stale struct{ Counts model.Counts }
	json.Unmarshal([]byte(r.out), &stale)
	if stale.Counts.Skipped < n {
		t.Errorf("skipped %d, want at least %d: %+v", stale.Counts.Skipped, n, stale.Counts)
	}
	if got := stale.Counts.Pass + stale.Counts.Fail + stale.Counts.Unclear; got != before.Counts.Pass+before.Counts.Fail+before.Counts.Unclear-n {
		t.Errorf("asked %d, want %d fewer than %d", got, n, before.Counts.Pass+before.Counts.Fail+before.Counts.Unclear)
	}
}
