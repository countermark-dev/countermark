// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/databricks"
	"github.com/countermark-dev/countermark/internal/snowflake"
	"github.com/countermark-dev/countermark/internal/snowflake/snowflaketest"
)

// Network problems are said in plain words with a fix, in every doctor.

// closedURL is an address nothing listens at: a port that was free a
// moment ago.
func closedURL(t *testing.T, scheme string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return scheme + "://" + addr
}

const signInPage = "<!DOCTYPE html>\n<html><head><title>Sign in</title></head><body>Sign in to continue</body></html>"

// pageServer answers every request with a sign-in page, as a proxy or a
// website would.
func pageServer(t *testing.T, tls bool) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, signInPage)
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	if tls {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

func statusServer(t *testing.T, status int, ct, body string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

func noWait(t *testing.T) {
	old := HTTPEnv
	HTTPEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { HTTPEnv = old })
}

func wantCheck(t *testing.T, checks []Check, name, code, detail, fix string) {
	t.Helper()
	c := checkNamed(checks, name)
	if c == nil {
		t.Fatalf("no check %q: %+v", name, checks)
	}
	if c.OK || c.Code != code || !strings.HasPrefix(c.Detail, detail) || !strings.Contains(c.Fix, fix) {
		t.Fatalf("%s: want code %s, detail %q, fix %q; got %+v", name, code, detail, fix, *c)
	}
	for _, raw := range []string{"dial tcp", "connectex", "invalid character", "x509", "EOF"} {
		if strings.Contains(c.Detail+c.Fix, raw) {
			t.Errorf("%s shows a raw error: %+v", name, *c)
		}
	}
}

func doctorHTTP(t *testing.T, u, extra string) []Check {
	t.Helper()
	conn, err := Open(context.Background(), parseConfig(t, "version: 1\nagent:\n  kind: http\n  url: "+u+"\n  body: { question: \"{{question}}\" }\n"+extra+
		"sources: [auto]\nengine: {demo: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return conn.Doctor(context.Background())
}

func TestHTTPDoctorNetworkProblems(t *testing.T) {
	noWait(t)
	answer := "  answer: $.answer\n"
	closed := closedURL(t, "http")
	wantCheck(t, doctorHTTP(t, closed+"/ask", answer), "Agent answers", "unreachable",
		"Nothing is listening at "+closed+".", "Start your agent, or check agent.url.")

	plain := statusServer(t, 200, "application/json", `{"answer": "hi"}`)
	host := strings.TrimPrefix(plain.URL, "http://")
	wantCheck(t, doctorHTTP(t, "https://"+host+"/ask", answer), "Agent answers", "unreachable",
		host+" answers over http, not https.", "Check agent.url.")

	page := pageServer(t, false)
	wantCheck(t, doctorHTTP(t, page.URL+"/ask", answer), "Agent answers", "config",
		"The agent answered with a web page, not JSON.", "It may need a token in agent.headers, or agent.url may point at a website.")
	// With no answer: a plain text reply is the answer, but a whole page isn't.
	wantCheck(t, doctorHTTP(t, page.URL+"/ask", ""), "Agent answers", "config", "The agent answered with a web page", "agent.headers")

	nf := statusServer(t, 404, "text/plain", "404 page not found")
	wantCheck(t, doctorHTTP(t, nf.URL+"/ask", answer), "Agent answers", "config", "the agent answered HTTP 404", "Check the path in agent.url.")

	failing := statusServer(t, 500, "text/plain", "boom")
	wantCheck(t, doctorHTTP(t, failing.URL+"/ask", answer), "Agent answers", "unreachable", "the agent answered HTTP 500", "Your agent failed. Check its logs.")

	cut := statusServer(t, 200, "application/json", `{"answer": "the total is`)
	wantCheck(t, doctorHTTP(t, cut.URL+"/ask", answer), "Agent answers", "config",
		`The agent's reply isn't valid JSON (it starts: {"answer": "the total is).`, "Check your agent returns a complete JSON body.")
}

func doctorMCP(t *testing.T, server string) []Check {
	t.Helper()
	conn, err := Open(context.Background(), parseConfig(t, "version: 1\nagent:\n  kind: mcp\n  server: "+server+"\nsources: [auto]\nengine: {demo: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return conn.Doctor(context.Background())
}

func TestMCPDoctorNetworkProblems(t *testing.T) {
	noWait(t)
	closed := closedURL(t, "http")
	wantCheck(t, doctorMCP(t, closed+"/mcp"), "MCP server answers", "unreachable",
		"Nothing is listening at "+closed+".", "Start the MCP server, or check agent.server.")

	u := mcpServer(t, exampleMCP(t), "mcp-secret-token")
	wantCheck(t, doctorMCP(t, u), "MCP server answers", "auth", "The MCP server refused the request (HTTP 401).", "Set its token in agent.headers.")

	nf := statusServer(t, 404, "text/plain", "404 page not found")
	wantCheck(t, doctorMCP(t, nf.URL+"/api"), "MCP server answers", "config",
		"There's no MCP server at "+nf.URL+"/api (HTTP 404).", "often ending in /mcp")

	page := pageServer(t, false)
	wantCheck(t, doctorMCP(t, page.URL+"/mcp"), "MCP server answers", "config", page.URL+"/mcp isn't an MCP server.", "often ending in /mcp")

	junk := statusServer(t, 200, "application/json", signInPage)
	wantCheck(t, doctorMCP(t, junk.URL+"/mcp"), "MCP server answers", "config", junk.URL+"/mcp isn't an MCP server.", "often ending in /mcp")
}

func doctorFoundryAt(t *testing.T, endpoint string, hc *http.Client) []Check {
	t.Helper()
	fakeFoundry(t)
	FoundryEnv.HTTP = hc
	conn, err := Open(context.Background(), parseConfig(t, "version: 1\nagent:\n  kind: foundry\n  endpoint: "+endpoint+
		"/api/projects/p\n  name: SalesAgent\nsources: [auto]\nengine: {demo: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return conn.Doctor(context.Background())
}

func TestFoundryDoctorNetworkProblems(t *testing.T) {
	closed := closedURL(t, "https")
	wantCheck(t, doctorFoundryAt(t, closed, nil), "Agent found", "unreachable",
		"Can't reach "+strings.TrimPrefix(closed, "https://")+".", "Check agent.endpoint and your network.")

	page := pageServer(t, true)
	wantCheck(t, doctorFoundryAt(t, page.URL, page.Client()), "Agent found", "config",
		"Foundry's answer couldn't be read (it starts: <!DOCTYPE html>", "Check agent.endpoint is the project endpoint, not a portal page.")

	// A company proxy that checks traffic signs with its own certificate.
	wantCheck(t, doctorFoundryAt(t, page.URL, &http.Client{}), "Agent found", "unreachable",
		"This machine doesn't trust the certificate from 127.0.0.1.", "ask IT for its root certificate")

	failing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error": {"code": "server_error", "message": "oops"}}`)
	}))
	defer failing.Close()
	wantCheck(t, doctorFoundryAt(t, failing.URL, failing.Client()), "Agent found", "unreachable",
		"Foundry answered HTTP 500", "Foundry is failing right now. Try again in a few minutes.")
}

func TestFoundryAnswerIsAWebPage(t *testing.T) {
	f := fakeFoundry(t)
	page := pageServer(t, true)
	// The agent can be read, but questions get a sign-in page.
	fake := f.Config.Handler
	f.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/responses") {
			page.Config.Handler.ServeHTTP(w, r)
			return
		}
		fake.ServeHTTP(w, r)
	})
	c := checkNamed(foundryConn(t, f, "  name: SalesAgent\n").Doctor(context.Background()), "Agent answers")
	if c == nil || c.Code != "config" || c.Detail != "Foundry answered with a web page, not JSON." || !strings.Contains(c.Fix, "agent.endpoint") {
		t.Fatalf("%+v", c)
	}
}

func doctorGenieAt(t *testing.T, workspace string) []Check {
	t.Helper()
	fakeGenie(t)
	GenieEnv.HTTP = nil
	conn, err := Open(context.Background(), parseConfig(t, "version: 1\nagent:\n  kind: genie\n  workspace: "+workspace+"\n  name: Sales Genie\n"))
	if err != nil {
		t.Fatal(err)
	}
	return conn.Doctor(context.Background())
}

func TestGenieDoctorNetworkProblems(t *testing.T) {
	closed := closedURL(t, "http")
	wantCheck(t, doctorGenieAt(t, closed), "Genie space found", "unreachable",
		"Nothing is listening at "+closed+".", "Check agent.workspace and your network.")

	page := pageServer(t, false)
	wantCheck(t, doctorGenieAt(t, page.URL), "Genie space found", "config",
		"Databricks' answer couldn't be read (it starts: <!DOCTYPE html>", databricks.WorkspaceFix)

	nf := statusServer(t, 404, "text/html", "<html>Not here</html>")
	wantCheck(t, doctorGenieAt(t, nf.URL), "Genie space found", "config", "Not Found (404)", databricks.WorkspaceFix)

	failing := statusServer(t, 502, "text/plain", "bad gateway")
	wantCheck(t, doctorGenieAt(t, failing.URL), "Genie space found", "unreachable", "Bad Gateway (502)", databricks.WorkspaceFix)
}

func doctorCortexAt(t *testing.T, kind, account string) []Check {
	t.Helper()
	fakeCortex(t)
	CortexEnv.HTTP = nil
	name := snowflaketest.View
	if kind == "cortex-agent" {
		name = snowflaketest.AgentName
	}
	conn, err := Open(context.Background(), parseConfig(t, fmt.Sprintf("version: 1\nagent:\n  kind: %s\n  workspace: %s\n  name: %s\n  warehouse: %s\n",
		kind, account, name, snowflaketest.Warehouse)))
	if err != nil {
		t.Fatal(err)
	}
	return conn.Doctor(context.Background())
}

func TestCortexDoctorNetworkProblems(t *testing.T) {
	for _, kind := range []string{"cortex", "cortex-agent"} {
		t.Run(kind, func(t *testing.T) {
			closed := closedURL(t, "http")
			checks := doctorCortexAt(t, kind, closed)
			wantCheck(t, checks, "Snowflake account answers", "unreachable", "Nothing is listening at "+closed+".", "Check agent.account and your network.")
			if checkNamed(checks, "Signed in to Snowflake") != nil {
				t.Errorf("a network problem is shown as a sign-in problem: %+v", checks)
			}

			page := pageServer(t, false)
			wantCheck(t, doctorCortexAt(t, kind, page.URL), "Snowflake account answers", "config",
				"Snowflake's answer couldn't be read (it starts: <!DOCTYPE html>", snowflake.AccountFix)

			failing := statusServer(t, 404, "text/plain", "nothing here")
			wantCheck(t, doctorCortexAt(t, kind, failing.URL), "Snowflake account answers", "unreachable", "Not Found (404)", snowflake.AccountFix)

			denied := statusServer(t, 403, "application/json", `{"code": "390101", "message": "Role not allowed"}`)
			wantCheck(t, doctorCortexAt(t, kind, denied.URL), "Signed in to Snowflake", "permission", "Role not allowed",
				"The role can't run statements. Check agent.role and agent.warehouse.")
		})
	}
}

func TestFabricDoctorNetworkProblems(t *testing.T) {
	fakeFabric(t)
	closed := closedURL(t, "http")
	FabricEnv.FabricURL, FabricEnv.PowerBIURL, FabricEnv.HTTP = closed, closed, nil
	conn, err := Open(context.Background(), fabricConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	wantCheck(t, conn.Doctor(context.Background()), "Workspace found", "unreachable",
		"Can't reach "+strings.TrimPrefix(closed, "http://")+".", "Check your network or proxy.")

	page := pageServer(t, false)
	FabricEnv.FabricURL, FabricEnv.PowerBIURL = page.URL, page.URL
	conn, err = Open(context.Background(), fabricConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	wantCheck(t, conn.Doctor(context.Background()), "Workspace found", "config",
		"Fabric's answer couldn't be read (it starts: <!DOCTYPE html>", "A proxy or a sign-in page may be in the way.")
}
