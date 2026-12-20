// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/readonly"
)

func TestReadFileTables(t *testing.T) {
	ts, err := readFileTables(map[string]any{
		"orders":  "data/orders.parquet",
		"plan":    map[string]any{"path": "plan.xlsx", "sheet": "Targets"},
		"history": "logs/*.csv",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 3 || ts[0].Name != "history" || ts[1].Name != "orders" || ts[2].Name != "plan" {
		t.Fatalf("tables: %+v", ts)
	}
	if ts[0].Format != "csv" || ts[1].Format != "parquet" || ts[2].Format != "excel" || ts[2].Sheet != "Targets" {
		t.Fatalf("formats: %+v", ts)
	}
	if !strings.HasPrefix(ts[1].read(), "read_parquet('") || !strings.Contains(ts[2].read(), "sheet = 'Targets'") {
		t.Fatalf("read: %s %s", ts[1].read(), ts[2].read())
	}
	if strings.Contains(ts[1].Abs, `\`) || !filepath.IsAbs(filepath.FromSlash(ts[1].Abs)) {
		t.Fatalf("abs: %s", ts[1].Abs)
	}
}

func TestReadFileTablesRefusesBadSettings(t *testing.T) {
	for _, raw := range []any{
		nil,
		map[string]any{},
		map[string]any{"bad name": "a.csv"},
		map[string]any{"orders": "orders.json"},
		map[string]any{"orders": ""},
		map[string]any{"orders": map[string]any{"path": "a.csv", "sheet": "S"}},
		map[string]any{"orders": map[string]any{"file": "a.csv"}},
		map[string]any{"orders": 3},
	} {
		var ce *config.Error
		if _, err := readFileTables(raw); !errors.As(err, &ce) {
			t.Errorf("%v: %v", raw, err)
		}
	}
}

func TestFolderOf(t *testing.T) {
	for in, want := range map[string]string{
		"C:/data/orders.csv":      "C:/data/",
		"/srv/data/2026/*.csv":    "/srv/data/2026/",
		"/srv/data/*/orders.csv":  "/srv/data/",
		"/srv/data/orders[12].pq": "/srv/data/",
	} {
		if got := folderOf(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestDuckSetupLocksFolders(t *testing.T) {
	d := &duckDB{tables: []fileTable{{Abs: "/a/x.csv"}, {Abs: "/a/y.csv"}, {Abs: "/b/it's/z.xlsx", Format: "excel"}}, excel: true}
	s := d.setup("")
	for _, want := range []string{"LOAD excel;", "SET allowed_directories = ['/a/', '/b/it''s/'];",
		"SET enable_external_access = false;", "SET lock_configuration = true;"} {
		if !strings.Contains(s, want) {
			t.Errorf("setup has no %q:\n%s", want, s)
		}
	}
	if strings.Index(s, "lock_configuration") < strings.Index(s, "enable_external_access") {
		t.Error("the lock must come last")
	}

	// An agent's query names the tables, so they're named after the lock;
	// Countermark's own queries read the files and get no names.
	d = &duckDB{tables: []fileTable{{Name: "orders", Path: "orders.csv", Abs: "/a/orders.csv", Format: "csv"}}}
	agent := d.setup("SELECT SUM(amount) FROM orders")
	if !strings.Contains(agent, `CREATE TEMP VIEW "orders" AS SELECT * FROM `+d.tables[0].read()) ||
		strings.Index(agent, "CREATE TEMP VIEW") < strings.Index(agent, "lock_configuration") {
		t.Errorf("agent query setup:\n%s", agent)
	}
	if own := d.setup("SELECT SUM(amount) FROM " + d.tables[0].read()); strings.Contains(own, "CREATE") {
		t.Errorf("Countermark's own query got views:\n%s", own)
	}
}

func TestParseDuckJSON(t *testing.T) {
	out := []byte(`[{"column_name":"k","column_type":"VARCHAR"},
{"column_name":"v","column_type":"DECIMAL(38,2)"},
{"column_name":"n","column_type":"HUGEINT"}]
[{"k":"02134","v":"30.50","n":"7"},
{"k":null,"v":null,"n":2}]
`)
	r, err := parseDuckJSON(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Columns, ",") != "k,v,n" || len(r.Rows) != 2 {
		t.Fatalf("%+v", r)
	}
	row := r.Rows[0]
	if row[0].Text != "02134" || row[0].Num != nil || *row[1].Num != 30.5 || *row[2].Num != 7 {
		t.Fatalf("row: %+v", row)
	}
	if r.Rows[1][0].Text != "" || r.Rows[1][1].Num != nil || *r.Rows[1][2].Num != 2 {
		t.Fatalf("row 2: %+v", r.Rows[1])
	}
	empty, err := parseDuckJSON([]byte(`[{"column_name":"v","column_type":"BIGINT"}]` + "\n[]\n"))
	if err != nil || len(empty.Rows) != 0 || len(empty.Columns) != 1 {
		t.Fatalf("empty: %+v %v", empty, err)
	}
	if _, err := parseDuckJSON([]byte("Error: nope")); err == nil {
		t.Fatal("no error for text")
	}
}

func TestExplainFiles(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want Check
	}{
		{&duckNotFound{command: "duckdb"}, filesNoDuckDB},
		{&duckError{msg: `IO Error: Extension "excel.duckdb_extension" not found. Install it first using "INSTALL excel".`}, filesNoExcel},
		{&duckError{msg: `Catalog Error: unrecognized configuration parameter "allowed_directories"`}, filesOldDuckDB},
		{&duckError{msg: `Permission Error: Cannot access file "/etc/passwd" - file system operations are disabled by configuration`}, filesDenied},
	} {
		c := Check{}
		explainFiles(&c, tc.err)
		if c.Fix != tc.want.Fix || c.Code != tc.want.Code {
			t.Errorf("%v: %+v", tc.err, c)
		}
	}
}

func TestOpenFilesNeedsListedTables(t *testing.T) {
	yml := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  files:
    tables: { orders: orders.csv }
    measures:
      - { name: revenue, expr: SUM(amount), table: sales, date_column: order_date }
`
	_, err := openData(context.Background(), parseConfig(t, yml), "an HTTP agent")
	var ce *config.Error
	if !errors.As(err, &ce) || !strings.Contains(ce.What, "sales") || !strings.Contains(ce.Fix, "orders") {
		t.Fatalf("err: %v", err)
	}
}

func TestFilesQueriesUseTheFiles(t *testing.T) {
	var scripts []string
	old := FilesRunner
	FilesRunner = func(_ context.Context, _, script string) ([]byte, error) {
		scripts = append(scripts, script)
		return []byte(`[{"column_name":"v","column_type":"DOUBLE"}]` + "\n" + `[{"v":1.5}]`), nil
	}
	defer func() { FilesRunner = old }()
	yml := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  files:
    tables: { orders: data/orders.parquet }
` + testMeasures("orders", "COUNT(*)")
	c, err := openData(context.Background(), parseConfig(t, yml), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	e := c.Engine.(*sqlm.Engine)
	if _, err := e.Execute(context.Background(), "SELECT SUM(amount) AS v FROM "+e.D.Table("orders")); err != nil {
		t.Fatal(err)
	}
	s := scripts[len(scripts)-1]
	if !strings.Contains(s, "read_parquet('data/orders.parquet')") || !strings.Contains(s, "DESCRIBE SELECT") {
		t.Fatalf("script:\n%s", s)
	}
	var re *readonly.Error
	n := len(scripts)
	for _, q := range []string{"COPY (SELECT 1) TO 'x.csv'", "ATTACH 'x.db'", "SET enable_external_access = true", "INSTALL httpfs", "SELECT 1; DROP TABLE x"} {
		if _, err := e.Execute(context.Background(), q); !errors.As(err, &re) {
			t.Errorf("%s: %v", q, err)
		}
	}
	if len(scripts) != n {
		t.Error("a refused query reached duckdb")
	}
}

// TestFilesIntegration runs the real duckdb command over CSV, Parquet and
// Excel copies of the shared test data. It needs duckdb on PATH, or
// COUNTERMARK_TEST_DUCKDB set to it.
func TestFilesIntegration(t *testing.T) {
	duck := os.Getenv("COUNTERMARK_TEST_DUCKDB")
	if duck == "" {
		p, err := exec.LookPath("duckdb")
		if err != nil {
			t.Skip("duckdb isn't on PATH and COUNTERMARK_TEST_DUCKDB isn't set")
		}
		duck = p
	}
	ctx := context.Background()
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("id,order_date,region,channel,amount\n")
	for _, r := range testOrders() {
		fmt.Fprintf(&b, "%d,%s,%s,%s,%.2f\n", r.ID, r.Date.Format("2006-01-02"), r.Region, r.Channel, r.Amount)
	}
	csvPath := filepath.Join(dir, "orders.csv")
	if err := os.WriteFile(csvPath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("not for Countermark"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	outside := filepath.ToSlash(filepath.Join(other, "outside.csv"))
	if err := os.WriteFile(outside, []byte("a\n1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	slash := func(p string) string { return sqlQuote(filepath.ToSlash(p)) }
	if _, err := runDuckDB(ctx, duck, "COPY (SELECT * FROM read_csv("+slash(csvPath)+")) TO "+slash(filepath.Join(dir, "orders.parquet"))+" (FORMAT parquet);\n"); err != nil {
		t.Fatal(err)
	}
	_, excelErr := runDuckDB(ctx, duck, "INSTALL excel; LOAD excel;\nCOPY (SELECT * FROM read_csv("+slash(csvPath)+")) TO "+slash(filepath.Join(dir, "orders.xlsx"))+" (FORMAT xlsx, HEADER true, SHEET 'Orders');\n")

	t.Chdir(dir)
	base := func(tables string) string {
		return `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  files:
    command: "` + filepath.ToSlash(duck) + `"
    tables: ` + tables + `
`
	}
	t.Run("csv", func(t *testing.T) {
		checkSQLSource(t, base("{ orders: orders.csv }")+testMeasures("orders", "COUNT(*)"))
		checkSQLDefinitions(t, base("{ orders: orders.csv }")+definitionMeasures("orders"))
	})
	t.Run("parquet", func(t *testing.T) {
		checkSQLSource(t, base("{ orders: orders.parquet }")+testMeasures("orders", "COUNT(*)"))
	})
	t.Run("excel", func(t *testing.T) {
		if excelErr != nil {
			t.Skipf("no excel extension: %v", excelErr)
		}
		checkSQLSource(t, base("{ orders: { path: orders.xlsx, sheet: Orders } }")+testMeasures("orders", "COUNT(*)"))
	})
	t.Run("table mode", func(t *testing.T) { checkSQLTables(t, base("{ orders: orders.csv }")) })

	t.Run("doctor names a missing file", func(t *testing.T) {
		c, err := openData(ctx, parseConfig(t, base("{ orders: nope.csv }")+testMeasures("orders", "COUNT(*)")), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		checks := c.Doctor(ctx)
		last := checks[len(checks)-1]
		if last.OK || last.Name != "Table orders" || !strings.Contains(last.Detail, "not found") {
			t.Fatalf("checks: %+v", checks)
		}
		if c, err := openData(ctx, parseConfig(t, base("{ orders: orders.csv }")), "an HTTP agent"); err != nil {
			t.Fatal(err)
		} else if ch := c.Doctor(ctx); ch[2].Detail != "orders.csv, 1,200 rows" {
			t.Fatalf("checks: %+v", checks)
		}
	})

	t.Run("doctor names a missing column", func(t *testing.T) {
		yml := base("{ orders: orders.csv }") + strings.Replace(testMeasures("orders", "COUNT(*)"), "[region, channel]", "[region, country]", 1)
		c, err := openData(ctx, parseConfig(t, yml), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		var bad *Check
		checks := c.Doctor(ctx)
		for i := range checks {
			if !checks[i].OK {
				bad = &checks[i]
				break
			}
		}
		if bad == nil || bad.Name != "Measure revenue" || bad.Code != "config" || !strings.Contains(bad.Detail, "country") {
			t.Fatalf("checks: %+v", checks)
		}
	})

	t.Run("doctor names a missing duckdb", func(t *testing.T) {
		yml := strings.Replace(base("{ orders: orders.csv }"), filepath.ToSlash(duck), filepath.ToSlash(filepath.Join(dir, "no-duckdb")), 1)
		c, err := openData(ctx, parseConfig(t, yml), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		checks := c.Doctor(ctx)
		last := checks[len(checks)-1]
		if last.OK || last.Name != "DuckDB command line" || last.Fix != filesNoDuckDB.Fix {
			t.Fatalf("checks: %+v", checks)
		}
	})

	t.Run("read only", func(t *testing.T) {
		c, err := openData(ctx, parseConfig(t, base("{ orders: orders.csv }")+testMeasures("orders", "COUNT(*)")), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		e := c.Engine.(*sqlm.Engine)
		var re *readonly.Error
		if _, err := e.Execute(ctx, "COPY (SELECT 1) TO 'written.csv'"); !errors.As(err, &re) {
			t.Fatalf("COPY: %v", err)
		}
		// Past the check, DuckDB still can't read outside the folders of
		// the files listed, or change the lock.
		if _, err := e.Run(ctx, "SELECT * FROM read_csv("+sqlQuote(outside)+")"); err == nil || !strings.Contains(err.Error(), "disabled by configuration") {
			t.Fatalf("read outside: %v", err)
		}
		if _, err := e.Run(ctx, "SET enable_external_access = true"); err == nil {
			t.Fatal("the lock was changed")
		}
		if _, err := os.Stat(filepath.Join(dir, "written.csv")); err == nil {
			t.Fatal("a file was written")
		}
	})
}
