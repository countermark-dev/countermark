// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/platform"
)

const reportConfig = `version: 1
agent:
  kind: fabric
  workspace: Sales Analytics
  name: Sales Agent
  discovery: true
sources:
  - report: Sales Overview
`

// A report source from the command line: gen writes grade A questions from
// the report's visuals and lists the ones it skipped, and run asks them.
func TestReportSourceEndToEnd(t *testing.T) {
	t.Chdir(t.TempDir())
	f := fakeFabric(t)
	platform.FabricEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	platform.FabricEnv.Now = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	if err := os.WriteFile("countermark.yaml", []byte(reportConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	r := cm(t, "gen", "--json")
	if r.code != 0 {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	var out struct {
		Tests   int `json:"tests"`
		Failed  int `json:"failed"`
		Skipped []struct {
			Source, What, Why string
		} `json:"skipped"`
	}
	if err := json.Unmarshal([]byte(r.out), &out); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if out.Tests < 8 || out.Failed != 0 || len(out.Skipped) == 0 {
		t.Fatalf("%+v", out)
	}
	for _, k := range out.Skipped {
		if k.Source != "report:Sales Overview" || !strings.HasPrefix(k.What, "page ") || k.Why == "" {
			t.Errorf("skip %+v", k)
		}
	}
	b, _ := os.ReadFile("tests/countermark.tests.yaml")
	for _, want := range []string{"grade: A", "source: report:Sales Overview", "Report Sales Overview, page Overview, visual "} {
		if !strings.Contains(string(b), want) {
			t.Errorf("tests file has no %q", want)
		}
	}

	// Plain mode says what was skipped on stderr.
	r = cm(t, "gen")
	if r.code != 0 || !strings.Contains(r.err, "note: skipped page ") || !strings.Contains(r.err, "Sales Overview report") {
		t.Fatalf("gen plain: %d\n%s\n%s", r.code, r.out, r.err)
	}

	f.Answer = func(q string) string { return "I can't tell." }
	if r = cm(t, "run", "--gate", "0"); r.code != 0 {
		t.Fatalf("run: %d\n%s\n%s", r.code, r.out, r.err)
	}
}

// --only report runs just the questions from report visuals.
func TestReportSourceOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	fakeFabric(t)
	platform.FabricEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	if err := os.WriteFile("countermark.yaml", []byte(reportConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cm(t, "gen", "--only", "report"); r.code != 0 {
		t.Fatalf("gen --only report: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r := cm(t, "init", "--yes", "--force", "--agent", "fabric:Sales Agent", "--workspace", "Sales Analytics",
		"--source", "report=Sales Overview"); r.code != 0 {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "report: Sales Overview") {
		t.Fatalf("config:\n%s", b)
	}
}
