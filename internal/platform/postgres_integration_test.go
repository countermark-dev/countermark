// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// TestPostgresIntegration needs a Postgres server: COUNTERMARK_TEST_POSTGRES
// is host:port, and COUNTERMARK_TEST_POSTGRES_PASSWORD the postgres user's
// password. CI runs it with a service container.
func TestPostgresIntegration(t *testing.T) {
	addr := os.Getenv("COUNTERMARK_TEST_POSTGRES")
	pass := os.Getenv("COUNTERMARK_TEST_POSTGRES_PASSWORD")
	if addr == "" || pass == "" {
		t.Skip("COUNTERMARK_TEST_POSTGRES isn't set")
	}
	ctx := context.Background()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	admin := func(db string) *sql.DB {
		u := &url.URL{Scheme: "postgres", User: url.UserPassword("postgres", pass), Host: addr, Path: "/" + db, RawQuery: "sslmode=disable"}
		d, err := sql.Open("pgx", u.String())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	pg := admin("postgres")
	defer pg.Close()
	for i := 0; i < 30; i++ { // the container may still be starting
		if err = pg.PingContext(ctx); err == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"DROP DATABASE IF EXISTS cmtest", "CREATE DATABASE cmtest"} {
		if _, err := pg.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	db := admin("cmtest")
	defer db.Close()
	setup := []string{
		"CREATE SCHEMA sales",
		"CREATE TABLE sales.orders (id int PRIMARY KEY, order_date date NOT NULL, region text, channel text, amount numeric(10,2))",
	}
	setup = append(setup, insertRows("sales.orders", func(d time.Time) string { return "DATE '" + d.Format("2006-01-02") + "'" })...)
	setup = append(setup,
		"CREATE VIEW sales.v_orders AS SELECT id, order_date, region, channel, amount FROM sales.orders",
		"DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'cm_reader') THEN CREATE ROLE cm_reader LOGIN PASSWORD 'Read-0nly-Test!'; END IF; END $$",
		"GRANT USAGE ON SCHEMA sales TO cm_reader",
		"GRANT SELECT ON ALL TABLES IN SCHEMA sales TO cm_reader",
	)
	for _, s := range setup {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatalf("%.80s: %v", s, err)
		}
	}
	t.Setenv("CM_TEST_PG_PASSWORD", "Read-0nly-Test!")
	base := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  postgres:
    host: ` + host + `
    port: ` + port + `
    database: cmtest
    sslmode: disable
    auth: { method: password, user: cm_reader, password: "${CM_TEST_PG_PASSWORD}" }
`
	t.Run("measures", func(t *testing.T) { checkSQLSource(t, base+testMeasures("sales.orders", "COUNT(*)")) })
	t.Run("definitions", func(t *testing.T) { checkSQLDefinitions(t, base+definitionMeasures("sales.orders")) })
	t.Run("measures on a view", func(t *testing.T) { checkSQLSource(t, base+testMeasures("sales.v_orders", "COUNT(*)")) })
	t.Run("table mode", func(t *testing.T) { checkSQLTables(t, base) })

	t.Run("doctor names a missing column", func(t *testing.T) {
		c, err := openData(ctx, parseConfig(t, base+strings.Replace(testMeasures("sales.orders", "COUNT(*)"), "[region, channel]", "[region, country]", 1)), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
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

	t.Run("doctor names a wrong password", func(t *testing.T) {
		t.Setenv("CM_TEST_PG_PASSWORD", "wrong")
		c, err := openData(ctx, parseConfig(t, base), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		checks := c.Doctor(ctx)
		last := checks[len(checks)-1]
		if last.OK || last.Name != "Connected to Postgres" || last.Code != "auth" {
			t.Fatalf("checks: %+v", checks)
		}
	})

	t.Run("read only", func(t *testing.T) {
		c, err := openData(ctx, parseConfig(t, base+testMeasures("sales.orders", "COUNT(*)")), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var re *readonly.Error
		for _, q := range []string{"DELETE FROM sales.orders", "SELECT pg_read_file('/etc/passwd')", "SELECT set_config('x', 'y', false)"} {
			if _, err := c.Engine.Execute(ctx, q); !errors.As(err, &re) {
				t.Fatalf("%s: %v", q, err)
			}
		}
		// Even as the postgres user, past the check, the transaction is
		// read-only, so a write fails, and it's rolled back anyway.
		t.Setenv("CM_TEST_PG_ADMIN", pass)
		asAdmin := strings.Replace(strings.Replace(base, "user: cm_reader", "user: postgres", 1), "${CM_TEST_PG_PASSWORD}", "${CM_TEST_PG_ADMIN}", 1)
		conn, err := openData(ctx, parseConfig(t, asAdmin), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, err = conn.Engine.(*sqlm.Engine).Run(ctx, "DELETE FROM sales.orders WHERE id <= 10 RETURNING id")
		if err == nil || !strings.Contains(err.Error(), "read-only transaction") {
			t.Fatalf("delete as postgres: %v", err)
		}
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sales.orders").Scan(&n); err != nil || n != 1200 {
			t.Fatalf("rows: %d %v", n, err)
		}
	})
}
