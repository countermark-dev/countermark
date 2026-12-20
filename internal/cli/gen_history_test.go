// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/ui"
)

// TestHistoryNoteOnPostgres: on Postgres, gen --from-history says once that
// history gives no filter values, in plain, animated and --json output. On
// SQL Server it says nothing of the kind.
func TestHistoryNoteOnPostgres(t *testing.T) {
	plain := ui.Plain
	term := ui.Mode{Animate: true, Width: 80}
	for _, engine := range []string{"postgres", "sqlserver", "bigquery"} {
		note := history.NoteFor(engine)
		if (note != "") != (engine == "postgres") {
			t.Fatalf("%s: note %q", engine, note)
		}
		out := &gen.Output{History: &gen.HistoryInfo{Statements: 3, Queries: 12, Note: note}, FromHistory: 1}
		for name, a := range map[string]*App{
			"plain":    {Mode: &plain},
			"animated": {Mode: &term},
			"json":     {Mode: &plain, JSON: true},
		} {
			var o, e bytes.Buffer
			a.Out, a.Err = &o, &e
			a.genSummary(out, "tests/countermark.tests.yaml")
			all := o.String() + e.String()
			n := strings.Count(all, "pg_stat_statements")
			if engine == "postgres" && n != 1 {
				t.Errorf("%s on postgres: the note is there %d times, want once:\n%s", name, n, all)
			}
			if engine != "postgres" && n != 0 {
				t.Errorf("%s on %s: a Postgres note:\n%s", name, engine, all)
			}
			if name == "json" {
				var j struct {
					FromHistory struct {
						Note string `json:"note"`
					} `json:"from_history"`
				}
				if err := json.Unmarshal(o.Bytes(), &j); err != nil {
					t.Fatal(err)
				}
				if j.FromHistory.Note != note {
					t.Errorf("json on %s: note %q, want %q", engine, j.FromHistory.Note, note)
				}
			}
		}
	}
}
