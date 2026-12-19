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
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/foundry/foundrytest"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/run"
)

func fakeFoundry(t *testing.T) *foundrytest.Server {
	t.Helper()
	f := foundrytest.New(t)
	old := FoundryEnv
	FoundryEnv.Tokens = entra.Static(foundrytest.Token)
	FoundryEnv.HTTP = f.Client()
	FoundryEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { FoundryEnv = old })
	return f
}

func foundryConn(t *testing.T, f *foundrytest.Server, agent string) *Conn {
	t.Helper()
	conn, err := Open(context.Background(), parseConfig(t, "version: 1\nagent:\n  kind: foundry\n  endpoint: "+f.URL+"\n"+agent+"sources: [auto]\nengine: {demo: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func ask(t *testing.T, conn *Conn, q string) (string, string, error) {
	t.Helper()
	a, err := conn.Agent(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.Ask(context.Background(), q)
	if err != nil {
		return "", "", err
	}
	return r.Text, r.Query, nil
}

func checkNamed(checks []Check, name string) *Check {
	for i := range checks {
		if checks[i].Name == name {
			return &checks[i]
		}
	}
	return nil
}

func TestFoundryPromptAgent(t *testing.T) {
	f := fakeFoundry(t)
	f.Answer = func(q string) foundrytest.Reply {
		return foundrytest.Reply{Text: "Revenue for Canada was $1,200,253.69.", Tools: []map[string]any{
			// The agent looks at the data first; the query that counts comes last.
			{"type": "code_interpreter_call", "id": "ci1", "code": "df.head()", "status": "completed"},
			{"type": "fabric_dataagent_preview_call", "call_id": "c1", "arguments": `{"query": "revenue for Canada"}`, "status": "completed"},
			{"type": "function_call", "call_id": "c2", "name": "run_sql", "arguments": `{"sql": "SELECT SUM(amount) FROM sales WHERE country = 'Canada'"}`, "status": "completed"},
		}}
	}
	conn := foundryConn(t, f, "  name: SalesAgent\n  version: \"2\"\n")
	text, query, err := ask(t, conn, "Total revenue for Canada in fiscal 2026")
	if err != nil {
		t.Fatal(err)
	}
	if text != "Revenue for Canada was $1,200,253.69." || !strings.HasPrefix(query, "SELECT SUM") {
		t.Fatalf("reply: %q %q", text, query)
	}
	if len(f.Asked) != 1 || f.Asked[0].Route != "prompt" || f.Asked[0].Version != "2" || f.Asked[0].Question != "Total revenue for Canada in fiscal 2026" {
		t.Fatalf("asked: %+v", f.Asked)
	}
	checks := conn.Doctor(context.Background())
	found := checkNamed(checks, "Agent found")
	if found == nil || !found.OK || !strings.Contains(found.Detail, "prompt agent, latest version 3") || found.Note != FabricToolWorks {
		t.Fatalf("agent found: %+v", checks)
	}
	if c := checkNamed(checks, "Version 2"); c == nil || !c.OK {
		t.Errorf("version: %+v", checks)
	}
	if c := checkNamed(checks, "Model deployment gpt-main"); c == nil || !c.OK || !strings.Contains(c.Detail, "GlobalStandard, capacity 100") {
		t.Errorf("deployment: %+v", checks)
	}
	if c := checkNamed(checks, "Agent answers"); c == nil || !c.OK {
		t.Errorf("answers: %+v", checks)
	}
	if c := checkNamed(checks, "Right answers from"); c == nil || c.Detail != "engine: demo (the built-in sample data)" {
		t.Errorf("data: %+v", checks)
	}
	if c := foundryConn(t, f, "  name: SalesAgent\n  version: \"9\"\n").Doctor(context.Background()); checkNamed(c, "Version 9").Code != "config" {
		t.Errorf("missing version: %+v", c)
	}
}

func TestFoundryRoutes(t *testing.T) {
	f := fakeFoundry(t)
	ctx := context.Background()
	// A hosted agent is asked at its own endpoint.
	conn := foundryConn(t, f, "  name: SalesHosted\n")
	if text, _, err := ask(t, conn, "q1"); err != nil || text != "You asked: q1" {
		t.Fatalf("hosted: %q %v", text, err)
	}
	if f.Asked[0].Route != "hosted" {
		t.Fatalf("route: %+v", f.Asked)
	}
	checks := conn.Doctor(ctx)
	if c := checkNamed(checks, "Agent found"); c == nil || !strings.Contains(c.Detail, "hosted agent") {
		t.Errorf("hosted doctor: %+v", checks)
	}
	if checkNamed(checks, "Model deployment gpt-main") != nil {
		t.Errorf("a hosted agent has no model to check: %+v", checks)
	}
	if c := foundryConn(t, f, "  name: SalesHosted\n  version: \"2\"\n").Doctor(ctx); !checkNamed(c, "Version 2").Warn {
		t.Errorf("hosted version: %+v", c)
	}

	// Invocations: any JSON in and out.
	conn = foundryConn(t, f, "  name: SalesHosted\n  protocol: invocations\n  body: { message: \"{{question}}\" }\n  answer: $.reply.text\n  query: $.trace.sql\n  dialect: sql\n")
	text, query, err := ask(t, conn, "q2")
	if err != nil || text != "You asked: q2" || query != "SELECT 1" {
		t.Fatalf("invocations: %q %q %v", text, query, err)
	}
	if c := foundryConn(t, f, "  name: SalesAgent\n  protocol: invocations\n  body: { message: \"{{question}}\" }\n").Doctor(ctx); checkNamed(c, "Protocol") == nil {
		t.Errorf("invocations on a prompt agent: %+v", c)
	}

	// A published application.
	conn = foundryConn(t, f, "  application: sales-app\n")
	if text, _, err := ask(t, conn, "q3"); err != nil || text != "You asked: q3" {
		t.Fatalf("application: %q %v", text, err)
	}
	if last := f.Asked[len(f.Asked)-1]; last.Route != "application" {
		t.Fatalf("route: %+v", last)
	}
	if c := conn.Doctor(ctx); !checkNamed(c, "Agent application").OK || !checkNamed(c, "Agent answers").OK {
		t.Errorf("application doctor: %+v", c)
	}
}

func TestFoundryReplies(t *testing.T) {
	f := fakeFoundry(t)
	conn := foundryConn(t, f, "  name: SalesAgent\n")
	f.Background = true
	if text, _, err := ask(t, conn, "queued"); err != nil || text != "You asked: queued" {
		t.Fatalf("background: %q %v", text, err)
	}
	f.Background, f.Stream = false, true
	if text, _, err := ask(t, conn, "a streamed question"); err != nil || text != "You asked: a streamed question" {
		t.Fatalf("stream: %q %v", text, err)
	}
	f.Stream = false
	f.Answer = func(q string) foundrytest.Reply {
		return foundrytest.Reply{Tools: []map[string]any{{"type": "code_interpreter_call", "code": "print(1)", "status": "completed"}}, Status: "incomplete"}
	}
	if _, _, err := ask(t, conn, "q"); err == nil || !strings.Contains(err.Error(), "incomplete (max_output_tokens)") {
		t.Errorf("incomplete: %v", err)
	}
	f.Answer = func(q string) foundrytest.Reply { return foundrytest.Reply{Status: "failed"} }
	var re *run.RetryableError
	if _, _, err := ask(t, conn, "q"); !errors.As(err, &re) {
		t.Errorf("failed with server_error should be retried: %v", err)
	}
	f.Answer = nil
	f.Throttle = 1
	_, _, err := ask(t, conn, "q")
	if !errors.As(err, &re) || re.RetryAfter != 3*time.Second || !strings.Contains(err.Error(), "rate_limit_exceeded") {
		t.Errorf("429: %v", err)
	}
	if text, _, err := ask(t, conn, "q"); err != nil || text != "You asked: q" {
		t.Errorf("after the 429: %q %v", text, err)
	}
}

func TestFoundryDoctorProblems(t *testing.T) {
	f := fakeFoundry(t)
	ctx := context.Background()
	f.DenyRead = true
	c := foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx)
	if !checkNamed(c, "Agent found").Warn || !checkNamed(c, "Agent answers").OK {
		t.Errorf("can ask but not read: %+v", c)
	}
	f.DenyRead, f.Deny = false, true
	c = foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx)
	if a := checkNamed(c, "Agent answers"); a == nil || a.Code != "permission" || !strings.Contains(a.Fix, "Foundry User") {
		t.Errorf("denied: %+v", c)
	}
	f.Deny, f.NoDeployment = false, true
	c = foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx)
	if d := checkNamed(c, "Model deployment gpt-main"); d == nil || d.Code != "config" {
		t.Errorf("no deployment: %+v", c)
	}
	f.NoDeployment = false
	c = foundryConn(t, f, "  name: Nobody\n").Doctor(ctx)
	if a := checkNamed(c, "Agent found"); a == nil || a.Code != "config" || checkNamed(c, "Agent answers") != nil {
		t.Errorf("no such agent: %+v", c)
	}
	FoundryEnv.Tokens = entra.Static("wrong")
	c = foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx)
	if a := checkNamed(c, "Agent found"); a == nil || a.Code != "auth" {
		t.Errorf("wrong token: %+v", c)
	}
}

func TestFoundryConfig(t *testing.T) {
	ctx := context.Background()
	t.Setenv("FOUNDRY_PROJECT_ENDPOINT", "")
	base := "version: 1\nagent:\n  kind: foundry\n"
	ep := "  endpoint: https://r.services.ai.azure.com/api/projects/p\n"
	cases := map[string]string{
		"  name: a\n": "agent.endpoint is missing",
		"  endpoint: http://r.services.ai.azure.com/api/projects/p\n  name: a\n": "isn't an https address",
		"  endpoint: https://r.services.ai.azure.com/\n  name: a\n":              "isn't a project endpoint",
		ep:                                   "agent.name is missing",
		ep + "  name: a\n  application: b\n": "both a name and an application",
		ep + "  application: b\n  protocol: invocations\n":          "Responses protocol",
		ep + "  name: a\n  protocol: grpc\n":                        "agent.protocol",
		ep + "  name: a\n  protocol: invocations\n  body: {a: b}\n": "doesn't put the question anywhere",
		ep + "  name: a\n  answer: x\n":                             "should start with $",
	}
	for extra, want := range cases {
		_, err := Open(ctx, parseConfig(t, base+extra+"sources: [{file: q.csv}]\n"))
		var ce *config.Error
		if err == nil || !errors.As(err, &ce) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", extra, err, want)
		}
	}
	t.Setenv("FOUNDRY_PROJECT_ENDPOINT", "https://r.services.ai.azure.com/api/projects/p/")
	FoundryEnv.Tokens = entra.Static("x")
	t.Cleanup(func() { FoundryEnv.Tokens = nil })
	conn, err := Open(ctx, parseConfig(t, base+"  name: a\nsources: [{file: q.csv}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := conn.Agent(ctx, nil)
	if info, _ := a.Describe(ctx); info.Location != "https://r.services.ai.azure.com/api/projects/p" || info.Kind != "foundry" {
		t.Errorf("describe: %+v", info)
	}
}

func TestFoundryDebugLogRedacted(t *testing.T) {
	f := fakeFoundry(t)
	var log bytes.Buffer
	FoundryEnv.HTTP = &http.Client{Transport: &httplog.Transport{W: &log, Base: f.Client().Transport}}
	f.Answer = func(q string) foundrytest.Reply { return foundrytest.Reply{Text: "Revenue was 4242424."} }
	conn := foundryConn(t, f, "  name: SalesAgent\n")
	q := "Total revenue for Canada in fiscal 2026"
	if _, _, err := ask(t, conn, q); err != nil {
		t.Fatal(err)
	}
	out := log.String()
	for _, secret := range []string{foundrytest.Token, q, "4242424"} {
		if strings.Contains(out, secret) {
			t.Errorf("debug log has %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "/openai/v1/responses") {
		t.Fatalf("log:\n%s", out)
	}
}

// TestFoundryLive asks a real Foundry agent. It runs only with
// CM_LIVE_FOUNDRY=1, FOUNDRY_PROJECT_ENDPOINT, CM_FOUNDRY_AGENT (or
// CM_FOUNDRY_APPLICATION), and a service principal in AZURE_TENANT_ID,
// AZURE_CLIENT_ID and AZURE_CLIENT_SECRET with the Foundry User role.
func TestFoundryLive(t *testing.T) {
	if os.Getenv("CM_LIVE_FOUNDRY") != "1" {
		t.Skip("set CM_LIVE_FOUNDRY=1 to run against a real project")
	}
	agent := fmt.Sprintf("  name: %q\n", os.Getenv("CM_FOUNDRY_AGENT"))
	if app := os.Getenv("CM_FOUNDRY_APPLICATION"); app != "" {
		agent = fmt.Sprintf("  application: %q\n", app)
	}
	// CM_FOUNDRY_AUTH picks the sign-in: env (the default, for CI), user
	// for a browser sign-in, or azure-cli.
	method := os.Getenv("CM_FOUNDRY_AUTH")
	if method == "" {
		method = "env"
	}
	cfg := parseConfig(t, "version: 1\nagent:\n  kind: foundry\n"+agent+"sources: [auto]\nengine: {demo: {}}\nauth:\n  method: "+method+"\n")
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
	text, query, err := ask(t, conn, "What was total revenue in fiscal 2026?")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("answer: %s\nquery: %s", text, query)
}

func TestFoundryStore(t *testing.T) {
	ctx := context.Background()

	// Every question says store: false, and nothing is left behind.
	f := fakeFoundry(t)
	conn := foundryConn(t, f, "  name: SalesAgent\n")
	if _, _, err := ask(t, conn, "q1"); err != nil {
		t.Fatal(err)
	}
	if v, ok := f.Asked[0].Body["store"]; !ok || v != false {
		t.Fatalf("store should be false: %+v", f.Asked[0].Body)
	}
	if checkNamed(conn.Doctor(ctx), "Test answers kept") != nil || conn.LeftBehind() != "" {
		t.Fatal("nothing should be kept")
	}

	// A route that turns store down is asked once more without it, and
	// later questions don't send it at all.
	f = fakeFoundry(t)
	f.RejectStore = true
	conn = foundryConn(t, f, "  application: sales-app\n")
	for _, q := range []string{"q1", "q2", "q3"} {
		if text, _, err := ask(t, conn, q); err != nil || text != "You asked: "+q {
			t.Fatalf("%q %v", text, err)
		}
	}
	if f.StoreRefused != 1 || len(f.Asked) != 3 {
		t.Fatalf("refused %d times, asked %d", f.StoreRefused, len(f.Asked))
	}
	for _, a := range f.Asked {
		if _, ok := a.Body["store"]; ok {
			t.Fatalf("store sent again: %+v", a.Body)
		}
	}
	if conn.LeftBehind() != KeptAnswersNote {
		t.Fatalf("left behind: %q", conn.LeftBehind())
	}
	f = fakeFoundry(t)
	f.RejectStore = true
	c := checkNamed(foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx), "Test answers kept")
	if c == nil || !c.Warn || c.Detail != "This agent keeps each test answer in your project for up to 60 days." {
		t.Fatalf("doctor: %+v", c)
	}

	// An answer Foundry says it stored anyway counts as kept too.
	f = fakeFoundry(t)
	f.IgnoreStore = true
	conn = foundryConn(t, f, "  name: SalesAgent\n")
	if _, _, err := ask(t, conn, "q1"); err != nil {
		t.Fatal(err)
	}
	if f.StoreRefused != 0 || conn.LeftBehind() != KeptAnswersNote {
		t.Fatalf("stored anyway: %d %q", f.StoreRefused, conn.LeftBehind())
	}
}

func TestFoundryRetiredAndUnsupported(t *testing.T) {
	ctx := context.Background()
	f := fakeFoundry(t)
	checks := foundryConn(t, f, "  name: "+foundrytest.WorkflowAgent+"\n").Doctor(ctx)
	if c := checkNamed(checks, "Agent kind"); c == nil || !c.Warn || !strings.Contains(c.Detail, "retired on December 1, 2026") {
		t.Fatalf("workflow: %+v", checks)
	}

	// The Fabric data agent tool: what doctor says depends on whether the
	// agent still answers.
	f.Answer = func(q string) foundrytest.Reply { return foundrytest.Reply{Status: "failed"} }
	checks = foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx)
	if c := checkNamed(checks, "Agent found"); c == nil || c.Note != FabricToolFailing || strings.Contains(c.Note, "scheduled") {
		t.Fatalf("fabric tool: %+v", checks)
	}
}

func isResponses(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/responses")
}

// A question whose connection drops is sent again when the agent's tools
// only read: the fake drops the first two, and the third is answered.
func TestFoundryDroppedConnectionIsRetried(t *testing.T) {
	f := fakeFoundry(t)
	f.Drops.Set(2, isResponses)
	conn := foundryConn(t, f, "  name: "+foundrytest.Agent+"\n")
	text, _, err := ask(t, conn, "How many orders?")
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	if text == "" || f.Drops.Dropped() != 2 || len(f.Asked) != 1 {
		t.Errorf("text %q, dropped %d, answered %d", text, f.Drops.Dropped(), len(f.Asked))
	}

	// Reads are retried too.
	f.Drops.Set(1, func(r *http.Request) bool { return r.Method == http.MethodGet })
	if checks := conn.Doctor(context.Background()); checkNamed(checks, "Agent found") == nil || !checkNamed(checks, "Agent found").OK {
		t.Errorf("reading the agent after a dropped connection: %+v", checks)
	}
}

// With a tool that can change things outside Foundry, a question that may
// have been sent isn't sent again, and the error says so plainly.
func TestFoundryDroppedConnectionNotRepeatedForWritingTools(t *testing.T) {
	f := fakeFoundry(t)
	f.PromptTools = []string{"code_interpreter", "openapi"}
	f.Drops.Set(1, isResponses)
	conn := foundryConn(t, f, "  name: "+foundrytest.Agent+"\n")
	_, _, err := ask(t, conn, "How many orders?")
	want := "The connection to Foundry was cut off. This is usually the network. Run it again."
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if f.Drops.Dropped() != 1 || len(f.Asked) != 0 {
		t.Errorf("sent again: dropped %d, answered %d", f.Drops.Dropped(), len(f.Asked))
	}
	if s := fmt.Sprintf("%+v", err); !strings.Contains(s, want) || s == want {
		t.Errorf("--debug shows no raw error: %s", s)
	}
}

type refusedTokens struct{ err error }

func (r refusedTokens) Token(context.Context, string) (string, error) { return "", r.err }

// TestFoundryDoctorPersonalAccount: doctor names the fix when Microsoft
// turns away a personal account, and when sign-in times out on the shared
// endpoint.
func TestFoundryDoctorPersonalAccount(t *testing.T) {
	f := fakeFoundry(t)
	ctx := context.Background()
	refusal := errors.New("AADSTS500200: User account 'person@outlook.com' is a personal Microsoft account.")
	for name, err := range map[string]error{
		"refused":   &entra.AuthError{Method: "user", Tenant: entra.SharedTenant, Err: refusal},
		"timed out": &entra.TimeoutError{After: 10 * time.Minute, Shared: true},
	} {
		FoundryEnv.Tokens = refusedTokens{err}
		c := checkNamed(foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx), "Signed in to Microsoft Entra ID")
		if c == nil || c.OK || c.Code != "auth" || !strings.Contains(c.Fix, entra.TenantFix) || !strings.Contains(c.Fix, "Tenant ID") {
			t.Errorf("%s: %+v", name, c)
		}
	}
	FoundryEnv.Tokens = refusedTokens{&entra.AuthError{Method: "user", Tenant: "tid1",
		Err: errors.New("AADSTS50020: User account 'person@outlook.com' from identity provider 'live.com' does not exist in tenant 'Contoso'.")}}
	c := checkNamed(foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx), "Signed in to Microsoft Entra ID")
	if c == nil || c.OK || !strings.Contains(c.Detail, "isn't in the directory tid1") || strings.Contains(c.Fix, "--tenant") {
		t.Errorf("not in tenant: %+v", c)
	}
	FoundryEnv.Tokens = refusedTokens{&entra.TimeoutError{After: 10 * time.Minute}}
	c = checkNamed(foundryConn(t, f, "  name: SalesAgent\n").Doctor(ctx), "Signed in to Microsoft Entra ID")
	if c == nil || strings.Contains(c.Fix, "--tenant") {
		t.Errorf("timeout with a tenant named: %+v", c)
	}
}

type countedTokens struct {
	n   int
	err error
}

func (c *countedTokens) Token(context.Context, string) (string, error) { c.n++; return "", c.err }

// TestFoundrySignsInBeforeAsking: run signs in once, before the first
// question, so a question's time limit can't cut the sign-in short.
func TestFoundrySignsInBeforeAsking(t *testing.T) {
	f := fakeFoundry(t)
	tok := &countedTokens{err: &entra.TimeoutError{After: time.Minute}}
	FoundryEnv.Tokens = tok
	conn := foundryConn(t, f, "  name: SalesAgent\n")
	if _, err := conn.Agent(context.Background(), nil); err == nil || tok.n != 1 {
		t.Fatalf("got %v after %d sign-ins", err, tok.n)
	}
}
