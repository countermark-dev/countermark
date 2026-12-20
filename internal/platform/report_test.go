// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

const reportSource = "  discovery: true\nsources:\n  - report: Sales Overview\n    api: true\n"

// A report as a source: its definition read as a long-running operation,
// its visuals turned into grade A questions with evidence, and the right
// answers worked out with DAX through executeQueries.
func TestFabricReportEndToEnd(t *testing.T) {
	f, _ := fakeFabric(t)
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	FabricEnv.Now = now
	ctx := context.Background()
	conn, err := Open(ctx, fabricConfig(t, reportSource))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 1 || srcs[0].(interface{ Name() string }).Name() != "report:Sales Overview" {
		t.Fatalf("sources %v", srcs)
	}
	out, err := gen.Generate(ctx, gen.Input{Sources: srcs, Engine: conn.Engine, ComputedBy: conn.ComputedBy, Now: now,
		Tolerance: score.DefaultTolerance, Options: model.GenOptions{Max: 200, Phrasings: 2, Seed: 7, Now: now}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, fl := range out.Failed {
		t.Errorf("failed %q: %v\n%s", fl.Test.Question, fl.Err, fl.Test.QueryText)
	}
	if len(out.Tests) < 8 {
		t.Fatalf("%d tests", len(out.Tests))
	}
	pages := map[string]bool{}
	for _, tt := range out.Tests {
		if tt.Grade != model.GradeA || tt.Kind != gen.KindReport || tt.Source != "report:Sales Overview" {
			t.Errorf("%q: grade %s kind %s source %s", tt.Question, tt.Grade, tt.Kind, tt.Source)
		}
		if !strings.HasPrefix(tt.QueryText, "-- on: Sales Model\n") {
			t.Errorf("%q not routed to the report's model: %s", tt.Question, tt.QueryText)
		}
		if !strings.HasPrefix(tt.Evidence, "Report Sales Overview, page ") || !strings.Contains(tt.Evidence, ", visual ") {
			t.Errorf("evidence %q", tt.Evidence)
		}
		if tt.Expected.IsZero() {
			t.Errorf("no answer for %q", tt.Question)
		}
		// Report tests are DAX only.
		if tt.ComputedBy != "Fabric (DAX on the semantic model, with the report visual's filters)" {
			t.Errorf("computed by %q", tt.ComputedBy)
		}
		pages[strings.SplitN(strings.TrimPrefix(tt.Evidence, "Report Sales Overview, page "), ",", 2)[0]] = true
	}
	// The drillthrough page shows numbers only for what's drilled from.
	if !pages["Overview"] || !pages["Trends"] || pages["Details"] {
		t.Errorf("pages %v", pages)
	}
	// Report, page and visual filters, and the slicer at its saved state,
	// all reach the DAX.
	var sawSlicer, sawRelative bool
	for _, tt := range out.Tests {
		q := tt.QueryText
		if strings.Contains(tt.Evidence, "page Overview") && !strings.Contains(q, `"FY2026"`) {
			t.Errorf("report filter missing: %s", q)
		}
		if strings.Contains(tt.Evidence, "page Overview") && !strings.Contains(q, `"Germany"`) {
			t.Errorf("page filter missing: %s", q)
		}
		if strings.Contains(q, `TREATAS({"Bikes"}, 'Product'[Category])`) {
			sawSlicer = true
		}
		if strings.Contains(q, "DATE(2026, 9, 21)") || strings.Contains(q, "DATE(2026,9,21)") {
			sawRelative = true
		}
	}
	if !sawSlicer || !sawRelative {
		t.Errorf("slicer %v, relative date %v", sawSlicer, sawRelative)
	}
	if len(f.MemberQueries) == 0 {
		t.Error("no rows were listed for grouped visuals")
	}
	// Visuals that can't be reproduced in DAX are counted, with a reason.
	if len(out.Skipped) == 0 {
		t.Fatal("nothing skipped")
	}
	reasons := map[string]bool{}
	for _, k := range out.Skipped {
		if k.Source != "report:Sales Overview" || !strings.HasPrefix(k.Item, "page ") || k.Reason == "" {
			t.Errorf("skip %+v", k)
		}
		reasons[k.Reason] = true
	}
	for _, want := range []string{"visual calculation", "custom visual", "top or bottom items"} {
		var found bool
		for r := range reasons {
			found = found || strings.Contains(r, want)
		}
		if !found {
			t.Errorf("no skip mentions %q: %v", want, reasons)
		}
	}
}

// doctor reads the report and says what its visuals give, or which
// permission is missing.
func TestFabricReportDoctor(t *testing.T) {
	f, _ := fakeFabric(t)
	FabricEnv.Now = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()
	conn, err := Open(ctx, fabricConfig(t, reportSource))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]Check{}
	for _, c := range conn.Doctor(ctx) {
		seen[c.Name] = c
		if !c.OK && !c.Warn {
			t.Errorf("check %q failed: %s", c.Name, c.Detail)
		}
	}
	if c := seen["Report Sales Overview read"]; !c.OK || !strings.Contains(c.Detail, "PBIR from Fabric, 3 pages, semantic model Sales Model") {
		t.Errorf("read: %+v", c)
	}
	if c := seen["Report Sales Overview visuals"]; !c.OK || !strings.Contains(c.Detail, "skipped") {
		t.Errorf("visuals: %+v", c)
	}
	// The API route says plainly what Microsoft requires, and where to run it.
	c := seen["Report Sales Overview read with Microsoft's API"]
	for _, want := range []string{"Contributor", "Item.ReadWrite.All", "only reads"} {
		if !c.Warn || !strings.Contains(c.Detail, want) {
			t.Errorf("API route check lacks %q: %+v", want, c)
		}
	}
	if !strings.Contains(c.Fix, "test workspace") || !strings.Contains(c.Fix, "path:") {
		t.Errorf("API route fix: %+v", c)
	}

	// No permission on the report: the check says which roles.
	f.Deny["/v1/workspaces/"+fabrictest.Workspace+"/reports/"+fabrictest.Report+"/getDefinition"] = true
	conn, _ = Open(ctx, fabricConfig(t, reportSource))
	c = reportCheckNamed(t, conn.Doctor(ctx), "Report Sales Overview read")
	if c.OK || c.Code != "permission" || !strings.Contains(c.Fix, "Contributor") || !strings.Contains(c.Fix, "Build") {
		t.Errorf("denied: %+v", c)
	}
	delete(f.Deny, "/v1/workspaces/"+fabrictest.Workspace+"/reports/"+fabrictest.Report+"/getDefinition")

	// A sign-in without the scope.
	f.WriteToken = "write-token"
	conn, _ = Open(ctx, fabricConfig(t, reportSource))
	c = reportCheckNamed(t, conn.Doctor(ctx), "Report Sales Overview read")
	if c.OK || !strings.Contains(c.Detail, "doesn't include Item.ReadWrite.All") {
		t.Errorf("insufficient scopes: %+v", c)
	}
	f.WriteToken = ""

	// The person said no when asked.
	FabricEnv.Tokens = declining{f.Token}
	conn, _ = Open(ctx, fabricConfig(t, "sources:\n  - report: Sales Overview\n    api: true\n"))
	c = reportCheckNamed(t, conn.Doctor(ctx), "Report Sales Overview read")
	if c.OK || !strings.Contains(c.Detail, "wasn't granted") || !strings.Contains(c.Why, "never writes") {
		t.Errorf("declined: %+v", c)
	}
	FabricEnv.Tokens = entra.Static(f.Token)

	// A report that isn't there.
	conn, err = Open(ctx, fabricConfig(t, "  discovery: true\nsources:\n  - report: Nope\n    api: true\n"))
	if err == nil {
		_, err = conn.TruthSources(ctx)
	}
	if err == nil || !strings.Contains(err.Error(), "Nope") {
		t.Errorf("missing report: %v", err)
	}
}

func reportCheckNamed(t *testing.T, checks []Check, name string) Check {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q", name)
	return Check{}
}

// A report source needs the opt-in, a name, and a whole-number max.
func TestFabricReportConfig(t *testing.T) {
	fakeFabric(t)
	ctx := context.Background()
	for bad, want := range map[string]string{
		"  discovery: false\nsources:\n  - report: Sales Overview\n    api: true\n": "agent.discovery is false",
		"sources:\n  - report: Sales Overview\n    path: x\n    max: 0\n":           "max for the report",
		"sources:\n  - report: Sales Overview\n":                                    "has no path:",
		"sources:\n  - report: Sales Overview\n    path: x\n    api: true\n":        "both path: and api: true",
		"sources:\n  - report: Sales Overview\n    api: yes please\n":               "api for the report",
		"sources:\n  - report: Sales Overview\n    path: x\n    max: x\n":           "max for the report",
	} {
		_, err := Open(ctx, fabricConfig(t, bad))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", bad, err, want)
		}
	}
	conn, err := Open(ctx, fabricConfig(t, "  discovery: true\nsources:\n  - report: Sales Overview\n    api: true\n    workspace: Sales Analytics\n    max: 3\n"))
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	tests, err := srcs[0].Tests(ctx, nil, model.GenOptions{Max: 200, Now: now})
	if err == nil && len(tests) == 0 {
		if _, err = srcs[0].Discover(ctx); err == nil {
			tests, err = srcs[0].Tests(ctx, nil, model.GenOptions{Max: 200, Now: now})
		}
	}
	if err != nil || len(tests) != 3 {
		t.Fatalf("%d tests, %v", len(tests), err)
	}
}
