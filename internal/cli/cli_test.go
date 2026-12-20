// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/databricks"
	"github.com/countermark-dev/countermark/internal/databricks/databrickstest"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/exampleagent"
	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/foundry/foundrytest"
	"github.com/countermark-dev/countermark/internal/platform"
	"github.com/countermark-dev/countermark/internal/run"
	"github.com/countermark-dev/countermark/internal/snowflake"
	"github.com/countermark-dev/countermark/internal/snowflake/snowflaketest"
	"github.com/countermark-dev/countermark/internal/ui"
)

type result struct {
	code     int
	out, err string
}

// cm runs the command line in the current folder, in plain mode.
func cm(t *testing.T, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	plain := ui.Plain
	opened := ""
	a := &App{Build: Build{Version: "0.1.0-test"}, Out: &out, Err: &errb, Mode: &plain, CacheDir: t.TempDir(),
		Getenv: func(string) string { return "" }, OpenBrowser: func(p string) error { opened = p; return nil }}
	code := a.Run(args)
	if opened != "" {
		t.Errorf("plain mode opened a browser: %s", opened)
	}
	return result{code, out.String(), errb.String()}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}

func TestHelpAndVersion(t *testing.T) {
	r := cm(t)
	if r.code != 0 || !strings.Contains(r.out, "countermark demo") || !strings.Contains(r.out, "countermark run") {
		t.Errorf("help: %d\n%s", r.code, r.out)
	}
	r = cm(t, "run", "--help")
	if r.code != 0 || !strings.Contains(r.out, "--gate") {
		t.Errorf("run --help:\n%s", r.out)
	}
	r = cm(t, "version", "--json")
	var v map[string]string
	if err := json.Unmarshal([]byte(r.out), &v); err != nil || v["version"] != "0.1.0-test" {
		t.Errorf("version --json: %v %q", err, r.out)
	}
	if r := cm(t, "bogus"); r.code != ExitConfig || !strings.Contains(r.err, "countermark --help") {
		t.Errorf("unknown command: %d %s", r.code, r.err)
	}
}

func TestDemo(t *testing.T) {
	t.Chdir(t.TempDir())
	r := cm(t, "demo", "--no-open")
	if r.code != 0 {
		t.Fatalf("demo exit %d\n%s%s", r.code, r.out, r.err)
	}
	if got := lastLine(r.out); got != "score=77 pass=37 fail=8 unclear=3 gate=0" {
		t.Errorf("last line %q", got)
	}
	if !strings.Contains(r.out, "Wrote 48 tests from 3 sources") {
		t.Errorf("output:\n%s", r.out)
	}
	if _, err := os.Stat(DemoReport); err != nil {
		t.Error(err)
	}
	if strings.Contains(r.out, "\x1b") {
		t.Error("plain mode wrote escape codes")
	}
	r = cm(t, "demo", "--no-open", "--quiet")
	if strings.TrimSpace(r.out) != "score=77 pass=37 fail=8 unclear=3 gate=0" {
		t.Errorf("--quiet printed:\n%s", r.out)
	}
	r = cm(t, "demo", "--no-open", "--json", "--fix")
	var j struct{ Score int }
	if err := json.Unmarshal([]byte(r.out), &j); err != nil || j.Score != 100 {
		t.Errorf("demo --fix --json: %v score %d\n%s", err, j.Score, r.out)
	}
}

func TestFullDemo(t *testing.T) {
	t.Chdir(t.TempDir())
	r := cm(t, "demo", "--full", "--no-open", "--quiet")
	if strings.TrimSpace(r.out) != "score=81 pass=133 fail=24 unclear=7 gate=0" {
		t.Errorf("full demo: %d %q", r.code, r.out)
	}
}

func TestNoConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, c := range []string{"gen", "run", "doctor"} {
		r := cm(t, c)
		if r.code != ExitConfig || !strings.Contains(r.err, "countermark init") {
			t.Errorf("%s with no config: %d\n%s", c, r.code, r.err)
		}
	}
	if r := cm(t, "report"); r.code != ExitConfig || !strings.Contains(r.err, "No saved runs") {
		t.Errorf("report with no runs: %d %s", r.code, r.err)
	}
}

func TestBadConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	os.WriteFile("countermark.yaml", []byte("version: 1\nagent:\n  kind: demo\nscore:\n  gate: 300\n"), 0o644)
	r := cm(t, "doctor")
	if r.code != ExitConfig || !strings.Contains(r.err, "score.gate is 300") {
		t.Errorf("bad config: %d\n%s", r.code, r.err)
	}
	os.WriteFile("countermark.yaml", []byte("version: 1\nagent:\n  kind: http\n"), 0o644)
	if r := cm(t, "doctor"); r.code != ExitConfig || !strings.Contains(r.err, "http") {
		t.Errorf("unsupported kind: %d\n%s", r.code, r.err)
	}
	os.WriteFile("countermark.yaml", []byte("version: 1\nagent:\n  kind: cortex\n  name: DB.S.V\n  account: myorg-myaccount\n"), 0o644)
	if r := cm(t, "doctor"); r.code != ExitConfig || !strings.Contains(r.err, "key-pair, token or OAuth") {
		t.Errorf("cortex without a sign-in: %d\n%s", r.code, r.err)
	}
	os.WriteFile("countermark.yaml", []byte("version: 1\nagent:\n  kind: genie\n"), 0o644)
	if r := cm(t, "doctor"); r.code != ExitConfig || !strings.Contains(r.err, "agent.name is missing") {
		t.Errorf("genie without a space: %d\n%s", r.code, r.err)
	}
	os.WriteFile("countermark.yaml", []byte("version: 1\nagent:\n  kind: fabric\n  name: x\n"), 0o644)
	if r := cm(t, "doctor"); r.code != ExitConfig || !strings.Contains(r.err, "agent.workspace is missing") {
		t.Errorf("fabric without a workspace: %d\n%s", r.code, r.err)
	}
}

// TestLoop is the whole user journey on the sample platform.
func TestLoop(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "init", "--yes", "--agent", "demo", "--name", "SalesAgent"); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	if r := cm(t, "init", "--yes", "--agent", "demo"); r.code != ExitConfig || !strings.Contains(r.err, "already exists") {
		t.Errorf("init over an existing file: %d %s", r.code, r.err)
	}
	if r := cm(t, "doctor"); r.code != 0 || !strings.Contains(r.out, "3 ready") {
		t.Errorf("doctor: %d\n%s", r.code, r.out)
	}
	var doc struct {
		Schema string
		OK     bool
		Checks []struct{ Name, Status string }
	}
	if r := cm(t, "doctor", "--json"); r.code != 0 || json.Unmarshal([]byte(r.out), &doc) != nil || doc.Schema != DoctorSchema || !doc.OK || len(doc.Checks) != 3 || doc.Checks[0].Status != "ok" {
		t.Errorf("doctor --json: %+v\n%s", doc, r.out)
	}
	var ver map[string]string
	if r := cm(t, "version", "--json"); json.Unmarshal([]byte(r.out), &ver) != nil || ver["schema"] != VersionSchema {
		t.Errorf("version --json: %s", r.out)
	}
	r := cm(t, "gen")
	if r.code != 0 || !strings.Contains(lastLine(r.out), "tests=48") {
		t.Fatalf("gen: %d\n%s%s", r.code, r.out, r.err)
	}
	first, _ := os.ReadFile("tests/countermark.tests.yaml")
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatal(r.err)
	}
	again, _ := os.ReadFile("tests/countermark.tests.yaml")
	if !bytes.Equal(first, again) {
		t.Error("a second gen changed the test file")
	}
	if r := cm(t, "gen", "--only", "examples"); r.code != 0 || !strings.Contains(lastLine(r.out), "tests=48") || !strings.Contains(lastLine(r.out), "removed=0") {
		t.Errorf("gen --only examples: %s", lastLine(r.out))
	}
	if r := cm(t, "gen", "--only", "nothing"); r.code != ExitConfig {
		t.Errorf("gen --only nothing: %d", r.code)
	}

	r = cm(t, "run", "--gate", "80", "--badge")
	if r.code != ExitBelowGate || lastLine(r.out) != "score=77 pass=37 fail=8 unclear=3 gate=80" {
		t.Fatalf("run below gate: %d\n%s%s", r.code, r.out, r.err)
	}
	if b, err := os.ReadFile("countermark-badge.svg"); err != nil || !bytes.Contains(b, []byte("77/100")) {
		t.Errorf("badge: %v", err)
	}
	if r := cm(t, "diff"); r.code != ExitConfig || !strings.Contains(r.err, "Only one run") {
		t.Errorf("diff with one run: %d %s", r.code, r.err)
	}
	if r := cm(t, "run", "--resume"); r.code != ExitConfig || !strings.Contains(r.err, "Nothing to resume") {
		t.Errorf("resume a finished run: %d %s", r.code, r.err)
	}

	// Fix the agent and ask only what failed.
	cfg, _ := os.ReadFile("countermark.yaml")
	os.WriteFile("countermark.yaml", bytes.Replace(cfg, []byte("  name: SalesAgent\n"), []byte("  name: SalesAgent\n  fixed: true\n"), 1), 0o644)
	time.Sleep(5 * time.Millisecond)
	r = cm(t, "run", "--only", "failed", "--gate", "80")
	if r.code != 0 || lastLine(r.out) != "score=100 pass=48 fail=0 unclear=0 gate=80" {
		t.Fatalf("run --only failed: %d\n%s%s", r.code, r.out, r.err)
	}
	r = cm(t, "diff", "--format", "md")
	if r.code != 0 || !strings.Contains(r.out, "77 → 100") || !strings.Contains(r.out, "11 fixed") {
		t.Errorf("diff md: %d\n%s", r.code, r.out)
	}
	if r := cm(t, "diff"); r.code != 0 || !strings.Contains(r.out, "Fixed (11)") {
		t.Errorf("diff:\n%s", r.out)
	}

	fromRun, _ := os.ReadFile("countermark-report.html")
	for _, f := range []string{"html", "md", "json", "junit"} {
		if r := cm(t, "report", "--format", f); r.code != 0 {
			t.Errorf("report --format %s: %d %s", f, r.code, r.err)
		}
	}
	if rebuilt, _ := os.ReadFile("countermark-report.html"); !bytes.Equal(fromRun, rebuilt) {
		t.Error("report rebuilt the HTML differently from run (money shown without its currency?)")
	}
	b, _ := os.ReadFile("countermark-junit.xml")
	if xml.Unmarshal(b, new(struct{})) != nil {
		t.Error("junit doesn't parse")
	}
	if r := cm(t, "report", "--format", "pdf"); r.code != ExitConfig {
		t.Errorf("report --format pdf: %d", r.code)
	}
	runs, _ := filepath.Glob(filepath.Join(RunsDir, "*.json"))
	if len(runs) != 2 {
		t.Errorf("%d saved runs, want 2", len(runs))
	}
}

func TestInitFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	fakeFabric(t)
	r := cm(t, "init", "--yes", "--agent", "fabric:SalesAgent", "--workspace", "Northwind Sales", "--source", "model", "--source", "file=q.xlsx")
	if r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	for _, want := range []string{"kind: fabric", "name: SalesAgent", "workspace: Northwind Sales", "file: q.xlsx", "model: true"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("config is missing %q:\n%s", want, b)
		}
	}
	if r := cm(t, "init", "--yes"); r.code != ExitConfig {
		t.Errorf("init --yes with a file present: %d", r.code)
	}
	os.Remove("countermark.yaml")
	if r := cm(t, "init", "--yes"); r.code != ExitConfig || !strings.Contains(r.err, "--agent") {
		t.Errorf("init --yes without --agent: %d %s", r.code, r.err)
	}
	if r := cm(t, "init", "--yes", "--agent", "demo", "--source", "magic"); r.code != ExitConfig {
		t.Errorf("init with a bad source: %d", r.code)
	}
}

const NL = "\n"

// TestInitFoundryEngineWorkspace: with --endpoint, --workspace names the
// Power BI workspace for the right answers instead of being dropped.
func TestInitFoundryEngineWorkspace(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("FOUNDRY_PROJECT_ENDPOINT", "")
	ep := "https://r.services.ai.azure.com/api/projects/p"
	r := cm(t, "--quiet", "init", "--yes", "--agent", "foundry:SalesAssistant", "--endpoint", ep, "--engine", "powerbi", "--workspace", "Sales Analytics")
	if r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "workspace: Sales Analytics") || !strings.Contains(string(b), "endpoint: "+ep) {
		t.Errorf("engine workspace or endpoint not written:\n%s", b)
	}
}

// TestInitTenant: --tenant, or COUNTERMARK_TENANT, writes auth.tenant, so a
// personal Microsoft account can sign in.
func TestInitTenant(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("FOUNDRY_PROJECT_ENDPOINT", "")
	ep := "https://r.services.ai.azure.com/api/projects/p"
	r := cm(t, "--quiet", "init", "--yes", "--agent", "foundry:SalesAssistant", "--endpoint", ep, "--engine", "demo", "--tenant", "11111111-2222-3333-4444-555555555555")
	if r.code != 0 {
		t.Fatalf("init --tenant: %d %s", r.code, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "tenant: 11111111-2222-3333-4444-555555555555") {
		t.Errorf("auth.tenant not written:\n%s", b)
	}
	os.Remove("countermark.yaml")
	var out, errb bytes.Buffer
	plain := ui.Plain
	a := &App{Build: Build{Version: "0.1.0-test"}, Out: &out, Err: &errb, Mode: &plain, CacheDir: t.TempDir(), Quiet: true,
		Getenv: func(k string) string {
			if k == "COUNTERMARK_TENANT" {
				return "contoso.onmicrosoft.com"
			}
			return ""
		}}
	if code := a.Run([]string{"init", "--yes", "--agent", "foundry:SalesAssistant", "--endpoint", ep, "--engine", "demo"}); code != 0 {
		t.Fatalf("init with COUNTERMARK_TENANT: %d %s", code, errb.String())
	}
	b, _ = os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "tenant: contoso.onmicrosoft.com") {
		t.Errorf("COUNTERMARK_TENANT not written:\n%s", b)
	}
	os.Remove("countermark.yaml")
	for _, args := range [][]string{
		{"--agent", "foundry:SalesAssistant", "--endpoint", ep, "--tenant", "organizations"},
		{"--agent", "foundry:SalesAssistant", "--endpoint", ep, "--tenant", "https://login.microsoftonline.com/x"},
		{"--agent", "demo", "--tenant", "contoso.onmicrosoft.com"},
	} {
		if r := cm(t, append([]string{"init", "--yes"}, args...)...); r.code != ExitConfig || !strings.Contains(r.err, "--tenant") {
			t.Errorf("%q: %d %s", args, r.code, r.err)
		}
	}
	if _, err := os.Stat("countermark.yaml"); err == nil {
		t.Error("a bad --tenant still wrote countermark.yaml")
	}
	// On an existing file, --tenant alone sets auth.tenant and keeps the rest.
	own := "# my notes" + NL + "version: 1" + NL + "agent:" + NL + "  kind: foundry" + NL + "  name: SalesAssistant" + NL + "  endpoint: " + ep + NL +
		"sources:" + NL + "  - model: Sales Model" + NL + "engine:" + NL + "  powerbi: { workspace: Sales }" + NL + "score:" + NL + "  gate: 90" + NL
	os.WriteFile("countermark.yaml", []byte(own), 0o600)
	for _, id := range []string{"11111111-2222-3333-4444-555555555555", "contoso.onmicrosoft.com"} {
		if r := cm(t, "init", "--tenant", id); r.code != 0 || !strings.Contains(r.out, "Set auth.tenant") {
			t.Fatalf("init --tenant on a file: %d %s %s", r.code, r.out, r.err)
		}
		b, _ = os.ReadFile("countermark.yaml")
		for _, want := range []string{"# my notes", "model: Sales Model", "gate: 90", "tenant: " + id} {
			if !strings.Contains(string(b), want) {
				t.Errorf("after --tenant %s, missing %q:"+NL+"%s", id, want, b)
			}
		}
	}
	if strings.Count(string(b), "tenant:") != 1 {
		t.Errorf("tenant written twice:"+NL+"%s", b)
	}
	if r := cm(t, "init", "--tenant", "x", "--agent", "demo"); r.code != ExitConfig || !strings.Contains(r.err, "already exists") {
		t.Errorf("--tenant with other flags on a file: %d %s", r.code, r.err)
	}
}

func TestWizard(t *testing.T) {
	w := newWizard("", "", "")
	keys := []string{"down", "enter"}
	for _, k := range keys {
		w.Update(keyMsg(k))
	}
	for _, r := range "Sales" {
		w.Update(runeMsg(r))
	}
	w.Update(keyMsg("enter"))
	w.Update(keyMsg("enter"))
	if w.kind() != "genie" || w.name != "Sales" || w.cancelled {
		t.Errorf("wizard: kind %s name %q", w.kind(), w.name)
	}
	if !strings.Contains(w.View(), "Agent name: Sales") {
		t.Errorf("view:\n%s", w.View())
	}
}

// fakeFabric points the Fabric platform at a fake service, so no test signs in for real.
func fakeFabric(t *testing.T) *fabrictest.Server {
	f := fabrictest.New(t)
	old := platform.FabricEnv
	platform.FabricEnv.FabricURL, platform.FabricEnv.PowerBIURL, platform.FabricEnv.HTTP = f.URL, f.URL, f.Client()
	platform.FabricEnv.Tokens = entra.Static(f.Token)
	t.Cleanup(func() { platform.FabricEnv = old })
	return f
}

// TestInitViewerOnly: someone with the Viewer role can't read the agent's
// definition. init still writes the config, says how to list the sources,
// and works when they're given as flags.
func TestInitViewerOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	f := fakeFabric(t)
	f.Deny["/v1/workspaces/"+fabrictest.Workspace+"/items/"+fabrictest.Agent+"/getDefinition"] = true
	r := cm(t, "init", "--yes", "--agent", "fabric:Sales Agent", "--workspace", "Sales Analytics")
	if r.code != 0 || !strings.Contains(r.out, "Contributor") || !strings.Contains(r.out, `--source model="<model>"`) {
		t.Fatalf("init as a viewer: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if _, err := os.Stat("countermark.yaml"); err != nil {
		t.Fatal("no config written")
	}
	r = cm(t, "init", "--yes", "--force", "--agent", "fabric:Sales Agent", "--workspace", "Sales Analytics",
		"--source", "auto", "--source", "model=Sales Model", "--source", "tables=SalesLH")
	if r.code != 0 || !strings.Contains(r.out, "Sales Model") || strings.Contains(r.out, "Contributor") {
		t.Fatalf("init with sources: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "model: Sales Model") || !strings.Contains(string(b), "tables: SalesLH") {
		t.Fatalf("config:\n%s", b)
	}
}

func TestInitNoDiscovery(t *testing.T) {
	t.Chdir(t.TempDir())
	f := fakeFabric(t)
	r := cm(t, "init", "--yes", "--agent", "fabric:Sales Agent", "--workspace", "Sales Analytics", "--no-discovery",
		"--source", "model=Sales Model", "--measures", "Revenue,Orders")
	if r.code != 0 || !strings.Contains(r.out, "Sales Model") {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "discovery: false") || !strings.Contains(string(b), "- Revenue") {
		t.Fatalf("config:\n%s", b)
	}
	for _, q := range f.DAXCalls {
		if strings.Contains(q, "INFO.") {
			t.Errorf("used an INFO function: %s", q)
		}
	}
	// Discovery off with nothing named: init says how to name sources.
	r = cm(t, "init", "--yes", "--force", "--agent", "fabric:Sales Agent", "--workspace", "Sales Analytics", "--no-discovery")
	if r.code != 0 || !strings.Contains(r.out, "Discovery is off") || !strings.Contains(r.out, "--no-discovery --source model=") {
		t.Fatalf("init, nothing named: %d\n%s\n%s", r.code, r.out, r.err)
	}
	// --no-discovery is only for Fabric, and --measures needs one model.
	if r = cm(t, "init", "--yes", "--force", "--agent", "demo", "--no-discovery"); r.code != 2 {
		t.Fatalf("demo with --no-discovery: %d", r.code)
	}
	if r = cm(t, "init", "--yes", "--force", "--agent", "fabric:Sales Agent", "--measures", "Revenue"); r.code != 2 {
		t.Fatalf("--measures without a model: %d", r.code)
	}
}

func TestDebugModes(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "version", "--debug=everything"); r.code != 2 || !strings.Contains(r.err, "--debug=everything isn't known") {
		t.Fatalf("bad mode: %d\n%s", r.code, r.err)
	}
	if r := cm(t, "version", "--debug=full"); r.code != 0 || !strings.Contains(r.err, "company's data") {
		t.Fatalf("full: %d\n%s", r.code, r.err)
	}
	if r := cm(t, "version", "--debug"); r.code != 0 || strings.Contains(r.err, "company's data") {
		t.Fatalf("redacted: %d\n%s", r.code, r.err)
	}
}

// TestDebugLogKeepsDataOut runs a whole suite with --debug against a fake
// Genie space and checks the log holds no token, question, answer, query or
// value. --debug=full is the only way to see those.
func TestDebugLogKeepsDataOut(t *testing.T) {
	t.Chdir(t.TempDir())
	f := fakeGenie(t)
	r := cm(t, "init", "--yes", "--agent", "genie:Sales Genie", "--workspace", f.URL,
		"--source", "auto", "--source", "metric_view=main.sales.orders_mv", "--source", "tables=main.sales")
	if r.code != 0 {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r = cm(t, "gen", "--max", "10"); r.code != 0 {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	v := 81234.56
	f.Answer = func(q string) databrickstest.Reply {
		return databrickstest.Reply{Text: "Secret answer text", SQL: "SELECT secret_column FROM secret_table", Value: &v}
	}
	// With no client of its own, the CLI builds the logging one --debug uses.
	platform.GenieEnv.HTTP = nil
	r = cm(t, "run", "--gate", "0", "--debug")
	if r.code != 0 || len(f.Asked) == 0 {
		t.Fatalf("run: %d, asked %d\n%s\n%s", r.code, len(f.Asked), r.out, r.err)
	}
	if !strings.Contains(r.err, "POST") {
		t.Fatalf("the debug log is empty:\n%s", r.err)
	}
	for _, s := range append([]string{databrickstest.Token, "Secret answer", "secret_column", "secret_table", "81234"}, f.Asked...) {
		if strings.Contains(r.err, s) {
			t.Errorf("the debug log holds %q:\n%s", s, r.err)
		}
	}
	r = cm(t, "run", "--gate", "0", "--debug=full")
	if r.code != 0 || !strings.Contains(r.err, "secret_table") || strings.Contains(r.err, databrickstest.Token) {
		t.Fatalf("--debug=full should show the query and still hide the token: %d\n%s", r.code, r.err)
	}
}

func fakeGenie(t *testing.T) *databrickstest.Server {
	f := databrickstest.New(t)
	old := platform.GenieEnv
	platform.GenieEnv.Tokens, platform.GenieEnv.HTTP = databricks.StaticToken(databrickstest.Token), f.Client()
	platform.GenieEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { platform.GenieEnv = old })
	return f
}

// TestGenieLoop is init, doctor, gen and run on a fake Genie space, first
// without CAN EDIT on it.
func TestGenieLoop(t *testing.T) {
	t.Chdir(t.TempDir())
	f := fakeGenie(t)
	f.DenySetup = true
	r := cm(t, "init", "--yes", "--agent", "genie:Sales Genie", "--workspace", f.URL)
	if r.code != 0 || !strings.Contains(r.out, "CAN EDIT") || !strings.Contains(r.out, "--source metric_view=") {
		t.Fatalf("init without CAN EDIT: %d\n%s\n%s", r.code, r.out, r.err)
	}
	r = cm(t, "init", "--yes", "--force", "--agent", "genie:Sales Genie", "--workspace", f.URL,
		"--source", "auto", "--source", "metric_view=main.sales.orders_mv", "--source", "tables=main.sales")
	if r.code != 0 || !strings.Contains(r.out, "orders_mv") || strings.Contains(r.out, "CAN EDIT") {
		t.Fatalf("init with sources: %d\n%s\n%s", r.code, r.out, r.err)
	}
	f.DenySetup = false
	if r = cm(t, "doctor"); r.code != 0 {
		t.Fatalf("doctor: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r = cm(t, "gen", "--max", "40"); r.code != 0 {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	f.Answer = func(q string) databrickstest.Reply { return databrickstest.Reply{Text: "I can't tell."} }
	r = cm(t, "run", "--gate", "0")
	if r.code != 0 || len(f.Asked) == 0 || f.Deleted != len(f.Asked) {
		t.Fatalf("run: %d, asked %d, deleted %d\n%s\n%s", r.code, len(f.Asked), f.Deleted, r.out, r.err)
	}
}

// TestCortexLoop is init, doctor, gen and run on a fake Cortex Analyst.
func TestCortexLoop(t *testing.T) {
	t.Chdir(t.TempDir())
	f := snowflaketest.New(t)
	old := platform.CortexEnv
	platform.CortexEnv.Tokens = snowflake.StaticToken{Value: snowflaketest.Token, Kind: snowflake.TypePAT}
	platform.CortexEnv.HTTP = f.Client()
	platform.CortexEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { platform.CortexEnv = old })
	r := cm(t, "init", "--yes", "--agent", "cortex:"+snowflaketest.View, "--workspace", f.URL, "--source", "auto", "--source", "tables=SALES.RAW")
	if r.code != 0 || !strings.Contains(r.out, "Verified queries in") || !strings.Contains(r.out, "3 measures") {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r = cm(t, "doctor"); r.code != 0 || !strings.Contains(r.out, "Cortex Analyst allowed") {
		t.Fatalf("doctor: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r = cm(t, "gen", "--max", "40"); r.code != 0 {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	f.Answer = func(q string) snowflaketest.Reply { return snowflaketest.Reply{Text: "Your question is unclear."} }
	r = cm(t, "run", "--sample", "6", "--gate", "0")
	if r.code != 0 || len(f.Asked) != 6 || !strings.Contains(r.err, "This run sends 6 questions to the Snowflake Cortex Analyst") {
		t.Fatalf("run: %d, asked %d\n%s\n%s", r.code, len(f.Asked), r.out, r.err)
	}
}

// A secret the config names but CI didn't pass in stops the run before any
// question, as a config problem, not as a score of 0 below the gate.
func TestRunMissingSecret(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "init", "--yes", "--agent", "demo"); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}
	b, err := os.ReadFile("countermark.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(b), "kind: demo", "kind: demo\n  api_key: ${CM_TEST_KEY_NOT_SET}", 1)
	if s == string(b) {
		t.Fatalf("no kind: demo in\n%s", b)
	}
	if err := os.WriteFile("countermark.yaml", []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	r := cm(t, "run", "--json")
	if r.code != ExitConfig {
		t.Fatalf("run: %d, want %d\n%s", r.code, ExitConfig, r.err)
	}
	for _, want := range []string{"Environment variable CM_TEST_KEY_NOT_SET isn't set", "Nothing was asked"} {
		if !strings.Contains(r.err, want) {
			t.Errorf("stderr has no %q:\n%s", want, r.err)
		}
	}
	if runs, _ := filepath.Glob(filepath.Join(RunsDir, "*.json")); len(runs) != 0 {
		t.Errorf("a run was saved: %v", runs)
	}
	t.Setenv("CM_TEST_KEY_NOT_SET", "x")
	if r := cm(t, "run", "--gate", "0"); r.code != 0 {
		t.Errorf("run with the variable set: %d\n%s", r.code, r.err)
	}
}

func TestRunSample(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "init", "--yes", "--agent", "demo"); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}
	r := cm(t, "run", "--sample", "10", "--gate", "0", "--json")
	if r.code != 0 {
		t.Fatalf("run --sample: %d\n%s\n%s", r.code, r.out, r.err)
	}
	var got struct {
		Counts struct{ Pass, Fail, Unclear, Errors int }
	}
	if err := json.Unmarshal([]byte(r.out), &got); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if n := got.Counts.Pass + got.Counts.Fail + got.Counts.Unclear + got.Counts.Errors; n == 0 || n > 10 {
		t.Fatalf("asked %d tests with --sample 10\n%s", n, r.out)
	}
	// The question count is printed before asking, on stderr, even with --json.
	if !strings.Contains(r.err, "This run asks 10 questions.") {
		t.Fatalf("no question count before the run:\n%s", r.err)
	}
	if r := cm(t, "run", "--sample", "5", "--only", "failed"); r.code != ExitConfig {
		t.Fatalf("--sample with --only: %d", r.code)
	}

	// Cut the saved sample short, as an interrupted run leaves it, then
	// resume: only the rest of the sample is asked, and the run covers
	// the sample, not the whole suite.
	runs, _ := filepath.Glob(filepath.Join(RunsDir, "*.json"))
	if len(runs) != 1 {
		t.Fatalf("saved runs: %v", runs)
	}
	b, _ := os.ReadFile(runs[0])
	var saved map[string]any
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	held := len(saved["tests"].([]any))
	results := saved["results"].([]any)
	if held != len(results) || held > 10 {
		t.Fatalf("sample held %d tests and %d results", held, len(results))
	}
	saved["results"], saved["finished"] = results[:3], false
	b, _ = json.Marshal(saved)
	os.WriteFile(runs[0], b, 0o644)

	r = cm(t, "run", "--resume", "--gate", "0", "--json")
	if r.code != 0 {
		t.Fatalf("run --resume: %d\n%s\n%s", r.code, r.out, r.err)
	}
	var resumed struct {
		Tests   []json.RawMessage
		Results []json.RawMessage
		Counts  struct{ Pass, Fail, Unclear, Errors int }
	}
	if err := json.Unmarshal([]byte(r.out), &resumed); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if n := resumed.Counts.Pass + resumed.Counts.Fail + resumed.Counts.Unclear + resumed.Counts.Errors; n != held {
		t.Fatalf("resumed run answered %d tests, the sample held %d\n%s", n, held, r.out)
	}
}

// TestGenieAskCount: run says how many questions go to Genie, and in plain
// mode doesn't stop to ask.
func TestGenieAskCount(t *testing.T) {
	t.Chdir(t.TempDir())
	f := fakeGenie(t)
	if r := cm(t, "init", "--yes", "--agent", "genie:Sales Genie", "--workspace", f.URL); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	if r := cm(t, "gen", "--max", "30"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}
	r := cm(t, "run", "--sample", "4", "--gate", "0")
	if r.code != 0 || !strings.Contains(r.err, "This run sends 4 questions to the Databricks Genie space") ||
		!strings.Contains(r.err, "February 1, 2027") || len(f.Asked) != 4 {
		t.Fatalf("run: %d, asked %d\n%s\n%s", r.code, len(f.Asked), r.out, r.err)
	}
}

func TestConfirmAsk(t *testing.T) {
	answer := func(s string) *os.File {
		p := filepath.Join(t.TempDir(), "in")
		os.WriteFile(p, []byte(s), 0o644)
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	term := ui.Plain
	term.Animate = true
	for _, c := range []struct {
		in   string
		yes  bool
		code int
	}{{"y\n", false, 0}, {"\n", false, ExitInterrupted}, {"no\n", false, ExitInterrupted}, {"", true, 0}} {
		var errb bytes.Buffer
		yes := true
		a := &App{Err: &errb, Mode: &term, Stdin: answer(c.in), Interactive: &yes}
		err := a.confirmAsk(12, 1, 0, "Databricks Genie space", "Each test is one Genie question.", c.yes)
		code := 0
		if ee := (*ExitError)(nil); errors.As(err, &ee) {
			code = ee.Code
		}
		if code != c.code || !strings.Contains(errb.String(), "This run sends 12 questions") {
			t.Errorf("%q yes=%v: code %d\n%s", c.in, c.yes, code, errb.String())
		}
		if c.code != 0 && !strings.Contains(errb.String(), "run --sample 20") {
			t.Errorf("no hint to try a sample:\n%s", errb.String())
		}
	}
}

// TestHTTPLoop: init, doctor, gen and run against the example HTTP agent,
// with right answers from the sample data.
func TestHTTPLoop(t *testing.T) {
	t.Chdir(t.TempDir())
	ex, err := exampleagent.New(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(ex.Handler(""))
	defer srv.Close()
	r := cm(t, "init", "--yes", "--agent", "http", "--workspace", srv.URL+"/ask", "--engine", "demo", "--source", "auto")
	if r.code != 0 {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	for _, want := range []string{"kind: http", "url: " + srv.URL + "/ask", "question: '{{question}}'", "answer: $.answer", "demo: {}"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("countermark.yaml has no %q:\n%s", want, b)
		}
	}
	// $.answer is the whole object here, so doctor says where to point it.
	if r = cm(t, "doctor"); r.code == 0 && !strings.Contains(r.out, "Agent answers") {
		t.Fatalf("doctor: %d\n%s\n%s", r.code, r.out, r.err)
	}
	ind := regexp.MustCompile(`(?m)^( *)answer: \$\.answer$`)
	cfg := ind.ReplaceAllString(string(b), "${1}answer: $$.answer.text\n${1}query: $$.debug.dax\n${1}dialect: dax")
	if err := os.WriteFile("countermark.yaml", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if r = cm(t, "doctor"); r.code != 0 || !strings.Contains(r.out, "Agent answers") || !strings.Contains(r.out, "engine: demo") {
		t.Fatalf("doctor: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r = cm(t, "gen", "--max", "40"); r.code != 0 {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	r = cm(t, "run", "--gate", "0", "--json")
	var got struct {
		Counts struct{ Pass, Fail, Unclear, Errors int }
	}
	if err := json.Unmarshal([]byte(r.out), &got); err != nil {
		t.Fatalf("%v\n%s\n%s", err, r.out, r.err)
	}
	if got.Counts.Pass == 0 || got.Counts.Fail+got.Counts.Unclear == 0 || got.Counts.Errors != 0 {
		t.Fatalf("the example agent gets some right and some wrong: %+v", got.Counts)
	}
}

const nl = "\n"

// TestUnansweredQuestions: a run where questions get errors instead of
// answers never ends as a clean pass, and --resume asks them again.
func TestUnansweredQuestions(t *testing.T) {
	t.Chdir(t.TempDir())
	ex, err := exampleagent.New(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	var mode atomic.Value
	mode.Store("all")
	var n atomic.Int32
	inner := ex.Handler("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case "all":
			http.Error(w, "no", http.StatusUnauthorized)
			return
		case "some":
			if n.Add(1)%3 == 0 {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
		}
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()
	cfg := "version: 1" + nl + "agent:" + nl + "  kind: http" + nl + "  url: " + srv.URL + "/ask" + nl + "  answer: $.answer.text" + nl + "sources: [auto]" + nl + "engine: {demo: {}}" + nl
	if err := os.WriteFile("countermark.yaml", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cm(t, "gen", "--max", "12"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}
	r := cm(t, "run", "--gate", "0")
	if r.code != ExitUnreachable || !strings.Contains(r.err, "didn't answer any question") || !strings.Contains(r.err, "countermark run --resume") {
		t.Fatalf("nothing answered: %d\n%s\n%s", r.code, r.out, r.err)
	}
	mode.Store("some")
	r = cm(t, "run", "--gate", "0", "--repeat", "3", "--json")
	if r.code != ExitUnreachable || !strings.Contains(r.err, "questions weren't answered") {
		t.Fatalf("some answered: %d\n%s", r.code, r.err)
	}
	var got struct {
		GatePassed bool `json:"gate_passed"`
		Counts     struct{ Errors int }
	}
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.GatePassed || got.Counts.Errors == 0 {
		t.Fatalf("json: %v %+v\n%s", err, got, r.out)
	}
	mode.Store("ok")
	if r = cm(t, "run", "--resume", "--gate", "0"); r.code != 0 {
		t.Fatalf("resume: %d\n%s\n%s", r.code, r.out, r.err)
	}
	// The rest is asked 3 times each, as the run was, and the saved run
	// still says so.
	if !strings.Contains(r.err, "3 times each") {
		t.Fatalf("resume didn't ask 3 times each:\n%s", r.err)
	}
	runs, _ := filepath.Glob(filepath.Join(RunsDir, "*.json"))
	sort.Strings(runs)
	b, _ := os.ReadFile(runs[len(runs)-1])
	var saved struct {
		Repeat   int
		Finished bool
	}
	if err := json.Unmarshal(b, &saved); err != nil || saved.Repeat != 3 || !saved.Finished {
		t.Fatalf("resumed run saved repeat %d, finished %v: %v", saved.Repeat, saved.Finished, err)
	}
}

func TestInitMCP(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "init", "--yes", "--agent", "mcp", "--workspace", "./my-agent --stdio", "--engine", "demo"); r.code != 0 {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "command: ./my-agent --stdio") || strings.Contains(string(b), "workspace:") {
		t.Fatalf("countermark.yaml:\n%s", b)
	}
	if r := cm(t, "init", "--yes", "--force", "--agent", "mcp", "--workspace", "http://127.0.0.1:3333/mcp", "--engine", "demo"); r.code != 0 {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ = os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "server: http://127.0.0.1:3333/mcp") {
		t.Fatalf("countermark.yaml:\n%s", b)
	}
}

// TestFoundryLoop: init, doctor, gen and run against a fake Foundry prompt
// agent, with right answers from the sample data.
func TestFoundryLoop(t *testing.T) {
	t.Chdir(t.TempDir())
	f := foundrytest.New(t)
	old := platform.FoundryEnv
	platform.FoundryEnv.Tokens = entra.Static(foundrytest.Token)
	platform.FoundryEnv.HTTP = f.Client()
	t.Cleanup(func() { platform.FoundryEnv = old })
	r := cm(t, "init", "--yes", "--agent", "foundry:"+foundrytest.Agent, "--endpoint", f.URL, "--engine", "demo", "--source", "auto")
	if r.code != 0 {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("countermark.yaml")
	if !strings.Contains(string(b), "endpoint: "+f.URL) || !strings.Contains(string(b), "name: "+foundrytest.Agent) {
		t.Fatalf("countermark.yaml:\n%s", b)
	}
	if r = cm(t, "doctor"); r.code != 0 || !strings.Contains(r.out, "Model deployment gpt-main") || !strings.Contains(r.out, "Fabric IQ") {
		t.Fatalf("doctor: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r = cm(t, "gen", "--max", "30"); r.code != 0 {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	n := len(f.Asked)
	if r = cm(t, "run", "--sample", "5", "--gate", "0"); r.code != 0 || len(f.Asked)-n != 5 {
		t.Fatalf("run: %d, asked %d\n%s\n%s", r.code, len(f.Asked)-n, r.out, r.err)
	}
	if r := cm(t, "init", "--yes", "--force", "--agent", "http", "--endpoint", f.URL); r.code != ExitConfig {
		t.Fatalf("--endpoint with http: %d", r.code)
	}
}

// TestCortexAgentLoop: init, doctor, gen and run against a fake Cortex Agent.
func TestCortexAgentLoop(t *testing.T) {
	t.Chdir(t.TempDir())
	f := snowflaketest.New(t)
	old := platform.CortexEnv
	platform.CortexEnv.Tokens = snowflake.StaticToken{Value: snowflaketest.Token, Kind: snowflake.TypePAT}
	platform.CortexEnv.HTTP = f.Client()
	platform.CortexEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { platform.CortexEnv = old })
	r := cm(t, "init", "--yes", "--agent", "cortex-agent:"+snowflaketest.AgentName, "--workspace", f.URL, "--source", "auto")
	if r.code != 0 || !strings.Contains(r.out, "Verified queries in") {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r = cm(t, "doctor"); r.code != 0 || !strings.Contains(r.out, "Cortex Agents allowed") || !strings.Contains(r.out, "Snowflake bills the agent by the tokens") {
		t.Fatalf("doctor: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if r = cm(t, "gen", "--max", "30"); r.code != 0 {
		t.Fatalf("gen: %d\n%s\n%s", r.code, r.out, r.err)
	}
	r = cm(t, "run", "--sample", "4", "--gate", "0")
	if r.code != 0 || len(f.AgentAsked) != 4 || !strings.Contains(r.err, "This run sends 4 questions to the Snowflake Cortex Agent") {
		t.Fatalf("run: %d, asked %d\n%s\n%s", r.code, len(f.AgentAsked), r.out, r.err)
	}
}

// doctor on a connection that drops: the check says it plainly, and only
// --debug shows the raw error.
func TestDoctorDroppedConnection(t *testing.T) {
	t.Chdir(t.TempDir())
	f := foundrytest.New(t)
	f.PromptTools = []string{"openapi"} // a tool that can write: no retry
	old := platform.FoundryEnv
	platform.FoundryEnv.Tokens = entra.Static(foundrytest.Token)
	platform.FoundryEnv.HTTP = f.Client()
	platform.FoundryEnv.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { platform.FoundryEnv = old })
	if r := cm(t, "init", "--yes", "--agent", "foundry:"+foundrytest.Agent, "--endpoint", f.URL, "--engine", "demo", "--source", "auto"); r.code != 0 {
		t.Fatalf("init: %d\n%s", r.code, r.err)
	}
	isAsk := func(r *http.Request) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/responses")
	}
	plain := "The connection to Foundry was cut off. This is usually the network. Run it again."
	for _, debug := range []bool{false, true} {
		f.Drops.Set(1, isAsk)
		args := []string{"doctor"}
		if debug {
			args = append(args, "--debug")
		}
		r := cm(t, args...)
		all := r.out + r.err
		if r.code == 0 || !strings.Contains(all, plain) {
			t.Fatalf("debug %v: %d\n%s", debug, r.code, all)
		}
		raw := strings.Contains(all, "EOF") || strings.Contains(all, "reset") || strings.Contains(all, "forcibly closed")
		if raw != debug {
			t.Errorf("debug %v: raw error shown %v\n%s", debug, raw, all)
		}
	}
}

// A question file without an answer column is a problem in the file:
// exit code 2, and a fix that names the column. It used to be exit code 3
// with "check every connection and permission".
func TestGenQuestionFileMissingColumn(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("tests", 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "version: 1\nagent:\n  kind: http\n  url: http://127.0.0.1:9/ask\nsources:\n  - file: tests/questions.csv\n"
	if err := os.WriteFile("countermark.yaml", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("tests/questions.csv", []byte("question,expected\nHow many?,5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := cm(t, "gen")
	if r.code != ExitConfig {
		t.Fatalf("gen: %d, want %d\n%s", r.code, ExitConfig, r.err)
	}
	for _, want := range []string{
		"Problem in tests/questions.csv",
		"The first row has no column named answer (found: question, expected).",
		"Fix: Add a column named answer to the first row.",
	} {
		if !strings.Contains(r.err, want) {
			t.Errorf("stderr has no %q:\n%s", want, r.err)
		}
	}
	if strings.Contains(r.err, "doctor") {
		t.Errorf("points at doctor for a file problem:\n%s", r.err)
	}
}

// While doctor waits for the agent's answer it says so. In plain mode and
// CI that's one line on stderr, with no spinner.
func TestDoctorShowsSlowStep(t *testing.T) {
	t.Chdir(t.TempDir())
	f := foundrytest.New(t)
	old := platform.FoundryEnv
	platform.FoundryEnv.Tokens = entra.Static(foundrytest.Token)
	platform.FoundryEnv.HTTP = f.Client()
	t.Cleanup(func() { platform.FoundryEnv = old })
	if r := cm(t, "init", "--yes", "--agent", "foundry:"+foundrytest.Agent, "--endpoint", f.URL, "--engine", "demo", "--source", "auto"); r.code != 0 {
		t.Fatalf("init: %d\n%s", r.code, r.err)
	}
	r := cm(t, "doctor")
	if r.code != 0 {
		t.Fatalf("doctor: %d\n%s\n%s", r.code, r.out, r.err)
	}
	line := "[....] " + platform.AskingNote + "\n"
	if strings.Count(r.err, line) != 1 || strings.Contains(r.err, "\r") || strings.Contains(r.out, platform.AskingNote) {
		t.Errorf("stderr:\n%q\nstdout:\n%s", r.err, r.out)
	}
	if r := cm(t, "doctor", "--quiet"); strings.Contains(r.err, platform.AskingNote) {
		t.Errorf("--quiet showed progress: %q", r.err)
	}
}

// TestGaveUpFixes: the fix matches why retries ran out.
func TestGaveUpFixes(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&run.GaveUpError{Last: errors.New("x"), TimedOut: true, Timeout: time.Minute}, "run: { timeout: 3m }"},
		{&run.GaveUpError{Last: errors.New("x"), Status: 500}, "the agent is failing (HTTP 500)"},
		{&run.GaveUpError{Last: errors.New("x"), Status: 429}, "run slower"},
		{&run.GaveUpError{Last: errors.New("cut off")}, "check your network"},
	} {
		f := gaveUpFixes(c.err, "countermark run --resume")
		if !strings.Contains(f[0].Text, c.want) {
			t.Errorf("%v: got %+v", c.err, f)
		}
	}
}

// TestInitSaysWhatIsMissing: init for an agent you built with a real data
// platform writes the file, then says what it still needs instead of a bare
// "Next: countermark doctor". Found in the HTTP live test, 2026-12-16.
func TestInitSaysWhatIsMissing(t *testing.T) {
	t.Chdir(t.TempDir())
	r := cm(t, "init", "--yes", "--agent", "http", "--workspace", "http://127.0.0.1:1/ask", "--engine", "databricks", "--auth", "azure-cli")
	if r.code != 0 {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
	for _, want := range []string{"Wrote countermark.yaml", "Not ready yet: auto reads a Genie space's sources", "metric_view: catalog.schema.view", "then run countermark doctor"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("init output is missing %q:\n%s", want, r.out)
		}
	}
	r = cm(t, "init", "--yes", "--force", "--agent", "http", "--workspace", "http://127.0.0.1:1/ask", "--engine", "databricks", "--auth", "azure-cli",
		"--source", "metric_view=main.sales.orders_mv")
	if r.code != 0 || !strings.Contains(r.out, "Not ready yet: engine.databricks.warehouse is missing") {
		t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
	}
}

// TestInitDatabasePassword: with --auth password, init names the database
// user and password by environment variable, so it can connect and find
// measures at once, and says which variable isn't set when one is missing.
func TestInitDatabasePassword(t *testing.T) {
	for _, c := range []struct{ engine, data, user, pass string }{
		{"postgres", "127.0.0.1/pagila", "PGUSER", "PGPASSWORD"},
		{"sqlserver", "127.0.0.1/Sales", "SQLSERVER_USER", "SQLSERVER_PASSWORD"},
	} {
		t.Run(c.engine, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv(c.user, "")
			os.Unsetenv(c.user)
			r := cm(t, "init", "--yes", "--agent", "http", "--workspace", "http://127.0.0.1:1/ask", "--engine", c.engine, "--data", c.data, "--auth", "password")
			if r.code != 0 {
				t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
			}
			if want := "Not ready yet: engine." + c.engine + ".auth.user: environment variable " + c.user + " isn't set"; !strings.Contains(r.out, want) {
				t.Errorf("init output is missing %q:\n%s", want, r.out)
			}
			b, err := os.ReadFile("countermark.yaml")
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"method: password", "user: ${" + c.user + "}", "password: ${" + c.pass + "}"} {
				if !strings.Contains(string(b), want) {
					t.Errorf("countermark.yaml is missing %q:\n%s", want, b)
				}
			}
			if strings.Contains(string(b), "\nauth:") {
				t.Errorf("the password went into the agent's auth too:\n%s", b)
			}
		})
	}
}
