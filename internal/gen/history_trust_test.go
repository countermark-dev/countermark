// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/report"
)

// TestHistoryQueryTextIsNeverWritten is in guarantee 6 of TRUST.md: query
// text from history is never written to the tests file or to a report in
// any format. Only the number of queries a question is based on is.
func TestHistoryQueryTextIsNeverWritten(t *testing.T) {
	// Each statement carries words found nowhere else: an alias, a
	// comment, a column and a value that isn't in the data.
	stmts := []discover.Def{
		q("SELECT SUM(amount) AS alias_q7x1 FROM shop.orders WHERE region = 'North' /* note_k2p9 */", 120),
		q("SELECT channel AS chan_m4v8, COUNT(*) AS cnt_z5w3 FROM shop.orders GROUP BY channel", 80),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'value_r6t2'", 60),
		q("SELECT SUM(amount) FROM shop.orders WHERE colname_h8j4 = 'x'", 40),
	}
	never := []string{"alias_q7x1", "note_k2p9", "chan_m4v8", "cnt_z5w3", "value_r6t2", "colname_h8j4", "SELECT", "GROUP BY", "shop.orders WHERE"}
	out := genHistory(t, histEngine{}, 30, 10, stmts...)
	if out.FromHistory != 2 {
		t.Fatalf("%d tests from history, want 2", out.FromHistory)
	}

	path := filepath.Join(t.TempDir(), "countermark.tests.yaml")
	if err := gen.WriteTests(path, out.Tests); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	written := map[string]string{"tests file": string(file)}

	run := &model.Run{ID: "r", Version: "test", Agent: model.AgentInfo{Name: "agent"}, StartedAt: time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC),
		Headline: []model.Grade{model.GradeA, model.GradeB}, Tolerance: "0.5%", Tests: out.Tests, Finished: true}
	for i, x := range out.Tests {
		v := model.Pass
		if i%3 == 0 {
			v = model.Fail
		}
		run.Results = append(run.Results, model.Result{TestID: x.ID, Question: x.Question, Verdict: v, Got: model.NumAnswer(2), Reply: "2"})
	}
	for _, f := range []report.Format{report.HTML, report.Markdown, report.JSON, report.JUnit} {
		var b bytes.Buffer
		if err := report.Write(&b, f, report.Input{Run: run}); err != nil {
			t.Fatal(err)
		}
		written[string(f)] = b.String()
	}
	for name, s := range written {
		for _, w := range never {
			if strings.Contains(s, w) {
				t.Errorf("the %s holds %q from a query in history", name, w)
			}
		}
		if !strings.Contains(s, "queries from history") {
			t.Errorf("the %s doesn't say how many queries a question is based on", name)
		}
	}
}
