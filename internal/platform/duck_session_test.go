// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
)

func duckCommand(t *testing.T) string {
	t.Helper()
	duck := os.Getenv("COUNTERMARK_TEST_DUCKDB")
	if duck == "" {
		p, err := exec.LookPath("duckdb")
		if err != nil {
			t.Skip("duckdb isn't on PATH and COUNTERMARK_TEST_DUCKDB isn't set")
		}
		duck = p
	}
	return duck
}

// TestDuckSessionIntegration: one duckdb answers many queries, a failed
// query gives its error and leaves the session working, an empty result is
// empty, and the folder lock applies to every query.
func TestDuckSessionIntegration(t *testing.T) {
	duck := duckCommand(t)
	dir := t.TempDir()
	csv := filepath.ToSlash(filepath.Join(dir, "orders.csv"))
	os.WriteFile(csv, []byte("id,region,amount\n1,North,10.5\n2,South,20\n3,North,5\n"), 0o600)
	other := filepath.ToSlash(filepath.Join(t.TempDir(), "secret.csv"))
	os.WriteFile(other, []byte("a\n1\n"), 0o600)
	d := &duckDB{command: duck, tables: []fileTable{{Name: "orders", Path: csv, Abs: csv, Format: "csv"}}}
	ctx := context.Background()
	done, err := d.openSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	read := d.tables[0].read()
	for i := 0; i < 3; i++ {
		r, err := d.run(ctx, "SELECT SUM(amount) AS v FROM "+read+" WHERE region = 'North'")
		if err != nil || len(r.Rows) != 1 || *r.Rows[0][0].Num != 15.5 {
			t.Fatalf("query %d: %v %+v", i, err, r)
		}
	}
	if _, err := d.run(ctx, "SELECT nope FROM "+read); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("a failed query: %v", err)
	}
	if r, err := d.run(ctx, "SELECT COUNT(*) AS v FROM "+read); err != nil || *r.Rows[0][0].Num != 3 {
		t.Errorf("after a failed query: %v %+v", err, r)
	}
	if r, err := d.run(ctx, "SELECT region AS k FROM "+read+" WHERE amount > 100"); err != nil || len(r.Rows) != 0 || len(r.Columns) != 1 {
		t.Errorf("an empty result: %v %+v", err, r)
	}
	if _, err := d.session().run(ctx, "SELECT * FROM read_csv('"+other+"')"); err == nil {
		t.Error("the session read a file outside the folders listed")
	}
	if desc, err := d.describe(ctx, "SELECT * FROM "+read); err != nil || len(desc) != 3 {
		t.Errorf("describe: %v %v", err, desc)
	}
	// An agent's query names the table, so it gets its own duckdb.
	if r, err := d.run(ctx, "SELECT COUNT(*) AS v FROM orders"); err != nil || *r.Rows[0][0].Num != 3 {
		t.Errorf("agent query during a session: %v %+v", err, r)
	}
	done()
	if d.session() != nil {
		t.Error("the session is still open")
	}
	if r, err := d.run(ctx, "SELECT COUNT(*) AS v FROM "+read); err != nil || *r.Rows[0][0].Num != 3 {
		t.Errorf("after the session: %v %+v", err, r)
	}
}

// TestFilesDiscoveryBudgetIntegration is the budget for discovery on files:
// 50 CSV files of 5,000 rows each are read and proposed in under 30
// seconds, with the same result as one duckdb per query.
func TestFilesDiscoveryBudgetIntegration(t *testing.T) {
	duck := duckCommand(t)
	dir := t.TempDir()
	var tables []string
	for i := 0; i < 50; i++ {
		var b strings.Builder
		b.WriteString("id,order_date,status,region,amount,qty\n")
		for g := 1; g <= 5000; g++ {
			fmt.Fprintf(&b, "%d,2024-%02d-%02d,%s,%s,%.2f,%d\n", g, 1+g%12, 1+g%28, []string{"shipped", "returned", "open"}[g%3],
				[]string{"North", "South", "East", "West"}[g%4], float64(g%97)*1.5, 1+g%5)
		}
		name := fmt.Sprintf("t%02d", i)
		os.WriteFile(filepath.Join(dir, name+".csv"), []byte(b.String()), 0o600)
		tables = append(tables, name+": "+name+".csv")
	}
	t.Chdir(dir)
	path := filepath.Join(dir, "countermark.yaml")
	os.WriteFile(path, []byte(`version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  files:
    command: "`+filepath.ToSlash(duck)+`"
    tables: { `+strings.Join(tables, ", ")+` }
`), 0o644)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	d := conn.Discovery
	discoverAll := func() (string, time.Duration) {
		start := time.Now()
		res, _, err := discoverForTest(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return res, time.Since(start)
	}
	done, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	withSession, took := discoverAll()
	done()
	t.Logf("discovery on 50 files with one duckdb: %v", took.Round(time.Millisecond))
	if took > 30*time.Second {
		t.Errorf("discovery on 50 files took %v; the budget is 30 seconds", took)
	}
	if testing.Short() {
		return
	}
	without, took2 := discoverAll()
	t.Logf("and with one duckdb per query: %v", took2.Round(time.Millisecond))
	if without != withSession {
		t.Error("one duckdb for every query gives a different result")
	}
}

// discoverForTest reads the catalog and proposes, as countermark discover
// does, and returns the result as JSON and the probe queries sent.
func discoverForTest(ctx context.Context, d *Discovery) (string, int, error) {
	cat, err := d.Read(ctx, d.Run)
	if err != nil {
		return "", 0, err
	}
	pr := &dbread.Prober{D: d.D, Run: d.Run}
	res, err := discover.Propose(ctx, cat, pr, discover.Options{Quote: d.D.Ident})
	if err != nil {
		return "", 0, err
	}
	b, err := json.Marshal(res)
	return string(b), pr.Queries, err
}
