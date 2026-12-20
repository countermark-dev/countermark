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
)

// TestDiscoverFilesIntegration runs discovery over two CSV files with the real duckdb
// command: it writes nothing without a terminal, --yes writes what it found
// with hand-written measures kept, --drop leaves proposals out, and
// gen --discover never touches countermark.yaml.
func TestDiscoverFilesIntegration(t *testing.T) {
	duck := os.Getenv("COUNTERMARK_TEST_DUCKDB")
	if duck == "" {
		p, err := exec.LookPath("duckdb")
		if err != nil {
			t.Skip("duckdb isn't on PATH and COUNTERMARK_TEST_DUCKDB isn't set")
		}
		duck = p
	}
	t.Chdir(t.TempDir())
	os.WriteFile("orders.csv", []byte("order_id,order_date,customer_id,status,amount\n"+
		"1,2025-01-03,10,shipped,120.50\n2,2025-01-09,11,shipped,80.00\n3,2025-02-02,10,returned,45.25\n"+
		"4,2025-02-14,12,shipped,300.00\n5,2025-03-01,11,cancelled,15.00\n6,2025-03-20,12,shipped,99.99\n"), 0o600)
	os.WriteFile("customers.csv", []byte("customer_id,region,segment\n10,North,Retail\n11,South,Business\n12,North,Retail\n"), 0o600)
	cfg := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  files:
    command: "` + filepath.ToSlash(duck) + `"
    tables: { orders: orders.csv, customers: customers.csv }
`
	os.WriteFile("countermark.yaml", []byte(cfg), 0o644)

	r := cm(t, "discover")
	if r.code != 0 || !strings.Contains(r.out+r.err, "countermark discover --yes") {
		t.Fatalf("discover with no terminal: %d\n%s%s", r.code, r.out, r.err)
	}
	if b, _ := os.ReadFile("countermark.yaml"); string(b) != cfg {
		t.Fatal("discover wrote countermark.yaml without a terminal or --yes")
	}

	r = cm(t, "discover", "--json")
	var d struct {
		Schema    string
		Proposals []struct{ Name, Grade string }
		Read      struct{ Tables int }
		Written   []string
	}
	if err := json.Unmarshal([]byte(r.out), &d); err != nil || d.Schema != DiscoverSchema {
		t.Fatalf("discover --json: %v\n%s%s", err, r.out, r.err)
	}
	if d.Read.Tables != 2 || len(d.Proposals) < 2 || len(d.Written) != 0 {
		t.Fatalf("discover --json found %+v", d)
	}
	for _, p := range d.Proposals {
		if p.Grade != "C" {
			t.Errorf("%s graded %s; files have no history, so only schema evidence", p.Name, p.Grade)
		}
	}

	r = cm(t, "discover", "--yes", "--drop", "1", "--json")
	if err := json.Unmarshal([]byte(r.out), &d); err != nil || len(d.Written) != len(d.Proposals)-1 {
		t.Fatalf("discover --yes --drop 1: %v %+v\n%s", err, d, r.err)
	}
	written, _ := os.ReadFile("countermark.yaml")
	for _, name := range d.Written {
		if !strings.Contains(string(written), "name: "+name) {
			t.Errorf("%s isn't in countermark.yaml:\n%s", name, written)
		}
	}
	if !strings.Contains(string(written), "Found by countermark discover") {
		t.Error("written measures carry no evidence comment")
	}

	// A second run proposes only what isn't already there.
	r = cm(t, "discover", "--yes", "--json")
	json.Unmarshal([]byte(r.out), &d)
	if len(d.Written) != 1 {
		t.Errorf("second discover --yes wrote %v, want only the dropped one", d.Written)
	}
	before, _ := os.ReadFile("countermark.yaml")
	if r := cm(t, "gen", "--discover"); r.code != 0 {
		t.Errorf("gen --discover: %d %s", r.code, r.err)
	}
	if after, _ := os.ReadFile("countermark.yaml"); string(after) != string(before) {
		t.Error("gen --discover changed countermark.yaml")
	}
	if r := cm(t, "discover", "--drop", "x"); r.code != ExitConfig {
		t.Errorf("--drop x: %d", r.code)
	}
}
