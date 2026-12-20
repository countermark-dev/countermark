// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/databricks/databrickstest"
	"github.com/countermark-dev/countermark/internal/gen"
)

// TestDashboardIntegration is init, doctor, gen and run on a fake Genie
// space with a fake AI/BI dashboard as its source, end to end. It logs
// each command's output: the docs quote it, as a test run against the
// fake server.
func TestDashboardIntegration(t *testing.T) {
	t.Chdir(t.TempDir())
	f := fakeGenie(t)
	r := cm(t, "init", "--yes", "--agent", "genie:Sales Genie", "--workspace", f.URL, "--source", "dashboard="+databrickstest.Dashboard)
	t.Logf("$ countermark init --yes --agent \"genie:Sales Genie\" --workspace <fake> --source dashboard=%s\n%s%s", databrickstest.Dashboard, r.out, r.err)
	if r.code != 0 || !strings.Contains(r.out, "Sales overview dashboard") || !strings.Contains(r.out, "7 questions, 6 widgets skipped") {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "dashboard: "+databrickstest.Dashboard) {
		t.Fatalf("countermark.yaml:\n%s", b)
	}
	r = cm(t, "doctor")
	t.Logf("$ countermark doctor\n%s%s", r.out, r.err)
	if r.code != 0 || !strings.Contains(r.out, "Dashboard Sales overview") || !strings.Contains(r.out, "6 widgets skipped") {
		t.Fatalf("doctor: %d\n%s\n%s", r.code, r.out, r.err)
	}
	r = cm(t, "gen")
	t.Logf("$ countermark gen\n%s%s", r.out, r.err)
	if r.code != 0 || !strings.Contains(r.out, "tests=7 ") ||
		!strings.Contains(r.err, "warning: dashboard:Sales overview: 6 widgets skipped: no number to ask about (2)") {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	r = cm(t, "gen", "--json")
	t.Logf("$ countermark gen --json\n%s", r.out)
	var out struct {
		Tests   int
		Skipped []gen.Skipped
	}
	if err := json.Unmarshal([]byte(r.out), &out); err != nil || out.Tests != 7 || len(out.Skipped) != 5 {
		t.Fatalf("gen --json: %v\n%s", err, r.out)
	}
	tests, _ := os.ReadFile("tests/countermark.tests.yaml")
	for _, want := range []string{"grade: B", "kind: dashboard", "source: dashboard:Sales overview",
		`evidence: Dashboard "Sales overview", page "Overview", widget "Total amount"`, "question: What was the total amount in West?"} {
		if !strings.Contains(string(tests), want) {
			t.Errorf("the test file has no %q", want)
		}
	}
	t.Logf("tests/countermark.tests.yaml\n%s", tests)
	f.Answer = func(q string) databrickstest.Reply { return databrickstest.Reply{Text: "I can't tell."} }
	r = cm(t, "run", "--gate", "0")
	t.Logf("$ countermark run --gate 0\n%s%s", r.out, r.err)
	if r.code != 0 || len(f.Asked) != 7 || f.Deleted != 7 {
		t.Fatalf("run: %d, asked %d, deleted %d\n%s\n%s", r.code, len(f.Asked), f.Deleted, r.out, r.err)
	}
}
