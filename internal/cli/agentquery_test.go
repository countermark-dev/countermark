// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

// TestAgentQueryIntegration runs the agent's own SQL on real files with the
// duckdb command: a right query with a wrong reply is named misreported, a
// wrong query is shown as the place the difference is, and a write the
// agent shares is never run.
func TestAgentQueryIntegration(t *testing.T) {
	duck := os.Getenv("COUNTERMARK_TEST_DUCKDB")
	if duck == "" {
		p, err := exec.LookPath("duckdb")
		if err != nil {
			t.Skip("duckdb isn't on PATH and COUNTERMARK_TEST_DUCKDB isn't set")
		}
		duck = p
	}
	t.Chdir(t.TempDir())
	os.WriteFile("orders.csv", []byte("order_id,status,amount\n1,shipped,120.50\n2,shipped,80.00\n3,returned,45.25\n4,shipped,300.00\n5,cancelled,15.00\n6,shipped,99.99\n"), 0o600)
	os.MkdirAll("tests", 0o755)
	os.WriteFile("tests/questions.csv", []byte("question,answer\nWhat is total revenue?,660.74\nWhat is revenue from returns?,45.25\nHow many orders were cancelled?,1\n"), 0o600)
	replies := map[string]map[string]string{
		"What is total revenue?":          {"answer": "Total revenue is 600.", "sql": "SELECT SUM(amount) FROM orders"},
		"What is revenue from returns?":   {"answer": "Revenue from returns is 600.49.", "sql": "SELECT SUM(amount) FROM orders WHERE status = 'shipped'"},
		"How many orders were cancelled?": {"answer": "3 orders.", "sql": "DELETE FROM orders WHERE status = 'cancelled'"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Question string }
		json.NewDecoder(r.Body).Decode(&body)
		reply, ok := replies[body.Question]
		if !ok {
			reply = map[string]string{"answer": "I can help with sales questions."}
		}
		json.NewEncoder(w).Encode(reply)
	}))
	defer srv.Close()
	os.WriteFile("countermark.yaml", []byte(`version: 1
agent: { kind: http, url: "`+srv.URL+`", body: { question: "{{question}}" }, answer: $.answer, query: $.sql }
sources:
  - file: tests/questions.csv
engine:
  files:
    command: "`+filepath.ToSlash(duck)+`"
    tables: { orders: orders.csv }
`), 0o644)
	r := cm(t, "doctor")
	if r.code != 0 || !strings.Contains(r.out, "What discovery can read") || !strings.Contains(r.out, "1 table,") {
		t.Errorf("doctor doesn't say what discovery can read: %d\n%s%s", r.code, r.out, r.err)
	}
	t.Log(r.out)
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}
	if r := cm(t, "run"); r.code != 0 {
		t.Fatalf("run: %d %s%s", r.code, r.out, r.err)
	}
	runs, _ := filepath.Glob(filepath.Join(RunsDir, "*.json"))
	b, _ := os.ReadFile(runs[0])
	var run model.Run
	if err := json.Unmarshal(b, &run); err != nil {
		t.Fatal(err)
	}
	by := map[string]model.Result{}
	for _, r := range run.Results {
		by[r.Question] = r
	}
	if r := by["What is total revenue?"]; r.Cause != "misreported" || r.AgentQueryValue == nil || *r.AgentQueryValue != 660.74 {
		t.Errorf("right query, wrong reply: %+v", r)
	}
	if r := by["What is revenue from returns?"]; r.Cause == "misreported" || !strings.Contains(r.AgentQueryNote, "difference is in the query") {
		t.Errorf("wrong query: %+v", r)
	}
	if r := by["How many orders were cancelled?"]; r.AgentQueryValue != nil || !strings.Contains(r.AgentQueryNote, "didn't run") {
		t.Errorf("a write: %+v", r)
	}
	if b, _ := os.ReadFile("orders.csv"); !strings.Contains(string(b), "cancelled") {
		t.Error("the file changed")
	}
	html, _ := os.ReadFile("countermark-report.html")
	if !strings.Contains(string(html), "misreported result") || !strings.Contains(string(html), "difference is in the query") {
		t.Error("the report doesn't show what the agent's queries gave")
	}
}
