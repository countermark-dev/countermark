// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package kusto_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/kusto"
	"github.com/countermark-dev/countermark/internal/kusto/kustotest"
	"github.com/countermark-dev/countermark/internal/readonly"
)

type tokens struct {
	tok    string
	scopes []string
}

func (t *tokens) Token(_ context.Context, scope string) (string, error) {
	t.scopes = append(t.scopes, scope)
	return t.tok, nil
}

func TestQuerySendsReadOnlyProperties(t *testing.T) {
	srv := kustotest.New()
	defer srv.Close()
	srv.Token = "abc"
	srv.Query = func(db, csl string) (*kustotest.Table, error) {
		return &kustotest.Table{
			Columns: []kustotest.Col{{Name: "v", Type: "real"}, {Name: "n", Type: "long"}, {Name: "d", Type: "decimal"}, {Name: "t", Type: "datetime"}, {Name: "b", Type: "bool"}, {Name: "s", Type: "string"}, {Name: "z", Type: "long"}},
			Rows:    [][]any{{1.5, 42, "12345678901234.5", "2025-03-01T10:00:00.1234567Z", true, "west", nil}},
		}, nil
	}
	tk := &tokens{tok: "abc"}
	c := &kusto.Client{Kind: kusto.KindKusto, Cluster: srv.URL, Database: "Sales", Tokens: tk}
	r, err := c.Query(context.Background(), "Orders | summarize v = sum(Amount)")
	if err != nil {
		t.Fatal(err)
	}
	row := r.Rows[0]
	if *row[0].Num != 1.5 || *row[1].Num != 42 || *row[2].Num != 12345678901234.5 || row[3].Text != "2025-03-01T10:00:00" ||
		row[4].Text != "true" || row[5].Text != "west" || row[6].Num != nil || row[6].Text != "" {
		t.Errorf("row %+v", row)
	}
	req := srv.Requests()[0]
	if req.Method != http.MethodPost || req.Path != "/v2/rest/query" || req.DB != "Sales" || req.CSL != "Orders | summarize v = sum(Amount)" {
		t.Errorf("request %+v", req)
	}
	if req.Properties["request_readonly"] != true || req.Properties["request_readonly_hardline"] != true || req.Properties["request_app_name"] != "countermark" {
		t.Errorf("properties %v", req.Properties)
	}
	if req.Header.Get("x-ms-readonly") != "true" || req.Header.Get("x-ms-app") != "countermark" || req.Header.Get("Authorization") != "Bearer abc" {
		t.Errorf("headers %v", req.Header)
	}
	if len(tk.scopes) == 0 || tk.scopes[0] != kusto.KustoScope {
		t.Errorf("scopes %v", tk.scopes)
	}
}

func TestQueryRefusedIsNeverSent(t *testing.T) {
	srv := kustotest.New()
	defer srv.Close()
	srv.Query = func(string, string) (*kustotest.Table, error) { return kustotest.One("v", "long", 1), nil }
	srv.Mgmt = srv.Query
	for _, kind := range []string{kusto.KindKusto, kusto.KindLogAnalytics} {
		c := &kusto.Client{Kind: kind, Cluster: srv.URL, Database: "Sales", Workspace: "ws", Tokens: &tokens{}}
		for _, q := range []string{".drop table Orders", "Orders | count; .set-or-append T <| Orders", "evaluate http_request('https://example.com')",
			"externaldata (x:string) ['https://example.com/a.csv']", "set querytrace; Orders | count"} {
			_, err := c.Query(context.Background(), q)
			var re *readonly.Error
			if !errors.As(err, &re) {
				t.Errorf("%s %q: %v", kind, q, err)
			}
		}
		_, err := c.Show(context.Background(), ".show database Sales principals")
		var re *readonly.Error
		if !errors.As(err, &re) {
			t.Errorf("%s: a .show outside the list: %v", kind, err)
		}
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}

func TestShow(t *testing.T) {
	srv := kustotest.New()
	defer srv.Close()
	srv.Mgmt = func(db, csl string) (*kustotest.Table, error) {
		return &kustotest.Table{Columns: []kustotest.Col{{Name: "Name", Type: "string"}, {Name: "Body", Type: "string"}}, Rows: [][]any{{"Valid", "{ Orders }"}}}, nil
	}
	c := &kusto.Client{Kind: kusto.KindKusto, Cluster: srv.URL, Database: "Sales", Tokens: &tokens{}}
	r, err := c.Show(context.Background(), ".show functions")
	if err != nil || r.Rows[0][1].Text != "{ Orders }" {
		t.Fatalf("%v %v", r, err)
	}
	req := srv.Requests()[0]
	if req.Path != "/v1/rest/mgmt" || req.Properties["request_readonly"] != true || req.Header.Get("Authorization") != "" {
		t.Errorf("request %+v", req)
	}
	la := &kusto.Client{Kind: kusto.KindLogAnalytics, Cluster: srv.URL, Workspace: "ws", Tokens: &tokens{}}
	if _, err := la.Show(context.Background(), ".show functions"); err == nil {
		t.Error("Log Analytics sent a .show command")
	}
}

func TestLogAnalytics(t *testing.T) {
	srv := kustotest.New()
	defer srv.Close()
	srv.Query = func(ws, q string) (*kustotest.Table, error) {
		if strings.Contains(q, "partial") {
			return nil, &kustotest.Error{Status: 200, Code: "PartialError", Message: "some rows are missing"}
		}
		return kustotest.One("v", "long", 7), nil
	}
	srv.Meta = func(ws string) (*kustotest.Metadata, error) {
		return &kustotest.Metadata{
			Tables:    []kustotest.MetaTable{kustotest.NewMetaTable("AppRequests", kustotest.Col{Name: "TimeGenerated", Type: "datetime"}, kustotest.Col{Name: "DurationMs", Type: "real"})},
			Functions: []kustotest.MetaFunction{{Name: "Failed", Body: "AppRequests | where Success == false"}},
		}, nil
	}
	tk := &tokens{tok: "t"}
	c := &kusto.Client{Kind: kusto.KindLogAnalytics, Cluster: srv.URL, Workspace: "ws-1", Tokens: tk}
	r, err := c.Query(context.Background(), "AppRequests | summarize v = count()")
	if err != nil || *r.Rows[0][0].Num != 7 {
		t.Fatalf("%v %v", r, err)
	}
	req := srv.Requests()[0]
	if req.Path != "/v1/workspaces/ws-1/query" || req.CSL != "AppRequests | summarize v = count()" || req.Header.Get("x-ms-readonly") != "" {
		t.Errorf("request %+v", req)
	}
	if tk.scopes[0] != kusto.LogAnalyticsScope {
		t.Errorf("scope %v", tk.scopes)
	}
	if _, err := c.Query(context.Background(), "AppRequests | where Name == 'partial' | count"); err == nil {
		t.Error("a partial error was taken as an answer")
	}
	m, err := c.Metadata(context.Background())
	if err != nil || len(m.Tables) != 1 || m.Tables[0].Columns[1].Type != "real" || m.Functions[0].Body != "AppRequests | where Success == false" {
		t.Errorf("metadata %+v %v", m, err)
	}
	if last := srv.Requests()[len(srv.Requests())-1]; last.Method != http.MethodGet || last.Path != "/v1/workspaces/ws-1/metadata" {
		t.Errorf("metadata request %+v", last)
	}
}

func TestErrors(t *testing.T) {
	srv := kustotest.New()
	defer srv.Close()
	srv.Query = func(db, q string) (*kustotest.Table, error) {
		switch {
		case strings.Contains(q, "Secret"):
			return nil, &kustotest.Error{Status: 403, Code: "Forbidden", Message: "principal can't read"}
		case strings.Contains(q, "Missing"):
			return nil, &kustotest.Error{Status: 400, Code: "General_BadRequest", Message: "Failed to resolve table expression named 'Missing'"}
		case strings.Contains(q, "Half"):
			return nil, &kustotest.Error{Status: 200, Code: "LimitsExceeded", Message: "Query result set has exceeded the internal record count limit"}
		}
		return kustotest.One("v", "long", 1), nil
	}
	c := &kusto.Client{Kind: kusto.KindKusto, Cluster: srv.URL, Database: "Sales", Tokens: &tokens{tok: "x"}}
	_, err := c.Query(context.Background(), "Secret | count")
	if !kusto.IsForbidden(err) {
		t.Errorf("403: %v", err)
	}
	_, err = c.Query(context.Background(), "Missing | count")
	var ae *kusto.APIError
	if !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(err.Error(), "Missing") {
		t.Errorf("400: %v", err)
	}
	if _, err := c.Query(context.Background(), "Half | count"); err == nil || !strings.Contains(err.Error(), "record count limit") {
		t.Errorf("partial failure: %v", err)
	}
	srv.Token = "other"
	if _, err := c.Query(context.Background(), "Orders | count"); !kusto.IsSignIn(err) {
		t.Errorf("401: %v", err)
	}
}

func TestTokenScope(t *testing.T) {
	cases := []struct {
		c    kusto.Client
		want string
	}{
		{kusto.Client{Kind: kusto.KindKusto, Cluster: "https://x.kusto.windows.net"}, kusto.KustoScope},
		{kusto.Client{Kind: kusto.KindKusto, Cluster: "https://x.kusto.windows.net", Scope: "https://x.kusto.windows.net/.default"}, "https://x.kusto.windows.net/.default"},
		{kusto.Client{Kind: kusto.KindLogAnalytics}, kusto.LogAnalyticsScope},
	}
	for _, tc := range cases {
		if got := tc.c.TokenScope(); got != tc.want {
			t.Errorf("%+v: %s, want %s", tc.c, got, tc.want)
		}
	}
}
