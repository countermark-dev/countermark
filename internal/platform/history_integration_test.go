// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"database/sql"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// The history integration tests run real queries on a real database as a
// person would, then let gen --from-history read the database's own
// history: pg_stat_statements on Postgres, Query Store on SQL Server.
// Every question it takes must be one those queries asked, and its right
// answer must match the rows.

type wantHistory struct {
	question string // part of the question
	queries  int64  // at least this many queries
}

// checkHistory opens the config, runs gen with history, and checks the
// questions from history and their answers.
func checkHistory(t *testing.T, yml string, want []wantHistory, leftOut []string, note string) {
	t.Helper()
	ctx := context.Background()
	c, err := openData(ctx, parseConfig(t, yml), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if c.Close != nil {
			_ = c.Close()
		}
	}()
	if c.History == nil {
		t.Fatal("no history on a database with measures")
	}
	if c.History.Note != note {
		t.Errorf("history note %q, want %q", c.History.Note, note)
	}
	out, err := gen.Generate(ctx, gen.Input{Sources: c.Sources, Engine: c.Engine, ComputedBy: c.ComputedBy,
		Options: model.GenOptions{Max: 60, Phrasings: 1, Seed: 7, Now: testNow}, Tolerance: score.DefaultTolerance, Now: testNow,
		History: &gen.HistoryInput{Source: c.History.Source, Measures: c.History.Measures, Max: 40}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failed) > 0 {
		t.Fatalf("%d answers failed, first: %v", len(out.Failed), out.Failed[0].Err)
	}
	h := out.History
	t.Logf("history: %d statements read, left out %v, unread %v", h.Statements, h.Dropped, h.Unread)
	rows := testOrders()
	var got []model.Test
	for _, tt := range out.Tests {
		if !tt.FromHistory() {
			continue
		}
		got = append(got, tt)
		t.Logf("from history: %s (%s)", tt.Question, tt.Notes)
		want := oracle(t, rows, *tt.Query)
		if tt.Query.Top != nil && sameTop(t, rows, *tt.Query, tt.Expected, want) {
			continue
		}
		if !sameAnswer(tt.Expected, want) {
			t.Errorf("%s: got %s, want %s", tt.Question, answerText(tt.Expected), answerText(want))
		}
	}
	for _, w := range want {
		found := false
		for _, tt := range got {
			if strings.Contains(tt.Question, w.question) && tt.HistoryQueries >= w.queries {
				found = true
			}
		}
		if !found {
			t.Errorf("no question from history like %q based on %d or more queries", w.question, w.queries)
		}
	}
	for _, why := range leftOut {
		if h.Dropped[why] == 0 {
			t.Errorf("nothing left out for %q: %v", why, h.Dropped)
		}
	}
	if h.Dropped[history.ReasonOwn] == 0 {
		t.Errorf("Countermark's own queries weren't in the history, or weren't left out: %v", h.Dropped)
	}
	// The history read from the database is the same read again.
	again, err := c.History.Source.Read(ctx)
	if err != nil || again.Statements == 0 {
		t.Errorf("reading history again: %v, %d statements", err, again.Statements)
	}
}

// askTimes runs a query n times, as a person would, outside Countermark.
func askTimes(t *testing.T, db *sql.DB, q string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		rows, err := db.QueryContext(context.Background(), q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		for rows.Next() {
		}
		_ = rows.Close()
	}
}

// TestHistoryIntegrationPostgres needs a Postgres server with
// pg_stat_statements loaded: COUNTERMARK_TEST_POSTGRES_HISTORY is its
// host:port, and COUNTERMARK_TEST_POSTGRES_PASSWORD the postgres user's
// password. CI starts one beside the plain service container.
func TestHistoryIntegrationPostgres(t *testing.T) {
	addr := os.Getenv("COUNTERMARK_TEST_POSTGRES_HISTORY")
	pass := os.Getenv("COUNTERMARK_TEST_POSTGRES_PASSWORD")
	if addr == "" || pass == "" {
		t.Skip("COUNTERMARK_TEST_POSTGRES_HISTORY isn't set")
	}
	ctx := context.Background()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	open := func(db string) *sql.DB {
		u := &url.URL{Scheme: "postgres", User: url.UserPassword("postgres", pass), Host: addr, Path: "/" + db, RawQuery: "sslmode=disable"}
		d, err := sql.Open("pgx", u.String())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	pg := open("postgres")
	defer pg.Close()
	waitFor(t, pg)
	for _, s := range []string{"DROP DATABASE IF EXISTS cmhist", "CREATE DATABASE cmhist"} {
		if _, err := pg.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	db := open("cmhist")
	defer db.Close()
	setup := []string{
		"CREATE EXTENSION IF NOT EXISTS pg_stat_statements",
		"CREATE SCHEMA sales",
		"CREATE TABLE sales.orders (id int PRIMARY KEY, order_date date NOT NULL, region text, channel text, amount numeric(10,2))",
	}
	setup = append(setup, insertRows("sales.orders", func(d time.Time) string { return "DATE '" + d.Format("2006-01-02") + "'" })...)
	setup = append(setup,
		"DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'cm_reader') THEN CREATE ROLE cm_reader LOGIN PASSWORD 'Read-0nly-Test!'; END IF; END $$",
		"GRANT USAGE ON SCHEMA sales TO cm_reader",
		"GRANT SELECT ON ALL TABLES IN SCHEMA sales TO cm_reader",
		"GRANT pg_read_all_stats TO cm_reader",
		"ANALYZE",
		"SELECT pg_stat_statements_reset()",
	)
	for _, s := range setup {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatalf("%.80s: %v", s, err)
		}
	}
	// What a team asks. pg_stat_statements keeps each query without its
	// values, so a filter value never reaches Countermark from Postgres:
	// it's left out as a value history didn't keep.
	askTimes(t, db, "SELECT region, SUM(amount) AS total FROM sales.orders GROUP BY region ORDER BY total DESC", 30)
	askTimes(t, db, "SELECT region, COUNT(*) FROM sales.orders GROUP BY region", 12)
	askTimes(t, db, "SELECT channel, SUM(amount) FROM sales.orders GROUP BY channel", 5)
	askTimes(t, db, "SELECT SUM(amount) FROM sales.orders WHERE region = 'EMEA'", 8)

	t.Setenv("CM_TEST_PG_PASSWORD", "Read-0nly-Test!")
	yml := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  postgres:
    host: ` + host + `
    port: ` + port + `
    database: cmhist
    sslmode: disable
    auth: { method: password, user: cm_reader, password: "${CM_TEST_PG_PASSWORD}" }
` + testMeasures("sales.orders", "COUNT(*)")
	checkHistory(t, yml, []wantHistory{
		{"top 3 regions by revenue", 30},
		{"top 3 regions by orders", 12},
	}, []string{history.ReasonParam, gen.ReasonFewValues}, history.PostgresNote)
}

// TestHistoryIntegrationSQLServer runs on the SQL Server service
// container, with Query Store on and capturing every query.
func TestHistoryIntegrationSQLServer(t *testing.T) {
	addr := os.Getenv("COUNTERMARK_TEST_SQLSERVER")
	pass := os.Getenv("COUNTERMARK_TEST_SQLSERVER_PASSWORD")
	if addr == "" || pass == "" {
		t.Skip("COUNTERMARK_TEST_SQLSERVER isn't set")
	}
	ctx := context.Background()
	open := func(db string) *sql.DB {
		u := &url.URL{Scheme: "sqlserver", User: url.UserPassword("sa", pass), Host: addr,
			RawQuery: url.Values{"database": {db}, "TrustServerCertificate": {"true"}}.Encode()}
		c, err := mssql.NewConnector(u.String())
		if err != nil {
			t.Fatal(err)
		}
		return sql.OpenDB(c)
	}
	master := open("master")
	defer master.Close()
	waitFor(t, master)
	for _, s := range []string{
		"IF DB_ID('cmhist') IS NOT NULL DROP DATABASE cmhist",
		"CREATE DATABASE cmhist",
		"ALTER DATABASE cmhist SET QUERY_STORE = ON",
		"ALTER DATABASE cmhist SET QUERY_STORE (OPERATION_MODE = READ_WRITE, QUERY_CAPTURE_MODE = ALL)",
	} {
		if _, err := master.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if _, err := master.ExecContext(ctx, "CREATE LOGIN cm_hist WITH PASSWORD = 'Read-0nly-Test!', CHECK_POLICY = OFF"); err != nil &&
		!strings.Contains(err.Error(), "already exists") {
		t.Fatal(err)
	}
	db := open("cmhist")
	defer db.Close()
	setup := []string{
		"CREATE SCHEMA sales",
		"CREATE TABLE sales.orders (id int PRIMARY KEY, order_date date NOT NULL, region nvarchar(40), channel nvarchar(40), amount decimal(10,2))",
	}
	setup = append(setup, insertRows("sales.orders", func(d time.Time) string { return "'" + d.Format("2006-01-02") + "'" })...)
	setup = append(setup,
		"CREATE USER cm_hist FOR LOGIN cm_hist",
		"ALTER ROLE db_datareader ADD MEMBER cm_hist",
		"GRANT VIEW DATABASE STATE TO cm_hist",
	)
	for _, s := range setup {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatalf("%.80s: %v", s, err)
		}
	}
	// Query Store keeps each query's text with its values.
	askTimes(t, db, "SELECT region, SUM(amount) AS total FROM sales.orders WHERE order_date >= '2025-01-01' AND order_date < '2026-01-01' GROUP BY region ORDER BY total DESC", 30)
	askTimes(t, db, "SELECT channel, SUM(amount) FROM sales.orders WHERE channel = 'Web' GROUP BY channel", 12)
	askTimes(t, db, "SELECT region, COUNT(*) FROM sales.orders GROUP BY region", 6)
	askTimes(t, db, "SELECT channel, SUM(amount) FROM sales.orders WHERE channel = 'Telex' GROUP BY channel", 4)
	if _, err := db.ExecContext(ctx, "EXEC sys.sp_query_store_flush_db"); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CM_TEST_SQL_PASSWORD", "Read-0nly-Test!")
	yml := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  sqlserver:
    server: ` + addr + `
    database: cmhist
    trust_server_certificate: true
    auth: { method: password, user: cm_hist, password: "${CM_TEST_SQL_PASSWORD}" }
` + testMeasures("sales.orders", "COUNT(*)")
	checkHistory(t, yml, []wantHistory{
		{"top 3 regions by revenue in calendar year 2025", 30},
		{"for the Web channel", 12},
		{"top 3 regions by orders", 6},
	}, []string{gen.ReasonNotInData}, "")
}
