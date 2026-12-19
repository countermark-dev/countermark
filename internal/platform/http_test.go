// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/custom"
	"github.com/countermark-dev/countermark/internal/exampleagent"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/netx/netxtest"
	"github.com/countermark-dev/countermark/internal/run"
)

func exampleServer(t *testing.T, token string) *httptest.Server {
	t.Helper()
	a, err := exampleagent.New(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(a.Handler(token))
	t.Cleanup(s.Close)
	return s
}

func parseConfig(t *testing.T, y string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatalf("%v\n%s", err, y)
	}
	return cfg
}

func TestHTTPAgent(t *testing.T) {
	s := exampleServer(t, "secret-token-123")
	t.Setenv("CM_TEST_AGENT_TOKEN", "secret-token-123")
	ctx := context.Background()
	for _, c := range []struct{ name, path, answer, query string }{
		{"json", "/ask", "$.answer.text", "$.debug.dax"},
		{"stream", "/stream", "$.delta", "$.dax"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := parseConfig(t, fmt.Sprintf(`version: 1
agent:
  kind: http
  url: %s%s
  headers: { Authorization: "Bearer ${CM_TEST_AGENT_TOKEN}" }
  body: { question: "{{question}}" }
  answer: %s
  query: %s
  dialect: dax
sources: [auto]
engine:
  demo: {}
`, s.URL, c.path, c.answer, c.query))
			conn, err := Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if conn.Label != "HTTP agent" || conn.Engine == nil {
				t.Fatalf("conn: %+v", conn)
			}
			srcs, err := conn.TruthSources(ctx)
			if err != nil || len(srcs) == 0 {
				t.Fatalf("sources: %v %v", srcs, err)
			}
			out := genTests(t, conn, srcs, 40)
			agent, err := conn.Agent(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			answered := 0
			for _, tc := range out.Tests[:10] {
				r, err := agent.Ask(ctx, tc.Question)
				if err != nil {
					t.Fatalf("%s: %v", tc.Question, err)
				}
				if r.Query != "" {
					answered++
					if r.Dialect != "dax" || r.Text == "" {
						t.Errorf("reply: %+v", r)
					}
				}
			}
			if answered == 0 {
				t.Fatal("the example agent knew none of the questions engine: demo wrote")
			}
			checks := conn.Doctor(ctx)
			if !checks[0].OK || checks[0].Name != "Agent answers" || !strings.Contains(checks[1].Detail, "engine: demo") {
				t.Fatalf("doctor: %+v", checks)
			}
		})
	}
}

func TestHTTPConfig(t *testing.T) {
	ctx := context.Background()
	base := "version: 1\nagent:\n  kind: http\n"
	cases := map[string]string{
		"":                                                         "agent.url is missing",
		"  url: ftp://x\n":                                         "isn't an http or https address",
		"  url: http://x\n  body: {a: b}\n":                        "doesn't put the question anywhere",
		"  url: http://x\n  method: GET\n":                         "doesn't put the question anywhere",
		"  url: http://x\n  method: DELETE\n":                      "isn't supported",
		"  url: http://x\n  answer: answer\n":                      "should start with $",
		"  url: http://x\n  stream: some\n":                        "agent.stream",
		"  url: http://x\n  headers: [a]\n":                        "isn't a map",
		"  url: http://x\nsources: [auto]\n":                       "auto needs a data platform",
		"  url: http://x\nsources: [{model: Sales}]\n":             "needs a data platform",
		"  url: http://x\n":                                        "auto needs a data platform",
		"  url: http://x\nsources: [auto]\nengine: {oracle: {}}\n": "engine: oracle isn't known",
		"  url: http://x\nsources: [auto]\nengine: {demo: {}, snowflake: {}}\n":                                                                                     "names demo and snowflake",
		"  url: http://x\nsources: [auto]\nengine: {powerbi: {workspace: Sales}}\n":                                                                                 "auto reads a Fabric data agent",
		"  url: http://x\nsources: [auto]\nengine: {databricks: {workspace: https://adb-1.azuredatabricks.net}}\n":                                                  "auto reads a Genie space",
		"  url: http://x\nsources: [{metric_view: a.b.c}]\nengine: {databricks: {workspace: https://adb-1.azuredatabricks.net, auth: {method: token, token: x}}}\n": "engine.databricks.warehouse is missing",
		"  url: http://x\nsources: [auto]\nengine: {snowflake: {account: a-b}}\n":                                                                                   "auto reads Cortex Analyst",
	}
	for extra, want := range cases {
		_, err := Open(ctx, parseConfig(t, base+extra))
		var ce *config.Error
		if err == nil || !errors.As(err, &ce) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", extra, err, want)
		}
	}
	// A file source needs no platform.
	conn, err := Open(ctx, parseConfig(t, base+"  url: http://x\nsources: [{file: q.csv}]\n"))
	if err != nil || len(conn.Sources) != 1 || conn.Engine != nil {
		t.Fatalf("file only: %+v %v", conn, err)
	}
	// So does GET with the question in the URL.
	if _, err := Open(ctx, parseConfig(t, base+"  url: http://x/?q={{question}}\n  method: get\nsources: [{file: q.csv}]\n")); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPAgentErrors(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/busy":
			w.Header().Set("Retry-After", "7")
			http.Error(w, "slow down", http.StatusTooManyRequests)
		case "/denied":
			http.Error(w, "no", http.StatusForbidden)
		case "/wrong":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"output": {"text": "12"}}`)
		case "/text":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "Revenue was 12.")
		case "/get":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"answer": %q}`, r.URL.Query().Get("q"))
		}
	}))
	defer s.Close()
	ctx := context.Background()
	agentFor := func(extra string) *Conn {
		conn, err := Open(ctx, parseConfig(t, "version: 1\nagent:\n  kind: http\n"+extra+"sources: [{file: q.csv}]\n"))
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	ask := func(c *Conn, q string) (string, error) {
		a, _ := c.Agent(ctx, nil)
		r, err := a.Ask(ctx, q)
		if err != nil {
			return "", err
		}
		return r.Text, nil
	}
	_, err := ask(agentFor("  url: "+s.URL+"/busy\n  answer: $.a\n"), "q")
	var re *run.RetryableError
	if !errors.As(err, &re) || re.RetryAfter.Seconds() != 7 || re.Status != 429 {
		t.Errorf("429: %v", err)
	}
	c := agentFor("  url: " + s.URL + "/denied\n  answer: $.a\n")
	_, err = ask(c, "q")
	var ae *custom.AuthError
	if !errors.As(err, &ae) {
		t.Errorf("403: %v", err)
	}
	if ch := c.Doctor(ctx); ch[0].OK || ch[0].Code != "auth" || len(ch) != 1 {
		t.Errorf("doctor on 403: %+v", ch)
	}
	c = agentFor("  url: " + s.URL + "/wrong\n  answer: $.answer\n")
	if _, err = ask(c, "q"); err == nil || !strings.Contains(err.Error(), `{"output":{"text":"12"}}`) {
		t.Errorf("wrong path should show the reply: %v", err)
	}
	if ch := c.Doctor(ctx); ch[0].Code != "config" {
		t.Errorf("doctor on a wrong path: %+v", ch)
	}
	if got, err := ask(agentFor("  url: "+s.URL+"/text\n"), "q"); err != nil || got != "Revenue was 12." {
		t.Errorf("text reply: %q %v", got, err)
	}
	if got, err := ask(agentFor("  url: "+s.URL+"/get?q={{question}}\n  method: GET\n  answer: $.answer\n"), "a&b c"); err != nil || got != "a&b c" {
		t.Errorf("GET: %q %v", got, err)
	}
}

func TestHTTPDebugLogRedacted(t *testing.T) {
	s := exampleServer(t, "secret-token-123")
	t.Setenv("CM_TEST_AGENT_TOKEN", "secret-token-123")
	var log bytes.Buffer
	HTTPEnv.HTTP = &http.Client{Transport: &httplog.Transport{W: &log, Base: http.DefaultTransport}}
	t.Cleanup(func() { HTTPEnv.HTTP = nil })
	ctx := context.Background()
	conn, err := Open(ctx, parseConfig(t, `version: 1
agent:
  kind: http
  url: `+s.URL+`/ask
  headers: { Authorization: "Bearer ${CM_TEST_AGENT_TOKEN}", X-Api-Key: "${CM_TEST_AGENT_TOKEN}" }
  answer: $.answer.text
sources: [auto]
engine: {demo: {}}
`))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := conn.Agent(ctx, nil)
	q := "Total revenue for Canada in fiscal 2026"
	r, err := a.Ask(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	out := log.String()
	for _, secret := range []string{"secret-token-123", q, r.Text} {
		if strings.Contains(out, secret) {
			t.Errorf("debug log has %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "/ask") {
		t.Fatalf("log:\n%s", out)
	}
}

// An HTTP agent is your own code, so a question whose connection drops
// after it was sent isn't sent again. The error says what happened.
func TestHTTPAgentDroppedConnection(t *testing.T) {
	a, err := exampleagent.New(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	d := &netxtest.Dropper{Next: a.Handler(""), Drops: 1}
	s := httptest.NewServer(d)
	t.Cleanup(s.Close)
	conn, err := Open(context.Background(), parseConfig(t, "version: 1\nagent:\n  kind: http\n  url: "+s.URL+"/ask\n  body: { question: \"{{question}}\" }\n  answer: $.answer.text\nsources: [auto]\nengine: {demo: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ask(t, conn, "How many orders were there in 2025?")
	if want := "The connection to the agent was cut off. This is usually the network. Run it again."; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if d.Seen() != 1 {
		t.Errorf("the question was sent %d times", d.Seen())
	}
}
