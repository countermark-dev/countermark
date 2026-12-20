// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/snowflake/snowflaketest"
)

func openCortexAgentTest(t *testing.T, f *snowflaketest.Server, extra string) *Conn {
	t.Helper()
	cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: cortex-agent\n  workspace: " + f.URL + "\n  name: " + snowflaketest.AgentName +
		"\n  warehouse: " + snowflaketest.Warehouse + "\n" + extra))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestCortexAgentEndToEnd(t *testing.T) {
	f := fakeCortex(t)
	ctx := context.Background()
	conn := openCortexAgentTest(t, f, "sources:\n  - auto\n")
	if conn.Label != "Snowflake Cortex Agent" || conn.AskNote != CortexAgentCostNote {
		t.Fatalf("conn: %+v", conn)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range srcs {
		names = append(names, s.(interface{ Name() string }).Name())
	}
	got := strings.Join(names, ", ")
	for _, want := range []string{"verified-queries:" + snowflaketest.View, "semantic-view:" + snowflaketest.View, "semantic-view:" + snowflaketest.FinanceView} {
		if !strings.Contains(got, want) {
			t.Errorf("sources %s: no %s", got, want)
		}
	}
	out := genTests(t, conn, srcs, 30)
	// The agent ran its SQL and answered: the answer is scored as given.
	f.AgentAnswer = func(q string) snowflaketest.AgentReply {
		return snowflaketest.AgentReply{Text: "Revenue was 4,242.", SQL: "SELECT 4242 AS revenue", Ran: true}
	}
	agent, err := conn.Agent(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := agent.Describe(ctx)
	if info.Kind != "cortex-agent" || info.Name != snowflaketest.AgentName || len(info.Sources) == 0 {
		t.Errorf("describe: %+v", info)
	}
	n := len(f.Statements)
	r, err := agent.Ask(ctx, out.Tests[0].Question)
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "Revenue was 4,242." || r.Query != "SELECT 4242 AS revenue" || r.Rows != nil || len(f.Statements) != n {
		t.Fatalf("an answered question isn't rerun: %+v, %d statements", r, len(f.Statements)-n)
	}
	if f.AgentAsked[0] != out.Tests[0].Question {
		t.Errorf("asked: %v", f.AgentAsked)
	}

	// SQL without an answer is run once, by the Analyst rule.
	f.AgentAnswer = func(q string) snowflaketest.AgentReply { return snowflaketest.AgentReply{SQL: "SELECT 1 AS v"} }
	r, err = agent.Ask(ctx, "q")
	if err != nil || r.Rows == nil || len(f.Statements) != n+1 {
		t.Fatalf("SQL only: %+v %v", r, err)
	}
	f.AgentAnswer = func(q string) snowflaketest.AgentReply { return snowflaketest.AgentReply{SQL: "DELETE FROM orders"} }
	if r, err = agent.Ask(ctx, "q"); err != nil || !strings.Contains(r.Text, "isn't a SELECT") || len(f.Statements) != n+1 {
		t.Fatalf("not a SELECT: %+v %v", r, err)
	}
	f.AgentAnswer = func(q string) snowflaketest.AgentReply {
		return snowflaketest.AgentReply{Warnings: []string{"TOOL_NOT_ACCESSIBLE: Analyst1 (cortex_analyst_text_to_sql)"}}
	}
	if r, err = agent.Ask(ctx, "q"); err != nil || !strings.Contains(r.Text, "TOOL_NOT_ACCESSIBLE") {
		t.Fatalf("no answer: %+v %v", r, err)
	}
}

func TestCortexAgentDoctor(t *testing.T) {
	f := fakeCortex(t)
	ctx := context.Background()
	checks := openCortexAgentTest(t, f, "sources: [auto]\n").Doctor(ctx)
	found := checkNamed(checks, "Agent found")
	if found == nil || !found.OK || !strings.Contains(found.Detail, "Analyst1 (cortex_analyst_text_to_sql), Analyst2 (cortex_analyst_text_to_sql), Search1 (cortex_search)") {
		t.Fatalf("agent: %+v", checks)
	}
	if c := checkNamed(checks, "Tool Analyst1"); c == nil || !c.OK || !strings.Contains(c.Detail, "runs SQL on COMPUTE_WH") {
		t.Errorf("tool 1: %+v", checks)
	}
	if c := checkNamed(checks, "Tool Analyst2"); c == nil || !c.Warn {
		t.Errorf("tool 2 has no warehouse: %+v", checks)
	}
	if c := checkNamed(checks, "Cortex Agents allowed"); c == nil || !c.OK {
		t.Errorf("roles: %+v", checks)
	}
	if checkNamed(checks, "Semantic view "+snowflaketest.FinanceView) == nil {
		t.Errorf("views: %+v", checks)
	}

	f.AgentUserOnly = true
	c := checkNamed(openCortexAgentTest(t, f, "sources: [auto]\n").Doctor(ctx), "Cortex Agents allowed")
	if c == nil || c.Code != "permission" || !strings.Contains(c.Fix, "CORTEX_ANALYST_USER") {
		t.Errorf("agent user only: %+v", c)
	}
	f.AgentUserOnly, f.NoCortexRole = false, true
	checks = openCortexAgentTest(t, f, "sources: [auto]\n").Doctor(ctx)
	if c := checkNamed(checks, "Agent found"); c == nil || c.Code != "permission" || !strings.Contains(c.Fix, "GRANT USAGE ON AGENT") {
		t.Errorf("no role: %+v", checks)
	}
	f.NoCortexRole, f.HideSpec = false, true
	checks = openCortexAgentTest(t, f, "sources: [auto]\n").Doctor(ctx)
	if c := checkNamed(checks, "Agent found"); c == nil || !c.Warn || !strings.Contains(c.Fix, "semantic_view") {
		t.Errorf("hidden spec with auto: %+v", checks)
	}
	checks = openCortexAgentTest(t, f, "sources:\n  - semantic_view: "+snowflaketest.View+"\n").Doctor(ctx)
	if c := checkNamed(checks, "Agent found"); c == nil || !c.OK || !strings.Contains(c.Detail, "can't be read") {
		t.Errorf("hidden spec, sources by hand: %+v", checks)
	}
}

func TestCortexAgentConfig(t *testing.T) {
	ctx := context.Background()
	for extra, want := range map[string]string{
		"":                      "agent.name is missing",
		"  name: SALES.AGENT\n": "isn't DATABASE.SCHEMA.AGENT",
		"  name: A.B.C\n":       "agent.account is missing",
		"  name: A.B.C\n  account: a-b\nsources: [{model: x}]\n": "semantic views, not models",
		"  name: A.B.C\n  account: a-b\nsources: [{space: x}]\n": "a Cortex Agent can't use a space source",
	} {
		cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: cortex-agent\n" + extra))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("SNOWFLAKE_ACCOUNT", "")
		_, err = Open(ctx, cfg)
		var ce *config.Error
		if !errors.As(err, &ce) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", extra, err, want)
		}
	}
}

func TestCortexAgentDebugLogRedacted(t *testing.T) {
	f := fakeCortex(t)
	var log bytes.Buffer
	CortexEnv.HTTP = &http.Client{Transport: &httplog.Transport{W: &log, Base: f.Client().Transport}}
	conn := openCortexAgentTest(t, f, "sources: [auto]\n")
	f.AgentAnswer = func(q string) snowflaketest.AgentReply {
		return snowflaketest.AgentReply{Text: "Revenue was 4242424 in Germany.", SQL: "SELECT 'Germany' AS c", Ran: true}
	}
	ctx := context.Background()
	a, _ := conn.Agent(ctx, nil)
	q := "What was revenue in Germany last year?"
	if _, err := a.Ask(ctx, q); err != nil {
		t.Fatal(err)
	}
	s := log.String()
	for _, secret := range []string{snowflaketest.Token, "Germany", "4242424", q} {
		if strings.Contains(s, secret) {
			t.Errorf("debug log has %q", secret)
		}
	}
	if !strings.Contains(s, "/agents/SALES_AGENT:run") {
		t.Fatalf("log:\n%s", s)
	}
}

// TestCortexAgentLive asks a real Cortex Agent. It runs only with
// CM_LIVE_SNOWFLAKE=1, SNOWFLAKE_ACCOUNT, CM_CORTEX_AGENT (DB.SCHEMA.AGENT),
// SNOWFLAKE_WAREHOUSE, and SNOWFLAKE_TOKEN or SNOWFLAKE_USER with
// SNOWFLAKE_PRIVATE_KEY_PATH.
func TestCortexAgentLive(t *testing.T) {
	if os.Getenv("CM_LIVE_SNOWFLAKE") != "1" || os.Getenv("CM_CORTEX_AGENT") == "" {
		t.Skip("set CM_LIVE_SNOWFLAKE=1 and CM_CORTEX_AGENT to run against a real agent")
	}
	cfg, err := config.Parse([]byte(fmt.Sprintf("version: 1\nagent:\n  kind: cortex-agent\n  name: %q\nsources: [auto]\nauth:\n  method: env\n", os.Getenv("CM_CORTEX_AGENT"))))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range conn.Doctor(ctx) {
		t.Logf("%v %s: %s %s", c.OK, c.Name, c.Detail, c.Fix)
		if !c.OK && !c.Warn {
			t.Errorf("doctor: %s failed", c.Name)
		}
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := genTests(t, conn, srcs, 5)
	a, err := conn.Agent(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.Ask(ctx, out.Tests[0].Question)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("question: %s\nanswer: %s\nsql: %s", out.Tests[0].Question, r.Text, r.Query)
}

// An agent run whose connection drops is sent again when every tool only
// reads, and not when a custom tool could run a stored procedure.
func TestCortexAgentDroppedConnection(t *testing.T) {
	isRun := func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, ":run") }
	for _, custom := range []bool{false, true} {
		f := fakeCortex(t)
		f.CustomTool = custom
		conn := openCortexAgentTest(t, f, "sources:\n  - auto\n")
		if _, err := conn.TruthSources(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.Drops.Set(1, isRun)
		_, _, err := ask(t, conn, "How many orders were there in 2025?")
		switch {
		case !custom && (err != nil || len(f.AgentAsked) != 1):
			t.Errorf("read-only tools: %v, asked %d", err, len(f.AgentAsked))
		case custom && (err == nil || err.Error() != "The connection to Snowflake was cut off. This is usually the network. Run it again." || len(f.AgentAsked) != 0):
			t.Errorf("custom tool: %v, asked %d", err, len(f.AgentAsked))
		}
		if f.Drops.Dropped() != 1 {
			t.Errorf("custom %v: dropped %d", custom, f.Drops.Dropped())
		}
	}
}
