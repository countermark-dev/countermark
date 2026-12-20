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
	"github.com/countermark-dev/countermark/internal/databricks"
	"github.com/countermark-dev/countermark/internal/databricks/databrickstest"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

func fakeGenie(t *testing.T) *databrickstest.Server {
	f := databrickstest.New(t)
	old := GenieEnv
	GenieEnv.Tokens, GenieEnv.HTTP = databricks.StaticToken(databrickstest.Token), f.Client()
	GenieEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { GenieEnv = old })
	return f
}

func genieConfig(t *testing.T, f *databrickstest.Server, extra string) *config.Config {
	cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: genie\n  workspace: " + f.URL + "\n  name: Sales Genie\n" + extra))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func genTests(t *testing.T, conn *Conn, srcs []model.TruthSource, max int) *gen.Output {
	t.Helper()
	now := time.Date(2027, 2, 3, 0, 0, 0, 0, time.UTC)
	out, err := gen.Generate(context.Background(), gen.Input{Sources: srcs, Engine: conn.Engine, ComputedBy: conn.ComputedBy, Now: now,
		Tolerance: score.DefaultTolerance, Options: model.GenOptions{Max: max, Phrasings: 1, Seed: 7, Now: now}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, fl := range out.Failed {
		t.Errorf("failed %q: %v\n%s", fl.Test.Question, fl.Err, fl.Test.QueryText)
	}
	return out
}

// TestGenieAutoMetricViewInTables: spaces saved in the newer setup format
// list metric views under tables. auto must still read them as metric views,
// not as plain tables (which would drop the view's measures).
func TestGenieAutoMetricViewInTables(t *testing.T) {
	f := fakeGenie(t)
	f.ViewsInTables = true
	ctx := context.Background()
	conn, err := Open(ctx, genieConfig(t, f, "sources:\n  - auto\n"))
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
	if strings.Join(names, ",") != "example-sql:Sales Genie,metric-view:main.sales.orders_mv,table:main.sales.returns" {
		t.Fatalf("sources %v", names)
	}
}

func TestGenieEndToEnd(t *testing.T) {
	f := fakeGenie(t)
	ctx := context.Background()
	conn, err := Open(ctx, genieConfig(t, f, "sources:\n  - auto\n  - metric_view: main.sales.orders_mv\n    fiscal_start_month: 7\n"))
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
	if strings.Join(names, ",") != "example-sql:Sales Genie,metric-view:main.sales.orders_mv,table:main.sales.returns" {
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
		if tt.Kind == "fiscal" && !strings.Contains(tt.QueryText, "YEAR(ADD_MONTHS(`Order Date`, 6))") {
			t.Fatalf("fiscal query:\n%s", tt.QueryText)
		}
	}
	// Batching keeps statements far below one per question.
	if len(f.Statements) > len(out.Tests)/3 {
		t.Fatalf("%d statements for %d tests", len(f.Statements), len(out.Tests))
	}

	// Genie answers with its SQL; a wrong measure is named as the cause.
	f.Answer = func(q string) databrickstest.Reply {
		return databrickstest.Reply{Text: "It was 12.", SQL: "SELECT MEASURE(`Average Order`) FROM main.sales.orders_mv"}
	}
	agent, err := conn.Agent(ctx, out.Tests)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := agent.Describe(ctx)
	if info.Name != "Sales Genie" || info.Platform != "Databricks Genie" || len(info.Sources) != 3 || len(info.Examples) != 2 {
		t.Fatalf("%+v", info)
	}
	var single model.Test
	for _, tt := range out.Tests {
		if tt.Kind == "single" && tt.MeasureName() == "Revenue" {
			single = tt
			break
		}
	}
	r, err := agent.Ask(ctx, single.Question)
	if err != nil || r.Text != "It was 12." || r.Query == "" {
		t.Fatalf("%+v %v", r, err)
	}
	if f.Deleted != 1 || conn.LeftBehind() != "" {
		t.Fatalf("the conversation should be deleted: %d %q", f.Deleted, conn.LeftBehind())
	}
	// A delete throttled past its retries, as in a busy run, is tried
	// again at the end of the run, and nothing is left behind.
	f.ThrottleDelete.Store(7)
	if _, err := agent.Ask(ctx, single.Question); err != nil {
		t.Fatal(err)
	}
	if f.Deleted != 1 {
		t.Fatalf("the throttled delete shouldn't have gone through yet: %d", f.Deleted)
	}
	if left := conn.LeftBehind(); left != "" || f.Deleted != 2 {
		t.Fatalf("the throttled conversation should be deleted at the end: %d %q", f.Deleted, left)
	}
	// One that still can't be deleted is reported, with the reason.
	f.DenyDelete.Store(true)
	if _, err := agent.Ask(ctx, single.Question); err != nil {
		t.Fatal(err)
	}
	if left := conn.LeftBehind(); left != "1 test conversation couldn't be deleted from the Genie space (Databricks answered 403 PERMISSION_DENIED). You can delete them in Genie." {
		t.Fatalf("left behind: %q", left)
	}
	cause := conn.Explain(single, model.Result{AgentQuery: r.Query, Verdict: model.Fail})
	if cause.Key != score.CauseWrongMeasure {
		t.Fatalf("cause %+v", cause)
	}
}

func TestGenieDoctor(t *testing.T) {
	f := fakeGenie(t)
	ctx := context.Background()
	conn, _ := Open(ctx, genieConfig(t, f, ""))
	for _, c := range conn.Doctor(ctx) {
		if !c.OK {
			t.Errorf("%s failed: %s", c.Name, c.Detail)
		}
		if c.Name == "Space setup readable" && !strings.Contains(c.Detail, "2 example queries, 1 metric views, 1 tables (1 with parameters") {
			t.Errorf("%+v", c)
		}
	}
	// No CAN EDIT, sources by hand: the setup check warns and the rest passes.
	f.DenySetup = true
	f.WarehouseState = "STOPPED"
	conn, _ = Open(ctx, genieConfig(t, f, "sources:\n  - auto\n  - metric_view: main.sales.orders_mv\n"))
	var saw []string
	for _, c := range conn.Doctor(ctx) {
		saw = append(saw, c.Name)
		switch c.Name {
		case "Space setup readable", "SQL warehouse":
			if !c.Warn {
				t.Errorf("%+v", c)
			}
		default:
			if !c.OK {
				t.Errorf("%s failed: %s", c.Name, c.Detail)
			}
		}
	}
	if !strings.Contains(strings.Join(saw, ","), "Metric view main.sales.orders_mv") {
		t.Fatalf("checks %v", saw)
	}
	// No CAN EDIT and nothing named: the error says how to name sources.
	conn, _ = Open(ctx, genieConfig(t, f, ""))
	if _, err := conn.TruthSources(ctx); err == nil || !strings.Contains(err.Error(), "CAN EDIT") || !strings.Contains(err.Error(), "--source metric_view=") {
		t.Fatalf("got %v", err)
	}
	// No CAN VIEW on the space.
	f.DenySpace = true
	conn, _ = Open(ctx, genieConfig(t, f, ""))
	checks := conn.Doctor(ctx)
	last := checks[len(checks)-1]
	if last.Name != "Genie space found" || last.Code != "config" || !strings.Contains(last.Fix, "CAN VIEW") {
		t.Fatalf("%+v", last)
	}
}

func TestGenieConfig(t *testing.T) {
	f := fakeGenie(t)
	for extra, want := range map[string]string{
		"sources:\n  - model: Sales\n":                                   "metric views, not models",
		"sources:\n  - metric_view: a.b.c\n    fiscal_start_month: 13\n": "fiscal_start_month",
		"sources:\n  - tables\n":                                         "",
		"sources:\n  - tables: true\n":                                   "table or schema name",
	} {
		cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: genie\n  workspace: " + f.URL + "\n  name: Sales Genie\n" + extra))
		if err != nil {
			if want != "" {
				t.Errorf("%q: parse failed: %v", extra, err)
			}
			continue
		}
		_, err = Open(context.Background(), cfg)
		if want == "" || err == nil || !strings.Contains(err.Error(), want) {
			if want != "" {
				t.Errorf("%q: got %v", extra, err)
			}
		}
	}
	// Each sign-in method needs its settings.
	GenieEnv.Tokens = nil
	for auth, want := range map[string]string{
		"auth:\n  method: token\n":                             "auth.token is missing",
		"auth:\n  method: service-principal\n  client_id: x\n": "client_id and client_secret",
		"auth:\n  method: keypair\n":                           "doesn't work with Databricks",
	} {
		cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: genie\n  workspace: " + f.URL + "\n  name: Sales Genie\n" + auth))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Open(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v", auth, err)
		}
	}
	cfg, _ := config.Parse([]byte("version: 1\nagent:\n  kind: genie\n  name: Sales Genie\n"))
	t.Setenv("DATABRICKS_HOST", "")
	if _, err := Open(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "agent.workspace is missing") {
		t.Errorf("got %v", err)
	}
}

// TestGenieDebugLogRedacted runs gen and an ask through the redacted log
// and checks that no value from the fake's answers reaches it.
func TestGenieDebugLogRedacted(t *testing.T) {
	f := fakeGenie(t)
	f.Answer = func(q string) databrickstest.Reply {
		return databrickstest.Reply{Text: "Revenue was 731942.18 in Germany.", SQL: "SELECT MEASURE(`Revenue`) FROM main.sales.orders_mv WHERE `Country` = 'Germany'"}
	}
	var log bytes.Buffer
	GenieEnv.HTTP = &http.Client{Transport: &httplog.Transport{W: &log, Base: f.Client().Transport}}
	ctx := context.Background()
	conn, _ := Open(ctx, genieConfig(t, f, ""))
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := genTests(t, conn, srcs, 60)
	agent, _ := conn.Agent(ctx, out.Tests)
	if _, err := agent.Ask(ctx, out.Tests[0].Question); err != nil {
		t.Fatal(err)
	}
	text := log.String()
	if !strings.Contains(text, "/api/2.0/sql/statements") || !strings.Contains(text, "start-conversation") {
		t.Fatalf("the log is missing requests:\n%.2000s", text)
	}
	leaks := []string{"731942", "Germany", "United Kingdom", "Bikes", "2024-07-01", "Money from orders", "SUM(o_totalprice)",
		"MEASURE(", out.Tests[0].Question}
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

func TestGenieLive(t *testing.T) {
	if os.Getenv("CM_LIVE_DATABRICKS") != "1" || os.Getenv("CM_GENIE_SPACE") == "" {
		t.Skip("set CM_LIVE_DATABRICKS=1, DATABRICKS_HOST, CM_GENIE_SPACE and DATABRICKS_TOKEN (or DATABRICKS_CLIENT_ID and DATABRICKS_CLIENT_SECRET)")
	}
	cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: genie\n  name: " + os.Getenv("CM_GENIE_SPACE") + "\nauth:\n  method: env\n"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range conn.Doctor(ctx) {
		t.Logf("%s ok=%v warn=%v %s %s", c.Name, c.OK, c.Warn, c.Detail, c.Fix)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := genTests(t, conn, srcs, 10)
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
	t.Logf("asked %q, got %q with query %q", out.Tests[0].Question, r.Text, r.Query)
}

func TestGenieSpaceKey(t *testing.T) {
	f := fakeGenie(t)
	cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: genie\n  workspace: " + f.URL + "\n  space: Sales Genie\n"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.TruthSources(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestGenieSharedMeasureNames: two metric views both have Revenue. Each
// gets its own questions, which name the view, run on the right view, and
// aren't taken for conflicts.
func TestGenieSharedMeasureNames(t *testing.T) {
	f := fakeGenie(t)
	ctx := context.Background()
	conn, err := Open(ctx, genieConfig(t, f, "sources:\n  - metric_view: main.sales.orders_mv\n  - metric_view: main.finance.revenue_mv\n"))
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := genTests(t, conn, srcs, 200)
	perView := map[string]int{}
	for _, tt := range out.Tests {
		if tt.MeasureName() != "Revenue" {
			continue
		}
		if tt.Status == model.StatusConflict {
			t.Errorf("taken for a conflict: %q", tt.Question)
		}
		view := strings.TrimPrefix(tt.Source, "metric-view:")
		perView[view]++
		short := view[strings.LastIndex(view, ".")+1:]
		if !strings.Contains(tt.Question, "("+short+")") {
			t.Errorf("question doesn't name its view: %q", tt.Question)
		}
		if tt.Notes != "metric view "+view {
			t.Errorf("notes %q", tt.Notes)
		}
		want := "FROM `main`.`" + strings.Split(view, ".")[1] + "`.`" + short + "`"
		if !strings.Contains(tt.QueryText, want) {
			t.Errorf("%q ran on the wrong view:\n%s", tt.Question, tt.QueryText)
		}
	}
	if perView["main.sales.orders_mv"] == 0 || perView["main.finance.revenue_mv"] == 0 {
		t.Fatalf("Revenue questions per view: %v", perView)
	}
	// A measure only one view has keeps its plain name.
	for _, tt := range out.Tests {
		if tt.MeasureName() == "Orders" && strings.Contains(tt.Question, "(orders_mv)") {
			t.Fatalf("qualified a measure no other view has: %q", tt.Question)
		}
	}
}

// Reads are sent again after a dropped connection. Starting a conversation
// isn't: it may have been started, and Countermark couldn't delete it.
func TestGenieDroppedConnection(t *testing.T) {
	f := fakeGenie(t)
	conn, err := Open(context.Background(), genieConfig(t, f, "sources:\n  - auto\n"))
	if err != nil {
		t.Fatal(err)
	}
	f.Drops.Set(1, func(r *http.Request) bool { return r.Method == http.MethodGet })
	if _, _, err := ask(t, conn, "How many orders were there in 2025?"); err != nil {
		t.Fatalf("a dropped read wasn't retried: %v", err)
	}
	if f.Drops.Dropped() != 1 {
		t.Fatalf("dropped %d", f.Drops.Dropped())
	}
	asked := len(f.Asked)
	f.Drops.Set(1, func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/start-conversation") })
	_, _, err = ask(t, conn, "How many orders were there in 2025?")
	if want := "The connection to Databricks was cut off. This is usually the network. Run it again."; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if len(f.Asked) != asked {
		t.Errorf("the question was sent again: %d, then %d", asked, len(f.Asked))
	}
}

// TestDatabricksEngineNeedsNoSpace: an agent you built, with right answers
// from Databricks, has no Genie space. Reading its metric view, writing tests
// and doctor must not look for one. Found in the HTTP live test, 2026-12-16.
func TestDatabricksEngineNeedsNoSpace(t *testing.T) {
	f := fakeGenie(t)
	ctx := context.Background()
	cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: http\n  url: http://127.0.0.1:1/ask\n" +
		"sources:\n  - metric_view: main.sales.orders_mv\n    fiscal_start_month: 7\n" +
		"engine:\n  databricks:\n    workspace: " + f.URL + "\n    warehouse: " + databrickstest.Warehouse + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 1 || srcs[0].(interface{ Name() string }).Name() != "metric-view:main.sales.orders_mv" {
		t.Fatalf("sources %v", srcs)
	}
	out := genTests(t, conn, srcs, 50)
	if len(out.Tests) == 0 || out.Tests[0].ComputedBy != "Databricks SQL on the SQL warehouse "+databrickstest.Warehouse {
		t.Fatalf("%d tests, computed by %q", len(out.Tests), out.Tests[0].ComputedBy)
	}
	for _, c := range conn.Doctor(ctx) {
		if c.Name == "Agent answers" {
			continue // nothing listens on the agent's URL here
		}
		if !c.OK && !c.Warn {
			t.Errorf("doctor: %+v", c)
		}
		if strings.Contains(c.Name, "Genie") {
			t.Errorf("doctor checks a Genie space: %+v", c)
		}
	}
}
