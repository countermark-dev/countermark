// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package bigquery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/countermark-dev/countermark/internal/readonly"
)

type fixedToken string

func (f fixedToken) Token(context.Context) (string, error) { return string(f), nil }

// fake answers like BigQuery: a dry run says statementType, a query finishes
// on the first poll and has two pages.
type fake struct {
	mu        sync.Mutex
	stmtType  string
	requests  []string
	bodies    []map[string]any
	errStatus int
	errBody   string
}

func (f *fake) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("no token on %s", r.URL.Path)
		}
		f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		var body map[string]any
		if r.Body != nil {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
		}
		f.bodies = append(f.bodies, body)
		w.Header().Set("Content-Type", "application/json")
		if f.errStatus != 0 {
			w.WriteHeader(f.errStatus)
			_, _ = io.WriteString(w, f.errBody)
			return
		}
		schema := `"schema":{"fields":[{"name":"k","type":"STRING"},{"name":"v","type":"NUMERIC"}]}`
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs"):
			_, _ = io.WriteString(w, `{"statistics":{"query":{"statementType":"`+f.stmtType+`"}}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/queries"):
			_, _ = io.WriteString(w, `{"jobComplete":false,"jobReference":{"jobId":"j1","location":"US"}}`)
		case r.Method == http.MethodGet && r.URL.Query().Get("pageToken") == "":
			_, _ = io.WriteString(w, `{"jobComplete":true,"jobReference":{"jobId":"j1","location":"US"},`+schema+
				`,"rows":[{"f":[{"v":"EMEA"},{"v":"10.50"}]}],"pageToken":"p2"}`)
		default:
			_, _ = io.WriteString(w, `{"jobComplete":true,"jobReference":{"jobId":"j1","location":"US"},"rows":[{"f":[{"v":"02134"},{"v":null}]}]}`)
		}
	})
}

func newClient(t *testing.T, f *fake) *Client {
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	return &Client{Endpoint: srv.URL, Project: "p", Dataset: "sales", MaxBytes: 1000, Tokens: fixedToken("tok")}
}

func TestQueryRunsAfterADryRun(t *testing.T) {
	f := &fake{stmtType: "SELECT"}
	c := newClient(t, f)
	r, err := c.Query(context.Background(), "SELECT region AS k, SUM(amount) AS v FROM sales.orders GROUP BY k")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Columns, ",") != "k,v" || len(r.Rows) != 2 {
		t.Fatalf("result: %+v", r)
	}
	if r.Rows[0][0].Text != "EMEA" || *r.Rows[0][1].Num != 10.5 || r.Rows[1][0].Text != "02134" || r.Rows[1][1].Num != nil {
		t.Fatalf("rows: %+v", r.Rows)
	}
	want := []string{"POST /bigquery/v2/projects/p/jobs?", "POST /bigquery/v2/projects/p/queries?", "GET /bigquery/v2/projects/p/queries/j1?"}
	for i, w := range want {
		if !strings.HasPrefix(f.requests[i], w) {
			t.Fatalf("request %d: %s, want %s", i, f.requests[i], w)
		}
	}
	if !strings.Contains(f.requests[3], "pageToken=p2") {
		t.Fatalf("no second page: %v", f.requests)
	}
	dry := f.bodies[0]["configuration"].(map[string]any)
	if dry["dryRun"] != true {
		t.Fatalf("dry run body: %v", f.bodies[0])
	}
	q := f.bodies[1]
	if q["maximumBytesBilled"] != "1000" || q["useLegacySql"] != false || q["defaultDataset"].(map[string]any)["datasetId"] != "sales" {
		t.Fatalf("query body: %v", q)
	}
}

func TestQueryRefusesWhatTheDryRunSaysIsntASelect(t *testing.T) {
	for _, st := range []string{"INSERT", "SCRIPT", "CREATE_TABLE_AS_SELECT", ""} {
		f := &fake{stmtType: st}
		c := newClient(t, f)
		_, err := c.Query(context.Background(), "SELECT 1 AS v")
		var ns *NotSelect
		if !errors.As(err, &ns) {
			t.Fatalf("%s: %v", st, err)
		}
		if len(f.requests) != 1 {
			t.Fatalf("%s: the query was sent after the dry run: %v", st, f.requests)
		}
	}
}

func TestQueryRefusesBeforeSending(t *testing.T) {
	f := &fake{stmtType: "SELECT"}
	c := newClient(t, f)
	for _, q := range []string{
		"DELETE FROM sales.orders WHERE true",
		"SELECT 1; DROP TABLE sales.orders",
		"CREATE TABLE sales.x AS SELECT 1 AS a",
		`SELECT 'a\'; DELETE FROM sales.orders; --' AS v`,
		"EXPORT DATA OPTIONS(uri='gs://b/*') AS SELECT 1",
	} {
		_, err := c.Query(context.Background(), q)
		var re *readonly.Error
		if !errors.As(err, &re) {
			t.Errorf("%s: %v", q, err)
		}
	}
	if len(f.requests) != 0 {
		t.Fatalf("a refused query reached BigQuery: %v", f.requests)
	}
}

func TestAPIErrorReason(t *testing.T) {
	f := &fake{errStatus: 400, errBody: `{"error":{"code":400,"message":"Unrecognized name: country at [1:8]","errors":[{"reason":"invalidQuery"}]}}`}
	c := newClient(t, f)
	_, err := c.Query(context.Background(), "SELECT country FROM sales.orders")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Reason != "invalidQuery" || !strings.Contains(ae.Error(), "country") {
		t.Fatalf("err: %v", err)
	}
}

func TestValueTypes(t *testing.T) {
	if v := value("12", "INT64"); v.Num == nil || *v.Num != 12 {
		t.Fatal("int")
	}
	if v := value("1.7339232E9", "TIMESTAMP"); v.Text != "2024-12-11T13:20:00" {
		t.Fatalf("timestamp: %q", v.Text)
	}
	if v := value("2025-01-03", "DATE"); v.Text != "2025-01-03" {
		t.Fatal("date")
	}
	if v := value(nil, "STRING"); v.Num != nil || v.Text != "" {
		t.Fatal("null")
	}
}
