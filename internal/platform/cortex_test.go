// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/snowflake"
	"github.com/countermark-dev/countermark/internal/snowflake/snowflaketest"
)

func fakeCortex(t *testing.T) *snowflaketest.Server {
	f := snowflaketest.New(t)
	old := CortexEnv
	CortexEnv.Tokens, CortexEnv.HTTP = snowflake.StaticToken{Value: snowflaketest.Token, Kind: snowflake.TypePAT}, f.Client()
	CortexEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { CortexEnv = old })
	return f
}

func cortexConfig(t *testing.T, f *snowflaketest.Server, extra string) *config.Config {
	cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: cortex\n  workspace: " + f.URL + "\n  name: " + snowflaketest.View +
		"\n  warehouse: " + snowflaketest.Warehouse + "\n" + extra))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestCortexEndToEnd(t *testing.T) {
	f := fakeCortex(t)
	ctx := context.Background()
	conn, err := Open(ctx, cortexConfig(t, f, "  fiscal_start_month: 7\nsources:\n  - auto\n  - tables: sales.raw\n"))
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
	if strings.Join(names, ",") != "verified-queries:"+snowflaketest.View+",semantic-view:"+snowflaketest.View+",table:sales.raw" {
		t.Fatalf("sources %v", names)
	}
	out := genTests(t, conn, srcs, 200)
	if t.Failed() {
		t.FailNow()
	}
	kinds := map[string]int{}
	grades := map[model.Grade]int{}
	for _, tt := range out.Tests {
		kinds[tt.Kind]++
		grades[tt.Grade]++
	}
	if kinds["example"] != 2 || kinds["fiscal"] == 0 || kinds["top"] == 0 || kinds["change"] == 0 || grades[model.GradeC] == 0 {
		t.Fatalf("kinds %v grades %v", kinds, grades)
	}
	for _, tt := range out.Tests {
		if tt.Kind == "fiscal" && !strings.Contains(tt.QueryText, "YEAR(DATEADD(month, 6, orders.order_date))") {
			t.Fatalf("fiscal query:\n%s", tt.QueryText)
		}
		if tt.Grade == model.GradeC && !strings.Contains(tt.QueryText, "FROM SALES.RAW.RETURNS") {
			t.Fatalf("table query:\n%s", tt.QueryText)
		}
	}
	// Batching keeps statements far below one per question.
	if len(f.Statements) > len(out.Tests)/3 {
		t.Fatalf("%d statements for %d tests", len(f.Statements), len(out.Tests))
	}

	var single model.Test
	for _, tt := range out.Tests {
		if tt.Kind == "single" && tt.MeasureName() == "revenue" {
			single = tt
			break
		}
	}
	if single.ID == "" {
		t.Fatal("no single revenue test")
	}
	agent, err := conn.Agent(ctx, out.Tests)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := agent.Describe(ctx)
	if info.Name != snowflaketest.View || info.Platform != "Snowflake Cortex Analyst" || len(info.Sources) != 3 || len(info.Examples) != 2 {
		t.Fatalf("%+v", info)
	}

	// Analyst writes the right SQL: Countermark runs it and the answer matches.
	f.Answer = func(q string) snowflaketest.Reply {
		return snowflaketest.Reply{Text: "This is our interpretation of your question:\n\n" + q, SQL: single.QueryText}
	}
	r, err := agent.Ask(ctx, single.Question)
	if err != nil || r.Rows == nil || r.Query != single.QueryText {
		t.Fatalf("%+v %v", r, err)
	}
	if res := score.Judge(single, r, score.DefaultTolerance); res.Verdict != model.Pass {
		t.Fatalf("verdict %+v", res)
	}

	// The wrong metric: a fail, and the cause names it.
	f.Answer = func(q string) snowflaketest.Reply {
		return snowflaketest.Reply{Text: "This is our interpretation of your question:\n\n" + q,
			SQL: "SELECT AVG(o_totalprice) FROM SALES.RAW.ORDERS"}
	}
	r, _ = agent.Ask(ctx, single.Question)
	res := score.Judge(single, r, score.DefaultTolerance)
	if res.Verdict != model.Fail {
		t.Fatalf("verdict %+v", res)
	}

	// No SQL: Analyst's suggestions, and an unclear verdict.
	f.Answer = func(string) snowflaketest.Reply {
		return snowflaketest.Reply{Text: "Your question is unclear.", Suggestions: []string{"What was revenue last year?"}}
	}
	r, _ = agent.Ask(ctx, single.Question)
	if res := score.Judge(single, r, score.DefaultTolerance); res.Verdict != model.Unclear || !strings.Contains(r.Text, "It suggested") {
		t.Fatalf("%+v %q", res, r.Text)
	}

	// SQL that doesn't run.
	f.FailSQL = "broken_col"
	f.Answer = func(string) snowflaketest.Reply { return snowflaketest.Reply{SQL: "SELECT broken_col FROM x"} }
	r, err = agent.Ask(ctx, single.Question)
	if err != nil || !strings.Contains(r.Text, "didn't run") {
		t.Fatalf("%+v %v", r, err)
	}
	if res := score.Judge(single, r, score.DefaultTolerance); res.Verdict != model.Unclear {
		t.Fatalf("%+v", res)
	}

	// Only one SELECT is run; anything else isn't.
	n := len(f.Statements)
	for _, sql := range []string{"DELETE FROM x", "SELECT 1; DROP TABLE x", "-- note\nUPDATE x SET a = 1"} {
		f.Answer = func(string) snowflaketest.Reply { return snowflaketest.Reply{SQL: sql} }
		r, err = agent.Ask(ctx, single.Question)
		if err != nil || !strings.Contains(r.Text, "isn't a SELECT") {
			t.Fatalf("%q: %+v %v", sql, r, err)
		}
	}
	f.Answer = func(string) snowflaketest.Reply {
		return snowflaketest.Reply{SQL: "-- revenue\nWITH a AS (SELECT ';' AS s) SELECT 1 FROM a;"}
	}
	if r, _ = agent.Ask(ctx, single.Question); r.Rows == nil || len(f.Statements) != n+1 {
		t.Fatalf("WITH query not run: %+v", r)
	}
	if conn.AskNote != CortexCostNote {
		t.Fatal("no cost note")
	}
}

func TestCortexDoctor(t *testing.T) {
	f := fakeCortex(t)
	ctx := context.Background()
	conn, _ := Open(ctx, cortexConfig(t, f, "  role: ANALYST\n"))
	for _, c := range conn.Doctor(ctx) {
		if !c.OK {
			t.Errorf("%s failed: %s", c.Name, c.Detail)
		}
		if c.Name == "Semantic view "+snowflaketest.View &&
			(!strings.Contains(c.Detail, "3 metrics, 2 dimensions, 2 verified queries, dates 2024-07-01 to 2026-12-31") || !strings.Contains(c.Note, "customer_count")) {
			t.Errorf("%+v", c)
		}
		if c.Name == "Cortex Analyst allowed" && !strings.Contains(c.Note, "bills Analyst by message") {
			t.Errorf("%+v", c)
		}
		if c.Name == "Signed in to Snowflake" && !strings.Contains(c.Detail, "role ANALYST") {
			t.Errorf("%+v", c)
		}
	}

	// No Cortex role, no privilege on the view.
	f.NoCortexRole, f.DenyView = true, true
	conn, _ = Open(ctx, cortexConfig(t, f, ""))
	saw := map[string]Check{}
	for _, c := range conn.Doctor(ctx) {
		saw[c.Name] = c
	}
	if c := saw["Cortex Analyst allowed"]; c.Code != "permission" || !strings.Contains(c.Fix, "GRANT DATABASE ROLE SNOWFLAKE.CORTEX_ANALYST_USER TO ROLE PUBLIC") {
		t.Errorf("%+v", c)
	}
	if c := saw["Sources found"]; c.Code != "permission" || !strings.Contains(c.Fix, "SELECT on the semantic view") {
		t.Errorf("%+v", c)
	}

	// A model file on a stage, with a local copy for its verified queries.
	f.NoCortexRole, f.DenyView = false, false
	local := filepath.Join(t.TempDir(), "orders.yaml")
	_ = os.WriteFile(local, []byte(snowflaketest.ViewYAML), 0o644)
	cfg, _ := config.Parse([]byte("version: 1\nagent:\n  kind: cortex\n  workspace: " + f.URL + "\n  name: \"" + snowflaketest.Stage + "\"\n  model_file: " +
		filepath.ToSlash(local) + "\n"))
	conn, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range conn.Doctor(ctx) {
		if !c.OK {
			t.Errorf("stage: %s failed: %s", c.Name, c.Detail)
		}
	}
	srcs, err := conn.TruthSources(ctx)
	var names []string
	for _, s := range srcs {
		names = append(names, s.(interface{ Name() string }).Name())
	}
	if err != nil || strings.Join(names, ",") != "verified-queries:"+snowflaketest.Stage+",semantic-model:"+snowflaketest.Stage {
		t.Fatalf("%v %v", names, err)
	}
	// The file's metrics are queried through its base tables.
	out := genTests(t, conn, srcs, 80)
	joined, model := 0, 0
	for _, tt := range out.Tests {
		if tt.Source != "semantic-model:"+snowflaketest.Stage {
			continue
		}
		model++
		if !strings.HasPrefix(tt.QueryText, "WITH __orders AS (\n  SELECT o_orderkey AS order_id,") || strings.Contains(tt.QueryText, "SEMANTIC_VIEW") {
			t.Fatalf("model file query:\n%s", tt.QueryText)
		}
		if strings.Contains(tt.QueryText, "customers.country") {
			joined++
			if !strings.Contains(tt.QueryText, "LEFT JOIN __customers AS customers ON orders.customer_key = customers.customer_key") {
				t.Fatalf("join:\n%s", tt.QueryText)
			}
		}
	}
	if model == 0 || joined == 0 {
		t.Fatalf("%d model tests, %d joined", model, joined)
	}
	agent, _ := conn.Agent(ctx, nil)
	f.Answer = func(string) snowflaketest.Reply { return snowflaketest.Reply{SQL: "SELECT 1"} }
	if _, err := agent.Ask(ctx, "q"); err != nil || f.Targets[len(f.Targets)-1] != snowflaketest.Stage {
		t.Fatalf("%v %v", err, f.Targets)
	}
}

func TestCortexConfig(t *testing.T) {
	f := fakeCortex(t)
	for extra, want := range map[string]string{
		"sources:\n  - model: Sales\n":        "semantic views, not models",
		"sources:\n  - semantic_view: true\n": "full name",
		"sources:\n  - space: x\n":            "can't use a space source",
		"  fiscal_start_month: 13\n":          "fiscal_start_month",
		"sources:\n  - tables: true\n":        "schema or table name",
	} {
		_, err := Open(context.Background(), cortexConfig(t, f, extra))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", extra, err, want)
		}
	}

	// Sign-in methods, without the test tokens.
	CortexEnv.Tokens = nil
	open := func(auth string) error {
		cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: cortex\n  account: myorg-myaccount\n  name: DB.S.V\n" + auth))
		if err != nil {
			t.Fatal(err)
		}
		_, err = Open(context.Background(), cfg)
		return err
	}
	for auth, want := range map[string]string{
		"":                             "key-pair, token or OAuth",
		"auth:\n  method: token\n":     "auth.token is missing",
		"auth:\n  method: keypair\n":   "needs user and private_key",
		"auth:\n  method: azure-cli\n": "doesn't work with Snowflake",
		"auth:\n  method: keypair\n  user: U\n  private_key: ./no-such-key.p8\n": "can't read the private key file",
	} {
		if err := open(auth); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", auth, err, want)
		}
	}
	if err := open("auth:\n  method: token\n  token: abc\n"); err != nil {
		t.Fatal(err)
	}
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	t.Setenv("CM_TEST_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	if err := open("auth:\n  method: keypair\n  user: U\n  private_key: ${CM_TEST_KEY}\n"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Parse([]byte("version: 1\nagent:\n  kind: cortex\n  name: DB.S.V\n"))
	t.Setenv("SNOWFLAKE_ACCOUNT", "")
	if _, err := Open(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "agent.account is missing") {
		t.Fatalf("got %v", err)
	}
}

// Two semantic views that both have revenue: questions name the view, so
// they differ, and each compiles against its own view.
func TestCortexSharedMetricNames(t *testing.T) {
	f := fakeCortex(t)
	ctx := context.Background()
	conn, err := Open(ctx, cortexConfig(t, f, "sources:\n  - auto\n  - semantic_view: "+snowflaketest.FinanceView+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := genTests(t, conn, srcs, 300)
	views := map[string]int{}
	for _, tt := range out.Tests {
		if tt.MeasureName() != "revenue" || tt.Kind != "single" {
			continue
		}
		switch {
		case strings.Contains(tt.Question, "revenue (orders_sv)") && strings.Contains(tt.QueryText, snowflaketest.View) && tt.Notes == "semantic view "+snowflaketest.View:
			views["orders"]++
		case strings.Contains(tt.Question, "revenue (revenue_sv)") && strings.Contains(tt.QueryText, snowflaketest.FinanceView) && tt.Notes == "semantic view "+snowflaketest.FinanceView:
			views["finance"]++
		default:
			t.Errorf("question %q from %s:\n%s", tt.Question, tt.Notes, tt.QueryText)
		}
	}
	if views["orders"] == 0 || views["finance"] == 0 {
		t.Fatalf("views %v", views)
	}
	if out.Conflicts != 0 {
		t.Errorf("%d conflicts", out.Conflicts)
	}
}

func TestCortexDebugLogRedacted(t *testing.T) {
	f := fakeCortex(t)
	var log bytes.Buffer
	CortexEnv.HTTP = &http.Client{Transport: &httplog.Transport{W: &log, Base: f.Client().Transport}}
	ctx := context.Background()
	conn, err := Open(ctx, cortexConfig(t, f, ""))
	if err != nil {
		t.Fatal(err)
	}
	srcs, _ := conn.TruthSources(ctx)
	out := genTests(t, conn, srcs, 30)
	f.Answer = func(q string) snowflaketest.Reply {
		return snowflaketest.Reply{Text: "Revenue was 4242424.", SQL: "SELECT 'Germany' AS c"}
	}
	agent, _ := conn.Agent(ctx, nil)
	if _, err := agent.Ask(ctx, out.Tests[0].Question); err != nil {
		t.Fatal(err)
	}
	s := log.String()
	for _, secret := range []string{snowflaketest.Token, "Germany", "4242424", "order_total", out.Tests[0].Question} {
		if strings.Contains(s, secret) {
			t.Errorf("debug log has %q", secret)
		}
	}
	if !strings.Contains(s, "/api/v2/cortex/analyst/message") || !strings.Contains(s, "/api/v2/statements") {
		t.Fatalf("log:\n%s", s)
	}
}

// TestCortexLive asks a real Cortex Analyst. It runs only with
// CM_LIVE_SNOWFLAKE=1, SNOWFLAKE_ACCOUNT, CM_CORTEX_TARGET (a semantic view
// or @stage file), SNOWFLAKE_WAREHOUSE, and SNOWFLAKE_TOKEN or
// SNOWFLAKE_USER with SNOWFLAKE_PRIVATE_KEY_PATH.
func TestCortexLive(t *testing.T) {
	if os.Getenv("CM_LIVE_SNOWFLAKE") != "1" {
		t.Skip("set CM_LIVE_SNOWFLAKE=1 to run against a real account")
	}
	target := os.Getenv("CM_CORTEX_TARGET")
	cfg, err := config.Parse([]byte(fmt.Sprintf("version: 1\nagent:\n  kind: cortex\n  name: %q\nauth:\n  method: env\n", target)))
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
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := genTests(t, conn, srcs, 5)
	agent, err := conn.Agent(ctx, out.Tests)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range out.Tests {
		r, err := agent.Ask(ctx, tt.Question)
		if err != nil {
			t.Fatal(err)
		}
		res := score.Judge(tt, r, score.DefaultTolerance)
		t.Logf("%s: %s\n%s", tt.Question, res.Verdict, r.Query)
	}
}

// Cortex Analyst keeps nothing between messages, so a dropped message is
// sent again.
func TestCortexDroppedConnection(t *testing.T) {
	f := fakeCortex(t)
	conn, err := Open(context.Background(), cortexConfig(t, f, ""))
	if err != nil {
		t.Fatal(err)
	}
	f.Drops.Set(2, func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/cortex/analyst/message") })
	if _, _, err := ask(t, conn, "How many orders were there in 2025?"); err != nil || len(f.Asked) != 1 || f.Drops.Dropped() != 2 {
		t.Errorf("err %v, asked %d, dropped %d", err, len(f.Asked), f.Drops.Dropped())
	}
}
