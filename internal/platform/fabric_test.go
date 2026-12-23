// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/fabric"
	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// fakeSQL answers the information schema and counts.
type fakeSQL struct{ queries []string }

func (f *fakeSQL) Close() error { return nil }

func (f *fakeSQL) Query(ctx context.Context, text string) (*model.ResultTable, error) {
	f.queries = append(f.queries, text)
	s := func(v string) model.Value { return model.Value{Text: v} }
	n := func(v float64) model.Value { return model.Value{Num: &v} }
	if strings.Contains(text, "INFORMATION_SCHEMA") {
		return &model.ResultTable{Columns: []string{"s", "t", "c", "d"}, Rows: [][]model.Value{
			{s("dbo"), s("returns"), s("ReturnID"), s("int")},
			{s("dbo"), s("returns"), s("OrderID"), s("bigint")},
			{s("dbo"), s("returns"), s("Amount"), s("decimal")},
		}}, nil
	}
	return &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{n(42)}}}, nil
}

func fakeFabric(t *testing.T) (*fabrictest.Server, *fakeSQL) {
	f := fabrictest.New(t)
	sqlr := &fakeSQL{}
	old := FabricEnv
	FabricEnv.FabricURL, FabricEnv.PowerBIURL, FabricEnv.HTTP = f.URL, f.URL, f.Client()
	FabricEnv.Tokens = entra.Static(f.Token)
	FabricEnv.Sleep = func(ctx context.Context, d time.Duration) error { return nil }
	FabricEnv.OpenSQL = func(host, db string) (fabric.Runner, error) {
		if host != "abc123.datawarehouse.fabric.microsoft.com" || db != "SalesLH" {
			t.Errorf("connected to %s/%s", host, db)
		}
		return sqlr, nil
	}
	t.Cleanup(func() { FabricEnv = old })
	return f, sqlr
}

func fabricConfig(t *testing.T, extra string) *config.Config {
	cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: fabric\n  workspace: Sales Analytics\n  name: Sales Agent\n" + extra))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestFabricEndToEnd(t *testing.T) {
	f, sqlr := fakeFabric(t)
	f.Answer = func(q string) string { return "It was 12." }
	ctx := context.Background()
	conn, err := Open(ctx, fabricConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if conn.AskNote != FabricCostNote {
		t.Fatal("no cost note")
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range srcs {
		names = append(names, s.(interface{ Name() string }).Name())
	}
	if strings.Join(names, ",") != "example-queries:Sales Agent,semantic-model:Sales Model,table:SalesLH,table:Logs" {
		t.Fatalf("sources %v", names)
	}
	now := time.Date(2027, 2, 3, 0, 0, 0, 0, time.UTC)
	out, err := gen.Generate(ctx, gen.Input{Sources: srcs, Engine: conn.Engine, ComputedBy: conn.ComputedBy, Now: now,
		Tolerance: score.DefaultTolerance, Options: model.GenOptions{Max: 200, Phrasings: 1, Seed: 7, Now: now}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failed) != 0 {
		for _, fl := range out.Failed {
			t.Errorf("failed %q: %v\n%s", fl.Test.Question, fl.Err, fl.Test.QueryText)
		}
		t.FailNow()
	}
	grades := map[model.Grade]int{}
	kinds := map[string]int{}
	for _, tt := range out.Tests {
		grades[tt.Grade]++
		kinds[tt.Kind]++
		if tt.Expected.IsZero() {
			t.Fatalf("no answer for %q", tt.Question)
		}
	}
	if grades[model.GradeA] < 20 || grades[model.GradeC] == 0 || kinds["example"] != 3 || kinds["fiscal"] == 0 {
		t.Fatalf("grades %v kinds %v", grades, kinds)
	}
	// Fiscal questions use the model's own values, and text columns are quoted.
	var sawFiscal bool
	for _, tt := range out.Tests {
		if tt.Kind == "fiscal" {
			sawFiscal = true
			if !strings.Contains(tt.QueryText, `'Date'[Fiscal Year] = "FY`) || !strings.Contains(tt.QueryText, `'Date'[Fiscal Quarter] = "FQ`) {
				t.Fatalf("fiscal query %s", tt.QueryText)
			}
		}
	}
	if !sawFiscal {
		t.Fatal("no fiscal questions")
	}
	// Batching keeps executeQueries calls far below one per question.
	if len(f.DAXCalls) > len(out.Tests)/3 {
		t.Fatalf("%d DAX calls for %d tests", len(f.DAXCalls), len(out.Tests))
	}
	var sqlCounts int
	for _, q := range sqlr.queries {
		if strings.HasPrefix(q, "SELECT COUNT") {
			sqlCounts++
		}
	}
	if sqlCounts == 0 {
		t.Fatal("no table questions ran on the SQL endpoint")
	}

	agent, err := conn.Agent(ctx, out.Tests)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := agent.Describe(ctx)
	if info.Name != "Sales Agent" || info.Location != "Sales Analytics" || len(info.Sources) != 3 {
		t.Fatalf("%+v", info)
	}
	r, err := agent.Ask(ctx, out.Tests[0].Question)
	if err != nil || r.Text != "It was 12." {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestFabricDoctor(t *testing.T) {
	f, _ := fakeFabric(t)
	ctx := context.Background()
	conn, err := Open(ctx, fabricConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	checks := conn.Doctor(ctx)
	for _, c := range checks {
		if !c.OK {
			t.Errorf("check %q failed: %s", c.Name, c.Detail)
		}
	}
	if len(checks) < 6 {
		t.Fatalf("%d checks", len(checks))
	}

	// No permission to read the agent definition: the check says which role.
	f.Deny["/v1/workspaces/"+fabrictest.Workspace+"/items/"+fabrictest.Agent+"/getDefinition"] = true
	conn, _ = Open(ctx, fabricConfig(t, ""))
	var found bool
	for _, c := range conn.Doctor(ctx) {
		if c.Name == "Agent definition readable" {
			found = true
			if c.OK || c.Code != "permission" || !strings.Contains(c.Fix, "Contributor") {
				t.Fatalf("%+v", c)
			}
		}
	}
	if !found {
		t.Fatal("no definition check")
	}

	// DAX calls refused: the check names the tenant setting.
	delete(f.Deny, "/v1/workspaces/"+fabrictest.Workspace+"/items/"+fabrictest.Agent+"/getDefinition")
	f.Deny["/v1.0/myorg/groups/"+fabrictest.Workspace+"/datasets/"+fabrictest.Model+"/executeQueries"] = true
	conn, _ = Open(ctx, fabricConfig(t, ""))
	found = false
	for _, c := range conn.Doctor(ctx) {
		if strings.HasSuffix(c.Name, "answers DAX queries") {
			found = true
			if c.OK || !strings.Contains(c.Fix, "Dataset Execute Queries REST API") || !strings.Contains(c.Fix, "Read and Build") {
				t.Fatalf("%+v", c)
			}
		}
	}
	if !found {
		t.Fatal("no DAX check")
	}
}

func TestFabricConfig(t *testing.T) {
	fakeFabric(t)
	ctx := context.Background()
	cfg := fabricConfig(t, "sources:\n  - model: Finance Model\n    fiscal_start_month: 7\n  - tables: SalesLH\n  - file: q.csv\n")
	conn, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range srcs {
		names = append(names, s.(interface{ Name() string }).Name())
	}
	if strings.Join(names, ",") != "semantic-model:Finance Model,table:SalesLH,file:q.csv" {
		t.Fatalf("sources %v", names)
	}
	for _, bad := range []string{
		"sources:\n  - model: Nope\n",
		"sources:\n  - model: Finance Model\n    fiscal_start_month: 13\n",
		"sources:\n  - metric_view: x\n",
	} {
		conn, err := Open(ctx, fabricConfig(t, bad))
		if err == nil {
			_, err = conn.TruthSources(ctx)
		}
		if err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := Open(ctx, mustParse(t, "version: 1\nagent:\n  kind: fabric\n  name: x\n")); err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Fatalf("got %v", err)
	}
}

func mustParse(t *testing.T, s string) *config.Config {
	cfg, err := config.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestFabricLive runs against a real tenant when CM_LIVE_FABRIC=1. It needs:
// CM_FABRIC_WORKSPACE, CM_FABRIC_AGENT, and a sign-in (AZURE_TENANT_ID,
// AZURE_CLIENT_ID and AZURE_CLIENT_SECRET for auth.method env, or a cached
// user sign-in).
func TestFabricLive(t *testing.T) {
	if os.Getenv("CM_LIVE_FABRIC") != "1" {
		t.Skip("set CM_LIVE_FABRIC=1 to run against a real Fabric tenant")
	}
	method := os.Getenv("CM_FABRIC_AUTH")
	if method == "" {
		method = "env"
	}
	cfg := mustParse(t, "version: 1\nagent:\n  kind: fabric\n  workspace: "+os.Getenv("CM_FABRIC_WORKSPACE")+"\n  name: "+os.Getenv("CM_FABRIC_AGENT")+"\nauth:\n  method: "+method+"\n")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	conn, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, c := range conn.Doctor(ctx) {
		t.Logf("%v %s: %s", c.OK, c.Name, c.Detail)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out, err := gen.Generate(ctx, gen.Input{Sources: srcs, Engine: conn.Engine, ComputedBy: conn.ComputedBy, Now: time.Now(),
		Tolerance: score.DefaultTolerance, Options: model.GenOptions{Max: 20, Phrasings: 1, Seed: 7, Now: time.Now()}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d tests, %d failed", len(out.Tests), len(out.Failed))
	if len(out.Tests) == 0 {
		t.Fatal("no tests")
	}
	agent, err := conn.Agent(ctx, out.Tests)
	if err != nil {
		t.Fatal(err)
	}
	r, err := agent.Ask(ctx, out.Tests[0].Question)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("asked %q, got %q", out.Tests[0].Question, r.Text)
}

func TestFabricViewerOnly(t *testing.T) {
	f, _ := fakeFabric(t)
	f.Deny["/v1/workspaces/"+fabrictest.Workspace+"/items/"+fabrictest.Agent+"/getDefinition"] = true
	ctx := context.Background()
	// Only auto: nothing to write questions from, and the error says why.
	conn, _ := Open(ctx, fabricConfig(t, ""))
	if _, err := conn.TruthSources(ctx); err == nil || !strings.Contains(err.Error(), "Contributor") {
		t.Fatalf("got %v", err)
	}
	// Sources listed by hand: the definition check is a warning, the rest passes.
	conn, _ = Open(ctx, fabricConfig(t, "sources:\n  - auto\n  - model: Sales Model\n"))
	srcs, err := conn.TruthSources(ctx)
	if err != nil || len(srcs) != 1 {
		t.Fatalf("%d sources, %v", len(srcs), err)
	}
	for _, c := range conn.Doctor(ctx) {
		if c.Name == "Agent definition readable" {
			if !c.Warn || !strings.Contains(c.Why, "Contributor") || !strings.Contains(c.Fix, "- model:") {
				t.Fatalf("%+v", c)
			}
		} else if !c.OK {
			t.Errorf("%s failed: %s", c.Name, c.Detail)
		}
	}
}

func TestFabricNoDiscovery(t *testing.T) {
	f, _ := fakeFabric(t)
	ctx := context.Background()
	conn, err := Open(ctx, fabricConfig(t, "  discovery: false\nsources:\n  - model: Sales Model\n    measures: [Revenue, Orders]\n"))
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil || len(srcs) != 1 {
		t.Fatalf("%d sources, %v", len(srcs), err)
	}
	for _, q := range f.DAXCalls {
		if strings.Contains(q, "INFO.") {
			t.Errorf("used an INFO function: %s", q)
		}
	}
	for _, c := range conn.Doctor(ctx) {
		switch {
		case c.Name == "Agent definition readable":
			if !c.OK || !strings.Contains(c.Detail, "discovery is off") {
				t.Errorf("%+v", c)
			}
		case strings.HasSuffix(c.Name, " read") && strings.Contains(c.Name, "Sales Model"):
			if !c.OK || !strings.Contains(c.Detail, "2 measures named by hand") {
				t.Errorf("%+v", c)
			}
		case !c.OK:
			t.Errorf("%s failed: %s", c.Name, c.Detail)
		}
	}
	// No definition was asked for.
	// Without measures, the error says how to name them.
	conn, _ = Open(ctx, fabricConfig(t, "  discovery: false\nsources:\n  - model: Sales Model\n"))
	if _, err := conn.TruthSources(ctx); err == nil || !strings.Contains(err.Error(), "measures: [") {
		t.Fatalf("got %v", err)
	}
	// Nothing named at all: the error says discovery is off.
	conn, _ = Open(ctx, fabricConfig(t, "  discovery: false\n"))
	if _, err := conn.TruthSources(ctx); err == nil || !strings.Contains(err.Error(), "discovery") {
		t.Fatalf("got %v", err)
	}
}

// declining refuses the write scopes, like a person who said no at the prompt.
type declining struct{ token string }

func (d declining) Token(_ context.Context, scope string) (string, error) {
	if scope == entra.ScopeAgentDefinition || scope == entra.ScopeModelDefinition {
		return "", entra.ErrConsentDeclined
	}
	return d.token, nil
}

func TestFabricConsentDeclined(t *testing.T) {
	f, _ := fakeFabric(t)
	FabricEnv.Tokens = declining{f.Token}
	ctx := context.Background()
	conn, _ := Open(ctx, fabricConfig(t, "sources:\n  - auto\n  - model: Sales Model\n    measures: [Revenue]\n"))
	srcs, err := conn.TruthSources(ctx)
	if err != nil || len(srcs) != 1 {
		t.Fatalf("%d sources, %v", len(srcs), err)
	}
	for _, c := range conn.Doctor(ctx) {
		if c.Name == "Agent definition readable" && (!c.Warn || !strings.Contains(c.Detail, "you chose not to allow Item.ReadWrite.All")) {
			t.Errorf("%+v", c)
		}
	}
	m := ConsentMessage(entra.ScopeAgentDefinition)
	for _, want := range []string{"Item.ReadWrite.All", "Fabric requires them even to read", "Countermark never writes", ReadOnlyProof, "--source model="} {
		if !strings.Contains(m, want) {
			t.Errorf("message lacks %q: %s", want, m)
		}
	}
}

// refusing stands for a token source whose write scopes fail one way.
type refusing struct {
	token string
	err   error
}

func (r refusing) Token(_ context.Context, scope string) (string, error) {
	if scope == entra.ScopeAgentDefinition || scope == entra.ScopeModelDefinition {
		return "", r.err
	}
	return r.token, nil
}

// Without the write permission, doctor says why in plain words and run
// still asks the agent: only finding sources needs the definition.
func TestFabricWithoutWritePermission(t *testing.T) {
	f, _ := fakeFabric(t)
	ctx := context.Background()
	FabricEnv.Tokens = refusing{f.Token, entra.ErrWriteNotAsked}
	conn, err := Open(ctx, fabricConfig(t, "sources:\n  - auto\n"))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range conn.Doctor(ctx) {
		if c.Name == "Agent definition readable" {
			found = true
			if !c.Warn || !strings.Contains(c.Detail, "asks for that only with your OK") || !strings.Contains(c.Why, "never writes") || !strings.Contains(c.Fix, "agent.discovery: true") {
				t.Errorf("not asked: %+v", c)
			}
		}
	}
	if !found {
		t.Fatal("no agent definition check")
	}
	if _, err := conn.Agent(ctx, nil); err != nil {
		t.Fatalf("run can't ask the agent without its definition: %v", err)
	}
	_, err = conn.TruthSources(ctx)
	if err == nil || !strings.Contains(err.Error(), "Fabric requires the Item.ReadWrite.All permission to read it") {
		t.Fatalf("gen without sources: %v", err)
	}

	// A token without the scope: Fabric answers 403 InsufficientScopes, which
	// is about the sign-in, not the workspace role.
	f2, _ := fakeFabric(t)
	f2.WriteToken = "write-token"
	FabricEnv.Tokens = entra.Static(f2.Token)
	conn, _ = Open(ctx, fabricConfig(t, "sources:\n  - auto\n"))
	for _, c := range conn.Doctor(ctx) {
		if c.Name == "Agent definition readable" && (!strings.Contains(c.Detail, "doesn't include Item.ReadWrite.All") || strings.Contains(c.Why+c.Fix, "Contributor")) {
			t.Errorf("insufficient scopes: %+v", c)
		}
	}
}

// refusingModel refuses only the model definition scope, as when the
// agent's definition was readable but the model's write permission wasn't
// asked for or was refused.
type refusingModel struct {
	token string
	err   error
}

func (r refusingModel) Token(_ context.Context, scope string) (string, error) {
	if scope == entra.ScopeModelDefinition {
		return "", r.err
	}
	return r.token, nil
}

// The live test: a model's definition not read because the permission
// wasn't asked for. Doctor said "needs Contributor", which was wrong.
func TestFabricModelReadNotAsked(t *testing.T) {
	cases := []struct {
		err    error
		detail string
		fixHas string
	}{
		{entra.ErrWriteNotAsked, "asks for that only with your OK", "agent.discovery: true"},
		{entra.ErrConsentDeclined, "you chose not to allow", "measures: [Revenue, Orders]"},
	}
	for _, tc := range cases {
		f, _ := fakeFabric(t)
		FabricEnv.Tokens = refusingModel{f.Token, tc.err}
		conn, err := Open(context.Background(), fabricConfig(t, "sources:\n  - auto\n"))
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, c := range conn.Doctor(context.Background()) {
			if !strings.HasPrefix(c.Name, "Model ") || !strings.HasSuffix(c.Name, " read") {
				continue
			}
			found = true
			if !c.Warn || !strings.Contains(c.Detail, tc.detail) || !strings.Contains(c.Fix, tc.fixHas) || strings.Contains(c.Fix, "Contributor") {
				t.Errorf("%v: %+v", tc.err, c)
			}
		}
		if !found {
			t.Fatalf("%v: no model read check", tc.err)
		}
	}
}

// TestFabricDebugLogRedacted runs init, gen and an ask through the redacted
// log and checks that no value from the fake's answers reaches it.
func TestFabricDebugLogRedacted(t *testing.T) {
	f, _ := fakeFabric(t)
	f.Answer = func(q string) string { return "Revenue was 731942.18 in Germany." }
	var log bytes.Buffer
	FabricEnv.HTTP = &http.Client{Transport: &httplog.Transport{W: &log, Base: f.Client().Transport}}
	ctx := context.Background()
	conn, err := Open(ctx, fabricConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 2, 3, 0, 0, 0, 0, time.UTC)
	out, err := gen.Generate(ctx, gen.Input{Sources: srcs, Engine: conn.Engine, ComputedBy: conn.ComputedBy, Now: now,
		Tolerance: score.DefaultTolerance, Options: model.GenOptions{Max: 60, Phrasings: 1, Seed: 7, Now: now}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := conn.Agent(ctx, out.Tests)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Ask(ctx, out.Tests[0].Question); err != nil {
		t.Fatal(err)
	}
	text := log.String()
	if !strings.Contains(text, "executeQueries") || !strings.Contains(text, "<-- 200 OK") {
		t.Fatalf("the log is missing requests:\n%.2000s", text)
	}
	// Strings from the fake's answers: data values, model text, the agent's reply.
	leaks := []string{"731942", "Germany", "United Kingdom", "Accessories", "FY2026", "FQ1", "2024-07-01", "abc123.datawarehouse",
		"owner@contoso.com", "Money from orders", "SUM(Sales", "What was revenue", out.Tests[0].Question}
	// Numbers the fake computed for each query.
	for _, tt := range out.Tests {
		if tt.Expected.Num != nil && *tt.Expected.Num >= 1000 {
			leaks = append(leaks, fmt.Sprintf("%v", *tt.Expected.Num))
		}
	}
	for _, v := range leaks {
		if strings.Contains(text, v) {
			t.Errorf("the log has %q", v)
		}
	}
}

// A Fabric data agent only reads, so a question whose connection drops is
// sent again, and so is a DAX query.
func TestFabricDroppedConnection(t *testing.T) {
	f, _ := fakeFabric(t)
	f.Answer = func(q string) string { return "It was 12." }
	ctx := context.Background()
	conn, err := Open(ctx, fabricConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	f.Drops.Set(2, func(r *http.Request) bool { return r.Method == http.MethodPost })
	text, _, err := ask(t, conn, "How many orders were there in 2025?")
	if err != nil || text == "" || f.Drops.Dropped() != 2 {
		t.Fatalf("text %q, err %v, dropped %d", text, err, f.Drops.Dropped())
	}
	if len(f.Asked) != 1 {
		t.Errorf("asked %d times", len(f.Asked))
	}
}
