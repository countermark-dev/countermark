// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const definitionsConfig = `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  files:
    command: "DUCK"
    tables: { orders: orders.csv }
    measures:
      - { name: revenue, expr: SUM(amount), table: orders, date_column: order_date, grade: C }
      - { name: orders, expr: COUNT(*), table: orders, date_column: order_date }
`

func TestDefinitionsList(t *testing.T) {
	t.Chdir(t.TempDir())
	os.WriteFile("countermark.yaml", []byte(strings.Replace(definitionsConfig, "DUCK", "duckdb", 1)), 0o644)
	os.WriteFile("definitions.yaml", []byte(`version: 1
definitions:
  - { name: units, expr: SUM(qty), table: orders, date_column: order_date, source: history, queries: 12 }
`), 0o644)
	r := cm(t, "definitions", "list", "--json")
	var d definitionsJSON
	if err := json.Unmarshal([]byte(r.out), &d); err != nil || d.Schema != DefinitionsSchema {
		t.Fatalf("definitions list --json: %v\n%s%s", err, r.out, r.err)
	}
	if d.Confirmed != 1 || d.Suggested != 1 || d.Unconfirmed != 1 || len(d.Measures) != 3 {
		t.Fatalf("counts %d/%d/%d, %d measures: %+v", d.Confirmed, d.Suggested, d.Unconfirmed, len(d.Measures), d.Measures)
	}
	from := map[string]string{}
	for _, m := range d.Measures {
		from[m.Name] = m.Status + ": " + m.From
	}
	for name, want := range map[string]string{"units": "suggested: Suggested from query history (12 queries)",
		"revenue": "unconfirmed: Suggested by discovery", "orders": "confirmed: Written in countermark.yaml"} {
		if from[name] != want {
			t.Errorf("%s: %q, want %q", name, from[name], want)
		}
	}
	r = cm(t, "definitions", "list")
	if !strings.Contains(r.out, "1 confirmed, 1 suggested, 1 unconfirmed") {
		t.Errorf("definitions list doesn't count: %s", r.out)
	}
	r = cm(t, "definitions", "remove", "units")
	if r.code != 0 {
		t.Fatalf("remove: %d %s", r.code, r.err)
	}
	if b, _ := os.ReadFile("definitions.yaml"); strings.Contains(string(b), "units") {
		t.Errorf("remove left units in:\n%s", b)
	}
	if r := cm(t, "definitions", "remove", "nothing"); r.code != ExitConfig || !strings.Contains(r.out+r.err, "no measure named nothing") {
		t.Errorf("remove of an unknown measure: %d %s%s", r.code, r.out, r.err)
	}
	if r := cm(t, "definitions", "confirm"); r.code != ExitConfig || !strings.Contains(r.out+r.err, "needs the measure's name") {
		t.Errorf("confirm with no name: %d %s%s", r.code, r.out, r.err)
	}
}

// TestDefinitionsFilesIntegration confirms and edits definitions with the
// real duckdb command: each one runs read-only first, and one that doesn't
// return a number leaves definitions.yaml as it was.
func TestDefinitionsFilesIntegration(t *testing.T) {
	duck := os.Getenv("COUNTERMARK_TEST_DUCKDB")
	if duck == "" {
		p, err := exec.LookPath("duckdb")
		if err != nil {
			t.Skip("duckdb isn't on PATH and COUNTERMARK_TEST_DUCKDB isn't set")
		}
		duck = p
	}
	t.Chdir(t.TempDir())
	os.WriteFile("orders.csv", []byte("order_id,order_date,status,amount\n1,2025-01-03,shipped,120.50\n2,2025-02-09,cancelled,80.00\n3,2025-03-02,shipped,45.25\n"), 0o600)
	os.WriteFile("countermark.yaml", []byte(strings.Replace(definitionsConfig, "DUCK", filepath.ToSlash(duck), 1)), 0o644)

	// Before anyone confirms it, revenue is a guess from the columns: a
	// question one query answers is Medium (B), and none is High.
	before := revenueGrades(t)
	if before["B"] == 0 || before["A"] != 0 {
		t.Fatalf("revenue grades before confirming: %v", before)
	}

	r := cm(t, "definitions", "confirm", "revenue", "--by", "Ada Lovelace")
	if r.code != 0 || !strings.Contains(r.out, "revenue returns 245.75") {
		t.Fatalf("confirm revenue: %d\n%s%s", r.code, r.out, r.err)
	}
	// Confirmed, the same questions are High (A).
	if after := revenueGrades(t); after["A"] == 0 || after["A"] < before["B"] || after["C"] != 0 {
		t.Fatalf("revenue grades after confirming: %v (before %v)", after, before)
	}
	b, _ := os.ReadFile("definitions.yaml")
	for _, want := range []string{"name: revenue", "source: confirmed", "confirmed_by: Ada Lovelace", "confirmed_at: "} {
		if !strings.Contains(string(b), want) {
			t.Errorf("definitions.yaml has no %q:\n%s", want, b)
		}
	}

	r = cm(t, "definitions", "edit", "revenue", "--filter", "status <> 'cancelled'", "--by", "Ada Lovelace")
	if r.code != 0 || !strings.Contains(r.out, "revenue returns 165.75") {
		t.Fatalf("edit revenue: %d\n%s%s", r.code, r.out, r.err)
	}
	before, _ := os.ReadFile("definitions.yaml")
	r = cm(t, "definitions", "edit", "revenue", "--expr", "SUM(no_such_column)")
	if r.code != ExitConfig || !strings.Contains(r.out+r.err, "doesn't return a number") {
		t.Fatalf("edit to a broken expression: %d\n%s%s", r.code, r.out, r.err)
	}
	if after, _ := os.ReadFile("definitions.yaml"); string(after) != string(before) {
		t.Errorf("a definition that failed its check was saved:\n%s", after)
	}

	// run and gen use the confirmed definition: doctor counts it.
	r = cm(t, "definitions", "list", "--json")
	var d definitionsJSON
	json.Unmarshal([]byte(r.out), &d)
	if d.Confirmed != 2 || d.Unconfirmed != 0 {
		t.Errorf("after confirming: %+v", d)
	}
}

// revenueGrades runs gen and counts the revenue tests by grade.
func revenueGrades(t *testing.T) map[string]int {
	t.Helper()
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %d\n%s%s", r.code, r.out, r.err)
	}
	b, err := os.ReadFile("tests/countermark.tests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Tests []struct {
			Grade string `yaml:"grade"`
			Query *struct {
				Measure string `yaml:"measure"`
			} `yaml:"query"`
		} `yaml:"tests"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, x := range f.Tests {
		if x.Query != nil && x.Query.Measure == "revenue" {
			n[x.Grade]++
		}
	}
	return n
}
