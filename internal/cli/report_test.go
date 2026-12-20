// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/platform"
)

// apiConfig reads the fake report from Fabric with Get Report Definition.
const apiConfig = `version: 1
agent:
  kind: fabric
  workspace: Sales Analytics
  name: Sales Agent
  discovery: true
sources:
  - report: Sales Overview
    api: true
`

// folderConfig reads the sample Power BI project from disk, the default
// route, which asks for no write permission.
func folderConfig(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../testdata/report-visuals/sample/Sales.Report")
	if err != nil {
		t.Fatal(err)
	}
	return `version: 1
agent:
  kind: fabric
  workspace: Sales Analytics
  name: Sales Agent
sources:
  - report: Sales
    path: ` + filepath.ToSlash(dir) + `
    model: Sales Model
    workspace: Sales Analytics
`
}

// A report source from the command line: gen writes grade A questions from
// the report's visuals and lists the ones it skipped, and run asks them.
func TestReportSourceEndToEnd(t *testing.T) {
	cfg := folderConfig(t)
	t.Chdir(t.TempDir())
	f := fakeFabric(t)
	platform.FabricEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	platform.FabricEnv.Now = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	if err := os.WriteFile("countermark.yaml", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	r := cm(t, "doctor")
	keep(t, "doctor.txt", r)
	r = cm(t, "gen", "--json")
	keep(t, "gen.json", r)
	if r.code != 0 {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	var out struct {
		Tests   int `json:"tests"`
		Failed  int `json:"failed"`
		Skipped []struct {
			Source, Item, Reason string
		} `json:"skipped"`
	}
	if err := json.Unmarshal([]byte(r.out), &out); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if out.Tests < 5 || out.Failed != 0 || len(out.Skipped) == 0 {
		t.Fatalf("%+v", out)
	}
	for _, k := range out.Skipped {
		if k.Source != "report:Sales" || !strings.HasPrefix(k.Item, "page ") || k.Reason == "" {
			t.Errorf("skip %+v", k)
		}
	}
	b, _ := os.ReadFile("tests/countermark.tests.yaml")
	keep(t, "countermark.tests.yaml", result{out: string(b)})
	for _, want := range []string{"grade: A", "source: report:Sales", "Report Sales, page Overview, visual "} {
		if !strings.Contains(string(b), want) {
			t.Errorf("tests file has no %q", want)
		}
	}

	// Plain mode says what was skipped on stderr.
	r = cm(t, "gen")
	keep(t, "gen.txt", r)
	if r.code != 0 || !strings.Contains(r.err, "note: skipped page ") || !strings.Contains(r.err, "Sales report") {
		t.Fatalf("gen plain: %d\n%s\n%s", r.code, r.out, r.err)
	}

	// The agent gets every number right but the first, which it gives 20%
	// too high.
	tests, err := gen.ReadTests("tests/countermark.tests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	right := map[string]float64{}
	for i, tt := range tests {
		if tt.Expected.Num == nil {
			continue
		}
		v := *tt.Expected.Num
		if i == 0 {
			v *= 1.2
		}
		for _, q := range append([]string{tt.Question}, tt.Phrasings...) {
			right[q] = v
		}
	}
	f.Answer = func(q string) string {
		if v, ok := right[q]; ok {
			return fmt.Sprintf("It was %.2f.", v)
		}
		return "I can't tell."
	}
	if r = cm(t, "run", "--gate", "0"); r.code != 0 {
		t.Fatalf("run: %d\n%s\n%s", r.code, r.out, r.err)
	}
	keep(t, "run.txt", r)
}

// keep saves a command's output to CM_TEST_OUTPUT, when it's set, so the
// docs can show a test run on the fake service as it really printed.
func keep(t *testing.T, name string, r result) {
	dir := os.Getenv("CM_TEST_OUTPUT")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	text := r.out
	if r.err != "" {
		text += "\n--- stderr ---\n" + r.err
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// --only report runs just the questions from report visuals.
func TestReportSourceOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	fakeFabric(t)
	platform.FabricEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	if err := os.WriteFile("countermark.yaml", []byte(apiConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cm(t, "gen", "--only", "report"); r.code != 0 {
		t.Fatalf("gen --only report: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r := cm(t, "init", "--yes", "--force", "--agent", "fabric:Sales Agent", "--workspace", "Sales Analytics",
		"--source", "report=reports/Sales.Report"); r.code != 0 {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "report: Sales") || !strings.Contains(string(b), "path: reports/Sales.Report") {
		t.Fatalf("config:\n%s", b)
	}
}
