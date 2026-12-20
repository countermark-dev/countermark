// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package edgecases

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/pbir"
)

// reportGolden is what a report case's golden.json holds: every question
// with its DAX and evidence, every rows query, and every visual skipped.
type reportGolden struct {
	Questions []reportQuestion `json:"questions"`
	Rows      []string         `json:"rows_queries,omitempty"`
	Skipped   []pbir.Skip      `json:"skipped"`
}

type reportQuestion struct {
	Question string `json:"question"`
	DAX      string `json:"dax"`
	Evidence string `json:"evidence"`
	Notes    string `json:"notes"`
}

// runReport reads a report case's PBIR files, plans its visuals and writes
// their questions. Grouped visuals are planned but not asked: their rows
// come from the semantic model, so the golden file holds the query that
// lists them.
func runReport(t *testing.T, c *Case) {
	rc := c.Report
	if rc == nil || len(rc.Files) == 0 {
		t.Fatal("a report case with no report")
	}
	now, err := time.Parse("2006-01-02", rc.Now)
	if err != nil {
		t.Fatalf("now: %v", err)
	}
	files := map[string]string{
		"definition.pbir":             `{"version":"4.0","datasetReference":{"byConnection":{"connectionString":"semanticmodelid=00000000-0000-0000-0000-000000000001"}}}`,
		"definition/report.json":      `{}`,
		"definition/pages/pages.json": `{}`,
	}
	for p, v := range rc.Files {
		files[p] = v
	}
	r, err := pbir.Parse(files)
	if err != nil {
		t.Fatal(err)
	}
	plans, skips := pbir.Build(r, pbir.Options{ReportName: "Sales", Now: now})
	g := reportGolden{Questions: []reportQuestion{}, Skipped: skips}
	if g.Skipped == nil {
		g.Skipped = []pbir.Skip{}
	}
	for _, p := range plans {
		if len(p.Groups) > 0 {
			g.Rows = append(g.Rows, p.MembersQuery())
			continue
		}
		qs, why := p.Questions(nil)
		if why != "" {
			g.Skipped = append(g.Skipped, pbir.Skip{Page: p.Page, Visual: p.Title, Reason: why})
		}
		for _, q := range qs {
			g.Questions = append(g.Questions, reportQuestion{Question: q.Phrasings[0], DAX: q.DAX, Evidence: q.Evidence, Notes: q.Notes})
		}
	}

	var questions, dax, reasons []string
	for _, q := range g.Questions {
		questions = append(questions, q.Question)
		dax = append(dax, q.DAX)
	}
	dax = append(dax, g.Rows...)
	for _, k := range g.Skipped {
		reasons = append(reasons, k.Reason)
	}
	must := func(what string, want []string, in []string) {
		all := strings.Join(in, "\n")
		for _, w := range want {
			if !strings.Contains(all, w) {
				t.Errorf("no %s has %q. Got:\n%s", what, w, all)
			}
		}
	}
	must("question", rc.Questions, questions)
	must("DAX query", rc.DAX, dax)
	must("skip reason", rc.Skipped, reasons)
	for _, w := range rc.NotDAX {
		if all := strings.Join(dax, "\n"); strings.Contains(all, w) {
			t.Errorf("a DAX query has %q, which it must not. Got:\n%s", w, all)
		}
	}

	got, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join(dir, c.Folder(), "golden.json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v: run go test ./internal/discover/edgecases -update to write it, then read it", err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != string(got) {
		t.Errorf("the report case's output changed. Got:\n%s", got)
	}
}
