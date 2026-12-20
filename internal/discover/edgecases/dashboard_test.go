// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package edgecases

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/databricks"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// goldenDashboard is what golden.json keeps of a dashboard case: every
// question with the SQL that works out its answer, and every skipped
// widget with its reason.
type goldenDashboard struct {
	Widgets   int                   `json:"widgets"`
	Questions []goldenDashQuestion  `json:"questions"`
	Skipped   []databricks.DashSkip `json:"skipped"`
	Probes    []string              `json:"probes"`
}

type goldenDashQuestion struct {
	Question string `json:"question"`
	Unit     string `json:"unit"`
	SQL      string `json:"sql"`
	Evidence string `json:"evidence"`
}

// warehouseTypes maps fixture column types to the Statement Execution
// API's type names.
var warehouseTypes = map[string]string{"int": "INT", "decimal": "DECIMAL", "text": "STRING", "date": "DATE",
	"timestamp": "TIMESTAMP", "timestamptz": "TIMESTAMP", "bool": "BOOLEAN"}

func runDashboard(t *testing.T, c *Case) {
	d := c.Dashboard
	def, err := json.Marshal(d.Definition)
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	cols := func(sql string) ([]databricks.DashColumn, error) {
		sent = append(sent, sql)
		if err := readonly.CheckSelect(sql); err != nil {
			t.Errorf("a query that fails the read-only check was sent: %v", err)
			return nil, err
		}
		if strings.Contains(sql, "missing") {
			return nil, &databricks.SQLError{Code: "BAD_REQUEST", Message: "[TABLE_OR_VIEW_NOT_FOUND] The table or view cannot be found."}
		}
		var out []databricks.DashColumn
		for _, col := range d.Columns {
			out = append(out, databricks.DashColumn{Name: col.Name, Type: warehouseTypes[col.Type]})
		}
		return out, nil
	}
	plan, err := databricks.PlanDashboard(c.Title, string(def), databricks.DashboardRef{}, cols)
	if err != nil {
		t.Fatal(err)
	}
	g := goldenDashboard{Widgets: plan.Widgets, Skipped: plan.Skips, Probes: sent}
	asked := map[string]bool{}
	for _, q := range plan.Questions {
		if err := readonly.CheckSelect(q.SQL); err != nil {
			t.Errorf("%s: %v", q.Question, err)
		}
		sent = append(sent, q.SQL)
		asked[q.Question] = true
		g.Questions = append(g.Questions, goldenDashQuestion{Question: q.Question, Unit: string(q.Unit), SQL: q.SQL, Evidence: q.Evidence(c.Title)})
	}
	for _, want := range d.Questions {
		if !asked[want] {
			t.Errorf("no question %q", want)
		}
	}
	got := map[string]int{}
	for _, s := range plan.Skips {
		got[s.Reason]++
	}
	for r, n := range d.Skipped {
		if got[r] != n {
			t.Errorf("%d widgets skipped for %q, want %d", got[r], r, n)
		}
	}
	for r, n := range got {
		if _, ok := d.Skipped[r]; !ok {
			t.Errorf("%d widgets skipped for %q, which the case doesn't expect", n, r)
		}
	}
	for _, s := range sent {
		for _, bad := range d.NotSent {
			if strings.Contains(s, bad) {
				t.Errorf("sent %q:\n%s", bad, s)
			}
		}
	}

	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	path := filepath.Join(dir, c.Folder(), "golden.json")
	if *update {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v: run go test ./internal/discover/edgecases -update to write it, then read it", err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != string(b) {
		t.Errorf("the dashboard's questions changed. Got:\n%s", b)
	}
}
