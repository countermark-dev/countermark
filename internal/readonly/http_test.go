// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package readonly

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// methods are the HTTP methods this test looks for, written as http.MethodX
// or as a string.
var methods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}

// calls finds every HTTP method named in the CLI's code, outside tests and
// the fake servers tests use, with the file it's in and the first piece of
// the path or URL next to it.
func calls(t *testing.T) []string {
	t.Helper()
	var out []string
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			// Fake servers, and the example agents we test against: they
			// answer requests, they don't send them to anyone's platform.
			if strings.HasSuffix(d.Name(), "test") || d.Name() == "testdata" || rel == "internal/exampleagent" || strings.HasPrefix(rel, ".") && rel != "." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) > 0 {
				name = recvName(fn.Recv.List[0].Type) + "." + name
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				for i, a := range call.Args {
					m := methodOf(a)
					if m == "" {
						continue
					}
					where := "(no path)"
					for _, b := range call.Args[i+1:] {
						if s := firstString(b); s != "" {
							where = s
							break
						}
					}
					out = append(out, rel+" "+name+" "+m+" "+where)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func recvName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return recvName(x.X)
	case *ast.Ident:
		return x.Name
	case *ast.IndexExpr:
		return recvName(x.X)
	}
	return "?"
}

func methodOf(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && id.Name == "http" && strings.HasPrefix(x.Sel.Name, "Method") {
			return strings.ToUpper(strings.TrimPrefix(x.Sel.Name, "Method"))
		}
	case *ast.BasicLit:
		if s, err := strconv.Unquote(x.Value); err == nil && methods[s] {
			return s
		}
	}
	return ""
}

func firstString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, _ := strconv.Unquote(x.Value)
			return s
		}
	case *ast.BinaryExpr:
		if s := firstString(x.X); s != "" {
			return s
		}
		return firstString(x.Y)
	}
	return ""
}

// allowed is every HTTP call the CLI makes, and why it only reads. A call
// that isn't here fails TestEveryHTTPCallOnlyReads. Before adding one, check
// it doesn't create, change or delete anything in someone's platform, and
// say why here.
var allowed = []struct{ call, why string }{
	{"internal/databricks/auth.go reachable GET /oidc/.well-known/oauth-authorization-server", "reads the workspace's public OAuth metadata, only to check the host answers before a browser sign-in opens"},
	{"internal/databricks/auth.go postForm POST (no path)", "gets a sign-in token"},
	{"internal/databricks/lakeview.go Client.Dashboard GET /api/2.0/lakeview/dashboards/", "reads an AI/BI dashboard's draft: its datasets, pages and widgets. Lakeview API, GET only"},
	{"internal/databricks/genie.go Client.Ask GET (no path)", "polls Genie for the answer to our question"},
	{"internal/databricks/genie.go Client.Ask GET /attachments/", "reads the result of the query Genie ran"},
	{"internal/databricks/genie.go Client.Ask POST /start-conversation", "asks Genie a test question, as a user would"},
	{"internal/databricks/genie.go Client.FindSpace GET /api/2.0/genie/spaces", "lists Genie spaces"},
	{"internal/databricks/genie.go Client.Space GET /api/2.0/genie/spaces/", "reads a Genie space's setup"},
	{"internal/databricks/genie.go Client.delete DELETE /api/2.0/genie/spaces/", "deletes the conversation Countermark itself started, so it leaves nothing behind"},
	{"internal/bigquery/client.go Client.Query POST /bigquery/v2/projects/", "runs a query, after readonly.CheckSelect and a dry run that says it's a SELECT"},
	{"internal/bigquery/client.go Client.dryRun POST /bigquery/v2/projects/", "asks BigQuery what kind of statement a query is, without running it"},
	{"internal/bigquery/client.go Client.results GET /bigquery/v2/projects/", "waits for a query's result, or reads its next page"},
	{"internal/databricks/statements.go Client.statement GET /api/2.0/sql/statements/", "polls for a query's result"},
	{"internal/databricks/statements.go Client.statement POST /api/2.0/sql/statements", "runs a query, after readonly.Check"},
	{"internal/databricks/statements.go Client.Table GET (no path)", "reads the next part of a query's result"},
	{"internal/databricks/statements.go Client.Warehouse GET /api/2.0/sql/warehouses/", "reads a SQL warehouse's state"},
	{"internal/databricks/statements.go Client.cancel POST /api/2.0/sql/statements/", "cancels Countermark's own query when a run stops"},
	{"internal/fabric/client.go Client.Definition POST (no path)", "reads an item's definition: Microsoft's getDefinition API is a POST that changes nothing"},
	{"internal/fabric/report.go Client.ReportDefinition POST (no path)", "reads a Power BI report's definition: Microsoft's Get Report Definition API is a POST that changes nothing"},
	{"internal/fabric/client.go Client.getJSON GET (no path)", "reads workspaces, items and settings"},
	{"internal/fabric/client.go Client.waitOperation GET (no path)", "polls a long-running getDefinition"},
	{"internal/fabric/client.go Client.waitOperation GET (no path)", "reads a long-running getDefinition's result"},
	{"internal/fabric/dax.go Client.ExecuteQueries POST (no path)", "runs a DAX query, after readonly.Check"},
	{"internal/foundry/client.go Client.getJSON GET (no path)", "reads an agent's or a deployment's setup"},
	{"internal/foundry/responses.go Client.Ask GET /", "polls for the agent's answer"},
	{"internal/foundry/responses.go Client.Ask POST application/json", "asks the agent a test question, with store off where the agent allows it"},
	{"internal/foundry/responses.go Client.Invoke POST /agents/", "asks a hosted agent a test question"},
	{"internal/kusto/client.go Client.Metadata GET /v1/workspaces/", "reads a Log Analytics workspace's tables and functions, for discovery"},
	{"internal/kusto/client.go Client.Query POST /v2/rest/query", "runs a KQL query on Kusto's documented query endpoint, after readonly.CheckKQL, with request_readonly and request_readonly_hardline set"},
	{"internal/kusto/client.go Client.Show POST /v1/rest/mgmt", "sends only the .show commands readonly.CheckKQLShow allows, which Countermark writes itself, with request_readonly set"},
	{"internal/kusto/client.go Client.logAnalyticsQuery POST /v1/workspaces/", "runs a KQL query on the Log Analytics query endpoint, after readonly.CheckKQL"},
	{"internal/mcp/client.go Client.Close DELETE (no path)", "ends Countermark's own MCP session, as the MCP spec asks"},
	{"internal/mcp/client.go Client.sendOnce POST (no path)", "sends an MCP message: the test question, or the session setup"},
	{"internal/snowflake/agents.go Client.DescribeAgent GET (no path)", "reads a Cortex Agent's setup"},
	{"internal/snowflake/agents.go Client.RunAgent POST :run", "asks a Cortex Agent a test question, with no thread"},
	{"internal/snowflake/analyst.go Client.Ask POST /api/v2/cortex/analyst/message", "asks Cortex Analyst a test question"},
	{"internal/snowflake/statements.go Client.Execute GET /api/v2/statements/", "polls for a query's result"},
	{"internal/snowflake/statements.go Client.Execute POST /api/v2/statements", "runs a query, after readonly.Check"},
	{"internal/snowflake/statements.go Client.Table GET /api/v2/statements/", "reads the next part of a query's result"},
	{"internal/snowflake/statements.go Client.cancel POST /api/v2/statements/", "cancels Countermark's own query when a run stops"},
	{"internal/telemetry/telemetry.go Client.Send POST (no path)", "sends anonymous usage counts to Countermark, not to anyone's platform; off with DO_NOT_TRACK=1"},
	{"internal/update/update.go Updater.Latest GET (no path)", "asks GitHub for the latest release"},
	{"internal/update/update.go Updater.get GET (no path)", "downloads a release from GitHub for self-update"},
}

// TestEveryHTTPCallOnlyReads fails when the CLI gets a new HTTP call, or a
// call changes method or path, until it's checked and listed in allowed.
func TestEveryHTTPCallOnlyReads(t *testing.T) {
	got := map[string]int{}
	for _, c := range calls(t) {
		got[c]++
	}
	want := map[string]int{}
	for _, a := range allowed {
		if a.why == "" {
			t.Errorf("%s: say why it only reads", a.call)
		}
		want[a.call]++
	}
	for c, n := range got {
		if n > want[c] {
			t.Errorf("new HTTP call: %s. Countermark only reads from customer systems. If this call only reads, add it to allowed in http_test.go with why.", c)
		}
	}
	for c, n := range want {
		if n > got[c] {
			t.Errorf("listed in allowed but not in the code any more: %s", c)
		}
	}
	if len(got) < 25 {
		t.Errorf("found only %d calls; the scan is probably broken", len(got))
	}
}

// TestTheScanFindsAWrite makes sure a write would be caught: a file with a
// PUT in it shows up in the scan's output.
func TestTheScanFindsAWrite(t *testing.T) {
	src := `package x

import "net/http"

func (c *C) Save() { http.NewRequest(http.MethodPut, "/api/tables/"+name, nil) }
`
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			for i, a := range call.Args {
				if m := methodOf(a); m != "" {
					found = append(found, m+" "+firstString(call.Args[i+1]))
				}
			}
		}
		return true
	})
	if len(found) != 1 || found[0] != "PUT /api/tables/" {
		t.Errorf("the scan found %q in a file with one PUT", found)
	}
}
