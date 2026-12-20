// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// The sample Power BI project, checked in with made-up data.
const sampleProject = "../../testdata/report-visuals/sample"

func folderSource(path string) string {
	return "sources:\n  - report: Sales\n    path: " + path + "\n    model: Sales Model\n    workspace: Sales Analytics\n"
}

// The default route reads the report from its project folder: no write
// permission is ever asked for, even with discovery off, and the right
// answers come from executeQueries on the named model.
func TestFabricReportFolder(t *testing.T) {
	f, _ := fakeFabric(t)
	// Every write-capable scope is refused, as if it were never granted.
	FabricEnv.Tokens = declining{f.Token}
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	FabricEnv.Now = now
	ctx := context.Background()
	for _, path := range []string{sampleProject + "/Sales.Report", sampleProject, sampleProject + "/Sales.pbip"} {
		conn, err := Open(ctx, fabricConfig(t, "  discovery: false\n"+folderSource(path)))
		if err != nil {
			t.Fatal(err)
		}
		srcs, err := conn.TruthSources(ctx)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out, err := gen.Generate(ctx, gen.Input{Sources: srcs, Engine: conn.Engine, ComputedBy: conn.ComputedBy, Now: now,
			Tolerance: score.DefaultTolerance, Options: model.GenOptions{Max: 200, Phrasings: 1, Seed: 7, Now: now}}, nil)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, fl := range out.Failed {
			t.Errorf("failed %q: %v", fl.Test.Question, fl.Err)
		}
		if len(out.Tests) < 5 {
			t.Fatalf("%s: %d tests", path, len(out.Tests))
		}
		var slicer, notSlicer, bigOrders bool
		for _, tt := range out.Tests {
			if tt.Grade != model.GradeA || tt.Source != "report:Sales" || !strings.HasPrefix(tt.Evidence, "Report Sales, page ") {
				t.Errorf("%q: %s %s %s", tt.Question, tt.Grade, tt.Source, tt.Evidence)
			}
			if !strings.HasPrefix(tt.QueryText, "-- on: Sales Model\n") || !strings.Contains(tt.QueryText, "TREATAS({2025}, 'Date'[Year])") {
				t.Errorf("%q: %s", tt.Question, tt.QueryText)
			}
			bikes := strings.Contains(tt.QueryText, `TREATAS({"Bikes"}, 'Product'[Category])`)
			if strings.Contains(tt.Evidence, "visual Total revenue") {
				notSlicer = !bikes
			}
			if strings.Contains(tt.Evidence, "visual Orders") {
				slicer = bikes
			}
			if strings.Contains(tt.QueryText, "'Sales'[Amount] >= 500") {
				bigOrders = true
			}
			// Units come from the model folder beside the report.
			if strings.Contains(tt.Evidence, "Total revenue") && tt.Unit != model.UnitCurrency {
				t.Errorf("unit %s", tt.Unit)
			}
		}
		if !slicer || !notSlicer || !bigOrders {
			t.Errorf("%s: slicer %v, slicer left out %v, visual filter %v", path, slicer, notSlicer, bigOrders)
		}
		var reasons []string
		for _, k := range out.Skipped {
			reasons = append(reasons, k.Reason)
		}
		all := strings.Join(reasons, "\n")
		if !strings.Contains(all, "visual calculation") || !strings.Contains(all, "top or bottom items") {
			t.Errorf("skips: %s", all)
		}
	}

	// doctor says where it read the report from, and asks for nothing more.
	conn, _ := Open(ctx, fabricConfig(t, folderSource(sampleProject)))
	seen := map[string]Check{}
	for _, c := range conn.Doctor(ctx) {
		seen[c.Name] = c
	}
	if c := seen["Report Sales read"]; !c.OK || !strings.Contains(c.Detail, "from the folder") || !strings.Contains(c.Detail, "Sales.Report") {
		t.Errorf("read: %+v", c)
	}
	if _, ok := seen["Report Sales read with Microsoft's API"]; ok {
		t.Error("the folder route shows the API route's check")
	}
	if c := seen["Model Sales Model answers DAX queries"]; !c.OK {
		t.Errorf("DAX: %+v", c)
	}
}

// A folder that isn't a report, and a report bound to a local model with no
// model named, are refused with what to do.
func TestFabricReportFolderRefused(t *testing.T) {
	fakeFabric(t)
	ctx := context.Background()
	for src, want := range map[string]string{
		"sources:\n  - report: Sales\n    path: ../../testdata/report-visuals/nope\n":                         "can't be read",
		"sources:\n  - report: Sales\n    path: ../../testdata/report-visuals\n":                              "isn't a Power BI project report folder",
		"sources:\n  - report: Sales\n    path: " + sampleProject + "/Sales.Report\n":                         "model: <published model name>",
		"sources:\n  - report: Sales\n    path: " + sampleProject + "/Sales.Report\n    model: Nope\n":        "Nope",
		"sources:\n  - report: Sales\n    path: " + sampleProject + "/Sales.SemanticModel/definition.pbism\n": "is a file",
	} {
		conn, err := Open(ctx, fabricConfig(t, src))
		if err == nil {
			var srcs []model.TruthSource
			srcs, err = conn.TruthSources(ctx)
			for _, s := range srcs {
				if err == nil {
					_, err = s.Discover(ctx)
				}
			}
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", src, err, want)
		}
	}
}
