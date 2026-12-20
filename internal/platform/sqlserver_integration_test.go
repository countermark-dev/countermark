// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// TestSQLServerIntegration runs against a real SQL Server: the service
// container in ci.yml. It's skipped unless COUNTERMARK_TEST_SQLSERVER
// (host:port) and COUNTERMARK_TEST_SQLSERVER_PASSWORD (the sa password)
// are set.
func TestSQLServerIntegration(t *testing.T) {
	addr := os.Getenv("COUNTERMARK_TEST_SQLSERVER")
	if addr == "" || os.Getenv("COUNTERMARK_TEST_SQLSERVER_PASSWORD") == "" {
		t.Skip("COUNTERMARK_TEST_SQLSERVER isn't set")
	}
	pass := os.Getenv("COUNTERMARK_TEST_SQLSERVER_PASSWORD")
	ctx := context.Background()
	admin := func(db string) *sql.DB {
		u := &url.URL{Scheme: "sqlserver", User: url.UserPassword("sa", pass), Host: addr,
			RawQuery: url.Values{"database": {db}, "TrustServerCertificate": {"true"}}.Encode()}
		c, err := mssql.NewConnector(u.String())
		if err != nil {
			t.Fatal(err)
		}
		return sql.OpenDB(c)
	}
	// Set up the data with sa, outside Countermark.
	master := admin("master")
	defer master.Close()
	var err error
	for i := 0; i < 30; i++ { // the container may still be starting
		if err = master.PingContext(ctx); err == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"IF DB_ID('cmtest') IS NOT NULL DROP DATABASE cmtest",
		"CREATE DATABASE cmtest",
	} {
		if _, err := master.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	db := admin("cmtest")
	defer db.Close()
	setup := []string{
		"CREATE SCHEMA sales",
		"CREATE TABLE sales.orders (id int PRIMARY KEY, order_date date NOT NULL, region nvarchar(40), channel nvarchar(40), amount decimal(10,2))",
		"CREATE LOGIN cm_reader WITH PASSWORD = 'Read-0nly-Test!', CHECK_POLICY = OFF",
	}
	setup = append(setup, insertRows("sales.orders", func(d time.Time) string { return "'" + d.Format("2006-01-02") + "'" })...)
	setup = append(setup,
		"CREATE VIEW sales.v_orders AS SELECT id, order_date, region, channel, amount FROM sales.orders",
		"CREATE USER cm_reader FOR LOGIN cm_reader",
		"ALTER ROLE db_datareader ADD MEMBER cm_reader",
	)
	for _, s := range setup {
		if _, err := db.ExecContext(ctx, s); err != nil && !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("%.80s: %v", s, err)
		}
	}
	t.Setenv("CM_TEST_SQL_PASSWORD", "Read-0nly-Test!")
	base := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  sqlserver:
    server: ` + addr + `
    database: cmtest
    trust_server_certificate: true
    auth: { method: password, user: cm_reader, password: "${CM_TEST_SQL_PASSWORD}" }
`
	t.Run("measures", func(t *testing.T) { checkSQLSource(t, base+testMeasures("sales.orders", "COUNT(*)")) })
	t.Run("definitions", func(t *testing.T) { checkSQLDefinitions(t, base+definitionMeasures("sales.orders")) })
	t.Run("measures on a view", func(t *testing.T) { checkSQLSource(t, base+testMeasures("sales.v_orders", "COUNT_BIG(*)")) })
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
		t.Setenv("CM_TEST_SQL_PASSWORD", "wrong")
		c, err := openData(ctx, parseConfig(t, base), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		checks := c.Doctor(ctx)
		last := checks[len(checks)-1]
		if last.OK || last.Name != "Connected to SQL Server" || last.Code != "auth" {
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
		if _, err := c.Engine.Execute(ctx, "DELETE FROM sales.orders"); !errors.As(err, &re) {
			t.Fatalf("DELETE: %v", err)
		}
		// Even a write that got past the check is rolled back. sa runs it
		// here, straight through the runner, since the reader can't write.
		t.Setenv("CM_TEST_SA", pass)
		asSA := strings.Replace(strings.Replace(base, "user: cm_reader", "user: sa", 1), "${CM_TEST_SQL_PASSWORD}", "${CM_TEST_SA}", 1)
		conn, err := openData(ctx, parseConfig(t, asSA), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.Engine.(*sqlm.Engine).Run(ctx, "DELETE FROM sales.orders WHERE id <= 10"); err != nil {
			t.Fatalf("delete as sa: %v", err)
		}
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sales.orders").Scan(&n); err != nil || n != 1200 {
			t.Fatalf("rows: %d %v", n, err)
		}
	})
}
