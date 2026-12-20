// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/kusto"
	"github.com/countermark-dev/countermark/internal/kusto/kustotest"
)

const kqlBase = `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  kql:
`

func TestOpenKQLRefusesBadSettings(t *testing.T) {
	KQLEnv.Tokens = noToken{}
	t.Cleanup(func() { KQLEnv.Tokens = nil })
	for _, tc := range []struct{ yml, want string }{
		{"    database: Sales\n", "no cluster"},
		{"    cluster: https://x.kusto.windows.net\n", "no database"},
		{"    cluster: http://x.kusto.windows.net\n    database: Sales\n", "cluster is"},
		{"    cluster: not a url\n    database: Sales\n", "cluster is"},
		{"    cluster: https://x.kusto.windows.net\n    database: \"Sales'; .drop\"\n", "database is"},
		{"    kind: loganalytics\n", "no workspace"},
		{"    kind: loganalytics\n    workspace: abc\n    database: Sales\n", "cluster or database"},
		{"    kind: sql\n    cluster: https://x.kusto.windows.net\n    database: Sales\n", "kind is"},
		{"    cluster: https://x.kusto.windows.net\n    database: Sales\n    auth: { method: password }\n", "doesn't work with KQL"},
		{"    cluster: https://x.kusto.windows.net\n    database: Sales\n    auth: { method: user }\n", "user doesn't work with KQL yet"},
		{"    cluster: https://x.kusto.windows.net\n    database: Sales\n    measures:\n      - { name: r, expr: sum(Amount), table: Orders }\n", "date_column"},
	} {
		_, err := openData(context.Background(), parseConfig(t, kqlBase+tc.yml), "an HTTP agent")
		var ce *config.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.What, tc.want) {
			t.Errorf("%q: %v", tc.want, err)
		}
	}
	for _, ok := range []string{
		"    cluster: https://x.westeurope.kusto.windows.net\n    database: Sales\n",
		"    cluster: https://trd-abc.z0.kusto.fabric.microsoft.com\n    database: Telemetry DB\n",
		"    cluster: http://localhost:8080\n    database: NetDefaultDB\n",
		"    kind: loganalytics\n    workspace: 11111111-2222-3333-4444-555555555555\n",
	} {
		if _, err := openData(context.Background(), parseConfig(t, kqlBase+ok), "an HTTP agent"); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

type badToken struct{}

func (badToken) Token(context.Context, string) (string, error) {
	return "", errors.New("AADSTS700016: application not found")
}

func TestKQLDoctor(t *testing.T) {
	srv := kustotest.New()
	defer srv.Close()
	srv.Query = func(db, q string) (*kustotest.Table, error) {
		if strings.Contains(q, "Missing") {
			return nil, &kustotest.Error{Status: 400, Code: "General_BadRequest", Message: "Failed to resolve table expression named 'Missing'"}
		}
		return kustotest.One("v", "long", 1), nil
	}
	srv.Mgmt = func(db, cmd string) (*kustotest.Table, error) {
		switch {
		case strings.HasPrefix(cmd, ".show database"):
			return kustotest.One("DatabaseSchema", "string", `{"Databases":{"Sales":{"Tables":{"Orders":{"Name":"Orders","OrderedColumns":[{"Name":"Amount","CslType":"real"}]}}}}}`), nil
		case cmd == ".show queries":
			return nil, &kustotest.Error{Status: 403, Code: "Forbidden", Message: "no"}
		}
		return &kustotest.Table{Columns: []kustotest.Col{{Name: "Name", Type: "string"}}}, nil
	}

	KQLEnv.Tokens = badToken{}
	t.Cleanup(func() { KQLEnv.Tokens = nil })
	yml := kqlBase + "    cluster: " + srv.URL + "\n    database: Sales\n"
	// http to 127.0.0.1 is allowed, for the emulator, so the fake can stand in.
	c, err := openData(context.Background(), parseConfig(t, yml), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	checks := c.Doctor(context.Background())
	if last := checks[len(checks)-1]; last.Name != "Signed in to Microsoft Entra" || last.OK || last.Code != "auth" {
		t.Fatalf("sign-in: %+v", checks)
	}

	KQLEnv.Tokens = noToken{}
	c, err = openData(context.Background(), parseConfig(t, yml), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Check{}
	for _, ch := range c.Doctor(context.Background()) {
		got[ch.Name] = ch
	}
	for _, name := range []string{"Signed in to Microsoft Entra", "Connected to Kusto", "Read-only", "Database schema readable"} {
		if ch, ok := got[name]; !ok || !ch.OK || ch.Warn {
			t.Errorf("%s: %+v", name, ch)
		}
	}
	if ch := got["Read-only"]; !strings.Contains(ch.Detail, "request_readonly") {
		t.Errorf("read-only detail %q", ch.Detail)
	}
	if ch := got["Definitions and history readable"]; !ch.Warn || !strings.Contains(ch.Detail, ".show queries") {
		t.Errorf("history: %+v", ch)
	}
	if ch := got["Tables readable"]; !ch.OK || !strings.Contains(ch.Detail, "1 table") {
		t.Errorf("tables: %+v", ch)
	}
	for _, r := range srv.Requests() {
		if r.Path != "/v2/rest/query" && r.Path != "/v1/rest/mgmt" {
			t.Errorf("sent %s %s", r.Method, r.Path)
		}
		if r.Path == "/v2/rest/query" && (r.Properties["request_readonly"] != true || r.Header.Get("x-ms-readonly") != "true") {
			t.Errorf("a query without the read-only properties: %+v", r)
		}
	}

	// A measure on a table that isn't there names the table.
	c, err = openData(context.Background(), parseConfig(t, yml+
		"    measures:\n      - { name: revenue, expr: sum(Amount), table: Missing, date_column: OrderDate }\n"), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	checks = c.Doctor(context.Background())
	if last := checks[len(checks)-1]; last.Name != "Measure revenue" || last.OK || last.Code != "config" || !strings.Contains(last.Fix, "Missing") {
		t.Errorf("measure: %+v", last)
	}
}

func TestExplainKQL(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{401, "auth"}, {403, "permission"}, {404, "config"}, {400, "config"}} {
		c := Check{Code: "unreachable"}
		explainKQL(&c, &kusto.APIError{Status: tc.status, Service: "Kusto"})
		if c.Code != tc.code || c.Fix == "" {
			t.Errorf("%d: %+v", tc.status, c)
		}
	}
}
