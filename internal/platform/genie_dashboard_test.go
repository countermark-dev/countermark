// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/databricks"
	"github.com/countermark-dev/countermark/internal/databricks/databrickstest"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// TestDashboardSource reads the fake dashboard through the Lakeview API,
// writes its questions and works out each right answer on the fake SQL
// warehouse, for a Genie space and for an agent you built.
func TestDashboardSource(t *testing.T) {
	for _, mode := range []string{"genie", "engine"} {
		t.Run(mode, func(t *testing.T) {
			f := fakeGenie(t)
			ctx := context.Background()
			var cfg *config.Config
			src := "sources:\n  - dashboard: " + databrickstest.Dashboard + "\n"
			if mode == "genie" {
				cfg = genieConfig(t, f, src)
			} else {
				var err error
				cfg, err = config.Parse([]byte("version: 1\nagent:\n  kind: http\n  url: http://127.0.0.1:1/ask\n" + src +
					"engine:\n  databricks:\n    workspace: " + f.URL + "\n    warehouse: " + databrickstest.Warehouse + "\n"))
				if err != nil {
					t.Fatal(err)
				}
			}
			conn, err := Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			srcs, err := conn.TruthSources(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(srcs) != 1 || srcs[0].Grade() != model.GradeB || srcs[0].Kind() != "databricks-dashboard" {
				t.Fatalf("sources %+v", srcs)
			}
			out := genTests(t, conn, srcs, 200)
			if t.Failed() {
				t.FailNow()
			}
			if len(out.Tests) != 7 {
				t.Fatalf("%d tests", len(out.Tests))
			}
			lists := 0
			for _, tt := range out.Tests {
				if tt.Grade != model.GradeB || tt.Kind != gen.KindDashboard || tt.Source != "dashboard:Sales overview" ||
					!strings.HasPrefix(tt.Evidence, `Dashboard "Sales overview", page "`) || tt.Expected.IsZero() || tt.ComputedBy == "" {
					t.Errorf("%+v", tt)
				}
				if tt.Unit == model.UnitList {
					lists++
					continue
				}
				// Each number is what the warehouse gave for the wrapped SQL.
				if want := f.Num(tt.QueryText); tt.Expected.Num == nil || *tt.Expected.Num != want {
					t.Errorf("%q: %v, want %v", tt.Question, tt.Expected.Num, want)
				}
			}
			if lists != 3 {
				t.Errorf("%d ranked questions, want 3", lists)
			}
			if got := gen.SkipSummary(out.Skipped); got != "6 widgets skipped: no number to ask about (2), SQL fails the read-only check (1), "+
				"calculation or filter that can't be reproduced exactly (1), field the dataset doesn't have (1), parameter with no saved value (1)" {
				t.Errorf("skipped: %s", got)
			}
			for _, st := range f.Statements {
				if strings.Contains(st, "DELETE") || strings.Contains(st, ":region") {
					t.Errorf("sent %s", st)
				}
			}
			// The four counters share one statement.
			if n := len(f.Statements); n > 2+1+3 {
				t.Errorf("%d statements: %v", n, f.Statements)
			}
			if f.DashboardReads.Load() != 1 {
				t.Errorf("read the dashboard %d times", f.DashboardReads.Load())
			}

			if mode == "engine" {
				return // doctor stops at the agent, which isn't running here
			}
			// doctor says what's read and what's skipped.
			conn, _ = Open(ctx, cfg)
			found := false
			for _, c := range conn.Doctor(ctx) {
				if strings.HasPrefix(c.Name, "Dashboard ") {
					found = true
					if c.Name != "Dashboard Sales overview" || !c.OK || !strings.HasPrefix(c.Detail, "13 widgets read, 7 questions; 6 widgets skipped: no number to ask about (2)") {
						t.Errorf("%+v", c)
					}
				} else if !c.OK && !c.Warn {
					t.Errorf("%s failed: %s", c.Name, c.Detail)
				}
			}
			if !found {
				t.Fatal("no dashboard check")
			}
			f.DenyDashboard = true
			conn, _ = Open(ctx, cfg)
			for _, c := range conn.Doctor(ctx) {
				if strings.HasPrefix(c.Name, "Dashboard ") && (c.Code != "permission" || !strings.Contains(c.Fix, "Can View")) {
					t.Errorf("denied: %+v", c)
				}
			}
			conn, _ = Open(ctx, cfg)
			srcs, _ = conn.TruthSources(ctx)
			if _, err := srcs[0].Discover(ctx); err == nil || !databricks.Denied(err) {
				t.Errorf("denied: %v", err)
			}
		})
	}
}

// A dashboard where no widget gives a number warns in doctor.
func TestDashboardNothingToAsk(t *testing.T) {
	f := fakeGenie(t)
	f.DashboardJSON = map[string]any{"datasets": []any{}, "pages": []any{map[string]any{"name": "p", "displayName": "Notes", "layout": []any{
		map[string]any{"widget": map[string]any{"name": "t", "multilineTextboxSpec": map[string]any{"lines": []any{"Hello"}}}}}}}}
	conn, err := Open(context.Background(), genieConfig(t, f, "sources:\n  - dashboard: "+databrickstest.Dashboard+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range conn.Doctor(context.Background()) {
		if strings.HasPrefix(c.Name, "Dashboard ") && (!c.Warn || c.Detail != "1 widget read, 0 questions; 1 widget skipped: no number to ask about (1)") {
			t.Errorf("%+v", c)
		}
	}
}

func TestDashboardConfig(t *testing.T) {
	f := fakeGenie(t)
	for extra, want := range map[string]string{
		"sources:\n  - dashboard: sales\n":                                                       "isn't a dashboard ID",
		"sources:\n  - dashboard: true\n":                                                        "needs the dashboard's ID",
		"sources:\n  - dashboard: " + databrickstest.Dashboard + "\n    pages: 5\n":              "isn't a list of names",
		"sources:\n  - dashboard: " + databrickstest.Dashboard + "\n    colour: red\n":           "no setting colour",
		"sources:\n  - dashboard: " + databrickstest.Dashboard + "\n    pages: [Overview]\n":     "",
		"sources:\n  - dashboard: " + databrickstest.Dashboard + "\n    widgets: Total amount\n": "",
	} {
		cfg, err := config.Parse([]byte("version: 1\nagent:\n  kind: genie\n  workspace: " + f.URL + "\n  name: Sales Genie\n" + extra))
		if err != nil {
			if want == "" || !strings.Contains(err.Error(), want) {
				t.Errorf("%q: parse: %v", extra, err)
			}
			continue
		}
		_, err = Open(context.Background(), cfg)
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v", extra, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: got %v, want %s", extra, err, want)
		}
	}
	// The address works as well as the ID, and pages: picks pages.
	ctx := context.Background()
	cfg := genieConfig(t, f, "sources:\n  - dashboard: "+f.URL+"/dashboardsv3/"+databrickstest.Dashboard+"/published\n    pages: [By year]\n")
	conn, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srcs, _ := conn.TruthSources(ctx)
	out := genTests(t, conn, srcs, 200)
	if len(out.Tests) != 2 {
		t.Fatalf("%d tests from one page", len(out.Tests))
	}
}

// TestDashboardLive reads a real dashboard and works out its right
// answers on a SQL warehouse. It asks Genie nothing. With CM_GENIE_SPACE it
// reads through the space; without it, through engine.databricks, which
// needs CM_DATABRICKS_WAREHOUSE. A service principal signs in with
// DATABRICKS_CLIENT_ID and DATABRICKS_CLIENT_SECRET (OAuth at the
// workspace's /oidc/v1/token). It runs by hand only, from the live workflow.
func TestDashboardLive(t *testing.T) {
	if os.Getenv("CM_LIVE_DATABRICKS") != "1" || os.Getenv("CM_DASHBOARD_ID") == "" {
		t.Skip("set CM_LIVE_DATABRICKS=1, DATABRICKS_HOST, CM_DASHBOARD_ID, CM_DATABRICKS_WAREHOUSE or CM_GENIE_SPACE, " +
			"and DATABRICKS_CLIENT_ID and DATABRICKS_CLIENT_SECRET (or DATABRICKS_TOKEN)")
	}
	cfg, err := config.Parse([]byte(dashboardLiveConfig(t)))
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
	out := genTests(t, conn, srcs, 200)
	t.Logf("%d tests; %s", len(out.Tests), gen.SkipSummary(out.Skipped))
	for _, tt := range out.Tests {
		t.Logf("%s | %s | %s (%s)", tt.Evidence, tt.Question, answerText(tt.Expected), tt.Unit)
	}
	if len(out.Tests) == 0 {
		t.Fatal("no tests from the dashboard")
	}
}

// dashboardLiveConfig is the live test's countermark.yaml.
func dashboardLiveConfig(t *testing.T) string {
	t.Helper()
	auth := "auth:\n  method: env\n"
	if os.Getenv("DATABRICKS_CLIENT_ID") != "" && os.Getenv("DATABRICKS_CLIENT_SECRET") != "" {
		auth = "auth:\n  method: service-principal\n  client_id: ${DATABRICKS_CLIENT_ID}\n  client_secret: ${DATABRICKS_CLIENT_SECRET}\n"
	}
	src := "sources:\n  - dashboard: " + os.Getenv("CM_DASHBOARD_ID") + "\n"
	wh := os.Getenv("CM_DATABRICKS_WAREHOUSE")
	if space := os.Getenv("CM_GENIE_SPACE"); space != "" {
		agent := "version: 1\nagent:\n  kind: genie\n  name: " + space + "\n"
		if wh != "" {
			agent += "  warehouse: " + wh + "\n"
		}
		return agent + auth + src
	}
	if wh == "" {
		t.Fatal("without CM_GENIE_SPACE, set CM_DATABRICKS_WAREHOUSE to the SQL warehouse ID")
	}
	// No agent is asked anything: the address only fills agent.url.
	return "version: 1\nagent:\n  kind: http\n  url: http://127.0.0.1:1/ask\n" + src +
		"engine:\n  databricks:\n    warehouse: " + wh + "\n" + indentLines(auth, "    ")
}

func indentLines(s, pad string) string {
	var b strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		if l != "" {
			b.WriteString(pad + l)
		}
	}
	return b.String()
}
