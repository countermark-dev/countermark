// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/bigquery"
	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
)

type staticToken string

func (s staticToken) Token(context.Context) (string, error) { return string(s), nil }

// TestBigQueryIntegration needs a BigQuery emulator:
// COUNTERMARK_TEST_BIGQUERY is its URL, with a project named test and a
// dataset named sales. CI runs ghcr.io/goccy/bigquery-emulator.
func TestBigQueryIntegration(t *testing.T) {
	endpoint := os.Getenv("COUNTERMARK_TEST_BIGQUERY")
	if endpoint == "" {
		t.Skip("COUNTERMARK_TEST_BIGQUERY isn't set")
	}
	// Set up the data straight through the emulator's API, outside
	// Countermark, which only sends SELECTs.
	run := func(q string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"query": q, "useLegacySql": false})
		var res *http.Response
		var err error
		for i := 0; i < 30; i++ { // the emulator may still be starting
			res, err = http.Post(endpoint+"/bigquery/v2/projects/test/queries", "application/json", bytes.NewReader(b))
			if err == nil {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%.80s: %d %s", q, res.StatusCode, body)
		}
	}
	run("DROP TABLE IF EXISTS sales.orders")
	run("CREATE TABLE sales.orders (id INT64, order_date DATE, region STRING, channel STRING, amount NUMERIC)")
	for _, s := range insertRows("sales.orders", func(d time.Time) string { return "DATE '" + d.Format("2006-01-02") + "'" }) {
		run(s)
	}

	BigQueryEnv.Endpoint, BigQueryEnv.Tokens = endpoint, staticToken("test")
	t.Cleanup(func() { BigQueryEnv.Endpoint, BigQueryEnv.Tokens = "", nil })
	base := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  bigquery:
    project: test
    dataset: sales
`
	t.Run("measures", func(t *testing.T) { checkSQLSource(t, base+testMeasures("sales.orders", "COUNT(*)")) })
	t.Run("definitions", func(t *testing.T) { checkSQLDefinitions(t, base+definitionMeasures("sales.orders")) })
	// The emulator has no INFORMATION_SCHEMA, so table mode is checked
	// against real BigQuery in the live test instead.

	t.Run("doctor names a missing column", func(t *testing.T) {
		c, err := openData(context.Background(), parseConfig(t, base+strings.Replace(testMeasures("sales.orders", "COUNT(*)"), "[region, channel]", "[region, country]", 1)), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		var bad *Check
		checks := c.Doctor(context.Background())
		for i := range checks {
			if !checks[i].OK {
				bad = &checks[i]
				break
			}
		}
		if bad == nil || bad.Name != "Measure revenue" || bad.Code != "config" {
			t.Fatalf("checks: %+v", checks)
		}
	})

	// Discovery's counts, each through the dry run and the byte limit. The
	// emulator has no INFORMATION_SCHEMA, so the catalog is written here;
	// the live test reads it from BigQuery.
	t.Run("discovery prober", func(t *testing.T) {
		c := &bigquery.Client{Endpoint: endpoint, Project: "test", Tokens: staticToken("test"), MaxBytes: 1 << 30}
		cat := &discover.Catalog{Tables: []discover.Table{{Name: "sales.orders", Rows: 1200, PK: []string{"id"}, Columns: []discover.Column{
			{Name: "id", Type: "INT64", Kind: discover.KindNumber}, {Name: "order_date", Type: "DATE", Kind: discover.KindDate},
			{Name: "region", Type: "STRING", Kind: discover.KindText}, {Name: "channel", Type: "STRING", Kind: discover.KindText},
			{Name: "amount", Type: "NUMERIC", Kind: discover.KindNumber}}}},
			Defs: []discover.Def{{Kind: "history", SQL: "SELECT SUM(amount) AS revenue FROM sales.orders WHERE channel = 'Web'", Runs: 4},
				{Kind: "history", SQL: "SELECT region, SUM(amount) AS revenue FROM sales.orders WHERE channel = 'Web' GROUP BY region", Runs: 2}}}
		pr := &dbread.Prober{D: dbread.Of(sqlm.BigQuery), Run: c.Query}
		res, err := discover.Propose(context.Background(), cat, pr, discover.Options{Quote: sqlm.BigQuery.Ident})
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, p := range res.Proposals {
			t.Logf("%s", discover.Sentence(p))
			if p.Expr == "SUM(amount)" && p.Filter == "channel = 'Web'" && p.Grade == "B" && len(p.Dims) == 2 {
				found = true
			}
		}
		if !found || pr.Queries == 0 {
			t.Fatalf("no revenue for the Web channel with region and channel as dimensions, after %d queries: %+v", pr.Queries, res.Proposals)
		}
	})

	t.Run("read only", func(t *testing.T) {
		c := &bigquery.Client{Endpoint: endpoint, Project: "test", Tokens: staticToken("test")}
		for _, q := range []string{"DELETE FROM sales.orders WHERE true", "INSERT INTO sales.orders (id) VALUES (0)"} {
			if _, err := c.Query(context.Background(), q); err == nil {
				t.Fatalf("%s ran", q)
			}
		}
		r, err := c.Query(context.Background(), "SELECT COUNT(*) AS n FROM sales.orders")
		if err != nil || len(r.Rows) != 1 || r.Rows[0][0].Num == nil || *r.Rows[0][0].Num != 1200 {
			t.Fatalf("rows: %+v %v", r, err)
		}
		fmt.Println("rows still 1200")
	})
}
