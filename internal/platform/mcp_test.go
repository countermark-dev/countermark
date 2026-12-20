// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/exampleagent"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/netx/netxtest"
)

// mcpServer serves an MCP server over streamable HTTP on /mcp. With token
// set, requests need it as a bearer token.
func mcpServer(t *testing.T, s *mcp.Server, token string) string {
	t.Helper()
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/mcp"
}

func exampleMCP(t *testing.T) *mcp.Server {
	t.Helper()
	a, err := exampleagent.New(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	return a.MCPServer()
}

// askSome asks the first n generated questions, and counts the answers
// that came with a query.
func askSome(t *testing.T, conn *Conn, n int) int {
	t.Helper()
	ctx := context.Background()
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := genTests(t, conn, srcs, 40)
	agent, err := conn.Agent(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	withQuery := 0
	for _, tc := range out.Tests[:n] {
		r, err := agent.Ask(ctx, tc.Question)
		if err != nil {
			t.Fatalf("%s: %v", tc.Question, err)
		}
		if r.Query != "" {
			withQuery++
			if r.Dialect != "dax" || r.Text == "" {
				t.Errorf("reply: %+v", r)
			}
		}
	}
	return withQuery
}

func TestMCPAgentHTTP(t *testing.T) {
	u := mcpServer(t, exampleMCP(t), "mcp-secret-token")
	t.Setenv("CM_TEST_MCP_TOKEN", "mcp-secret-token")
	ctx := context.Background()
	conn, err := Open(ctx, parseConfig(t, `version: 1
agent:
  kind: mcp
  server: `+u+`
  headers: { Authorization: "Bearer ${CM_TEST_MCP_TOKEN}" }
  query: $.dax
  dialect: dax
sources: [auto]
engine: {demo: {}}
`))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if n := askSome(t, conn, 10); n == 0 {
		t.Fatal("the example agent knew none of the questions")
	}
	checks := conn.Doctor(ctx)
	if len(checks) != 4 || !checks[0].OK || !strings.Contains(checks[0].Detail, "countermark-example-agent") ||
		checks[1].Detail != "ask_data, question in question" || !checks[2].OK || !strings.Contains(checks[3].Detail, "engine: demo") {
		t.Fatalf("doctor: %+v", checks)
	}
	a, err := conn.Agent(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := a.Describe(ctx)
	if info.Kind != "mcp" || info.Location != u {
		t.Errorf("describe: %+v", info)
	}
}

func TestMCPAgentStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the example agent")
	}
	bin := filepath.Join(t.TempDir(), "mcp-agent")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go isn't on the PATH, so the example agent can't be built")
	}
	build := exec.Command(goBin, "build", "-o", bin, "./testdata/mcp-agent")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	ctx := context.Background()
	conn, err := Open(ctx, parseConfig(t, fmt.Sprintf(`version: 1
agent:
  kind: mcp
  command: [%q, -fixed]
  tool: ask_data
  argument: question
  answer: $.answer
  query: $.dax
  dialect: dax
sources: [auto]
engine: {demo: {}}
`, bin)))
	if err != nil {
		t.Fatal(err)
	}
	if n := askSome(t, conn, 5); n == 0 {
		t.Fatal("no answers over stdio")
	}
	if checks := conn.Doctor(ctx); !checks[0].OK || !checks[2].OK {
		t.Fatalf("doctor: %+v", checks)
	}
	if err := conn.Close(); err != nil {
		t.Errorf("close: %v", err)
	}

	// A command that doesn't start says why.
	conn, err = Open(ctx, parseConfig(t, `version: 1
agent:
  kind: mcp
  command: "`+filepath.ToSlash(filepath.Join(t.TempDir(), "no-such-agent"))+` --stdio"
sources: [{file: q.csv}]
`))
	if err != nil {
		t.Fatal(err)
	}
	if checks := conn.Doctor(ctx); checks[0].OK || checks[0].Code != "config" || !strings.Contains(checks[0].Detail, "agent.command") ||
		!strings.Contains(checks[0].Detail, "doesn't exist") || checks[0].Fix != "Check the path." {
		t.Fatalf("doctor: %+v", checks)
	}
}

func TestMCPTools(t *testing.T) {
	s := mcp.NewServer(&mcp.Implementation{Name: "two-tools", Version: "1"}, nil)
	type in struct {
		Prompt string `json:"prompt,omitempty"`
		Limit  int    `json:"limit,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "ask"}, func(ctx context.Context, _ *mcp.CallToolRequest, x in) (*mcp.CallToolResult, any, error) {
		if strings.Contains(x.Prompt, "fail") {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "the warehouse is off"}}}, nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(`{"text": "you asked %s", "limit": %d}`, x.Prompt, x.Limit)}}}, nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "other"}, func(ctx context.Context, _ *mcp.CallToolRequest, x in) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "other"}}}, nil, nil
	})
	u := mcpServer(t, s, "")
	ctx := context.Background()
	open := func(extra string) *Conn {
		conn, err := Open(ctx, parseConfig(t, "version: 1\nagent:\n  kind: mcp\n  server: "+u+"\n"+extra+"sources: [{file: q.csv}]\n"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	agentErr := func(extra string) error {
		_, err := open(extra).Agent(ctx, nil)
		return err
	}
	var ce *config.Error
	if err := agentErr(""); !errors.As(err, &ce) || !strings.Contains(ce.What, "2 tools: ask, other") {
		t.Errorf("two tools: %v", err)
	}
	if err := agentErr("  tool: nope\n"); !errors.As(err, &ce) || !strings.Contains(ce.What, `no tool "nope"`) {
		t.Errorf("no such tool: %v", err)
	}
	if err := agentErr("  tool: ask\n  argument: question\n"); !errors.As(err, &ce) || !strings.Contains(ce.What, "limit, prompt") {
		t.Errorf("no such argument: %v", err)
	}
	// prompt isn't required, and there are two arguments, so it has to be named.
	if err := agentErr("  tool: ask\n"); !errors.As(err, &ce) || !strings.Contains(ce.What, "can't tell which argument") {
		t.Errorf("which argument: %v", err)
	}
	conn := open("  tool: ask\n  argument: prompt\n  arguments: { limit: 5 }\n  answer: $.text\n")
	a, err := conn.Agent(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.Ask(ctx, "revenue")
	if err != nil || r.Text != "you asked revenue" {
		t.Fatalf("ask: %+v %v", r, err)
	}
	if _, err := a.Ask(ctx, "fail please"); err == nil || !strings.Contains(err.Error(), "the warehouse is off") {
		t.Errorf("tool error: %v", err)
	}
	if c := open("  tool: ask\n").Doctor(ctx); c[1].OK || c[1].Code != "config" || c[1].Fix != "set agent.argument" {
		t.Errorf("doctor: %+v", c)
	}
}

func TestMCPConfig(t *testing.T) {
	ctx := context.Background()
	base := "version: 1\nagent:\n  kind: mcp\n"
	cases := map[string]string{
		"":                                       "agent.server or agent.command is missing",
		"  server: http://x\n  command: a\n":     "both server and command",
		"  server: ftp://x\n":                    "isn't an http or https address",
		"  command: \"a b\n":                     "",
		"  command: 'a \"b'\n":                   "a quote isn't closed",
		"  command: a\n  headers: x\n":           "agent.headers isn't a map",
		"  command: a\n  answer: x\n":            "should start with $",
		"  command: a\nsources: [{tables: x}]\n": "needs a data platform",
		"  command: {a: b}\n":                    "isn't text or a list",
	}
	for extra, want := range cases {
		cfg, err := config.Parse([]byte(base + extra))
		if err != nil {
			continue // not YAML: the parser says so
		}
		_, err = Open(ctx, cfg)
		if want == "" {
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", extra, err, want)
		}
	}
}

func TestMCPDebugLogRedacted(t *testing.T) {
	u := mcpServer(t, exampleMCP(t), "mcp-secret-token")
	t.Setenv("CM_TEST_MCP_TOKEN", "mcp-secret-token")
	var log bytes.Buffer
	HTTPEnv.HTTP = &http.Client{Transport: &httplog.Transport{W: &log, Base: http.DefaultTransport}}
	t.Cleanup(func() { HTTPEnv.HTTP = nil })
	ctx := context.Background()
	conn, err := Open(ctx, parseConfig(t, "version: 1\nagent:\n  kind: mcp\n  server: "+u+"\n  headers: { Authorization: \"Bearer ${CM_TEST_MCP_TOKEN}\" }\nsources: [auto]\nengine: {demo: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	a, err := conn.Agent(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	q := "Total revenue for Canada in fiscal 2026"
	r, err := a.Ask(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	out := log.String()
	for _, secret := range []string{"mcp-secret-token", q, r.Text} {
		if strings.Contains(out, secret) {
			t.Errorf("debug log has %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "/mcp") {
		t.Fatalf("log:\n%s", out)
	}
}

// rpcMethod reads the JSON-RPC method of an MCP request, leaving the body
// for the handler.
func rpcMethod(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	b, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(b))
	var m struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(b, &m)
	return m.Method
}

// An MCP agent's tool list is fetched again after a dropped connection.
// A tool call runs your server's code, so it isn't sent again.
func TestMCPAgentDroppedConnection(t *testing.T) {
	old := HTTPEnv
	HTTPEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { HTTPEnv = old })
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return exampleMCP(t) }, nil)
	list := &netxtest.Dropper{Next: h, Drops: 1, Match: func(r *http.Request) bool { return rpcMethod(r) == "tools/list" }}
	call := &netxtest.Dropper{Next: list, Drops: 1, Match: func(r *http.Request) bool { return rpcMethod(r) == "tools/call" }}
	srv := httptest.NewServer(call)
	t.Cleanup(srv.Close)
	conn, err := Open(context.Background(), parseConfig(t, "version: 1\nagent:\n  kind: mcp\n  server: "+srv.URL+"/mcp\nsources: [auto]\nengine: {demo: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _, err = ask(t, conn, "How many orders were there in 2025?")
	if want := "The connection to the MCP server was cut off. This is usually the network. Run it again."; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if list.Seen() != 2 {
		t.Errorf("tools/list sent %d times, want 2 (dropped, then again)", list.Seen())
	}
	if call.Seen() != 1 {
		t.Errorf("tools/call sent %d times, want 1", call.Seen())
	}
}
