// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"os"
	"strings"
	"testing"
)

const ciHTTPConfig = "version: 1\nagent:\n  kind: http\n  url: https://agent.example.com/ask\n  answer: $.answer\n" +
	"  headers:\n    Authorization: Bearer ${AGENT_TOKEN}\nsources: [auto]\nengine: {demo: {}}\n"

const ciFabricConfig = "version: 1\nagent:\n  kind: fabric\n  name: Sales Agent\n  workspace: Sales\nsources: [auto]\nauth:\n  method: %s\n"

func writeTests(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll("tests", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("tests/countermark.tests.yaml", []byte("version: 1\ntests: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCIInitGitHub(t *testing.T) {
	t.Chdir(t.TempDir())
	os.WriteFile("countermark.yaml", []byte(ciHTTPConfig), 0o644)
	if r := cm(t, "ci", "init", "--provider", "github"); r.code != ExitConfig || !strings.Contains(r.err, "countermark gen") {
		t.Errorf("ci init with no tests file: %d %s", r.code, r.err)
	}
	writeTests(t)
	r := cm(t, "ci", "init", "--provider", "github")
	if r.code != 0 || !strings.Contains(r.out, "AGENT_TOKEN") || !strings.Contains(r.out, "doctor --ci") {
		t.Fatalf("ci init: %d\n%s%s", r.code, r.out, r.err)
	}
	b, err := os.ReadFile(".github/workflows/countermark.yml")
	if err != nil {
		t.Fatal(err)
	}
	wf := string(b)
	for _, want := range []string{"countermark-dev/setup-countermark@v1", "gate: 75", "AGENT_TOKEN: ${{ secrets.AGENT_TOKEN }}", "pull-requests: write"} {
		if !strings.Contains(wf, want) {
			t.Errorf("workflow lacks %q:\n%s", want, wf)
		}
	}
	for _, not := range []string{"azure/login", "id-token", "version: 0.1.0-test", "working-directory"} {
		if strings.Contains(wf, not) {
			t.Errorf("workflow has %q:\n%s", not, wf)
		}
	}
	if r := cm(t, "ci", "init", "--provider", "github"); r.code != ExitConfig || !strings.Contains(r.err, "--force") {
		t.Errorf("ci init over a workflow: %d %s", r.code, r.err)
	}
	if r := cm(t, "ci", "init", "--provider", "github", "--force", "--gate", "90"); r.code != 0 {
		t.Errorf("ci init --force: %d %s", r.code, r.err)
	}
	if b, _ := os.ReadFile(".github/workflows/countermark.yml"); !strings.Contains(string(b), "gate: 90") {
		t.Errorf("--gate 90 not written:\n%s", b)
	}
	if r := cm(t, "ci", "init", "--provider", "gitlab"); r.code != ExitConfig || !strings.Contains(r.err, "github or azure-devops") {
		t.Errorf("unknown provider: %d %s", r.code, r.err)
	}
}

func TestCIInitAzure(t *testing.T) {
	t.Chdir(t.TempDir())
	writeTests(t)
	os.WriteFile("countermark.yaml", []byte(strings.Replace(ciFabricConfig, "%s", "azure-cli", 1)), 0o644)
	r := cm(t, "ci", "init", "--provider", "github", "--stdout")
	if r.code != 0 || !strings.Contains(r.out, "azure/login@v3") || !strings.Contains(r.out, "id-token: write") {
		t.Errorf("fabric with azure-cli on GitHub: %d\n%s%s", r.code, r.out, r.err)
	}
	if _, err := os.Stat(".github"); err == nil {
		t.Error("--stdout wrote a file")
	}
	r = cm(t, "ci", "init", "--provider", "azure-devops")
	if r.code != 0 || !strings.Contains(r.out, "semantic model") || !strings.Contains(r.out, "service connection") {
		t.Errorf("fabric on Azure DevOps: %d\n%s%s", r.code, r.out, r.err)
	}
	b, _ := os.ReadFile("azure-pipelines-countermark.yml")
	if !strings.Contains(string(b), "AzureCLI@2") || !strings.Contains(string(b), "countermark run --gate 75") {
		t.Errorf("pipeline:\n%s", b)
	}

	// Signed in as a person: the workflow is still written, with the fix.
	os.WriteFile("countermark.yaml", []byte(strings.Replace(ciFabricConfig, "%s", "user", 1)), 0o644)
	r = cm(t, "ci", "init", "--provider", "github", "--force")
	if r.code != 0 || !strings.Contains(r.out, "Fix before the first run") || !strings.Contains(r.out, "auth.method: azure-cli") {
		t.Errorf("fabric as a user: %d\n%s%s", r.code, r.out, r.err)
	}
}

func TestDoctorCI(t *testing.T) {
	t.Chdir(t.TempDir())
	writeTests(t)
	// A person's sign-in fails before any connection is tried.
	os.WriteFile("countermark.yaml", []byte(strings.Replace(ciFabricConfig, "%s", "user", 1)), 0o644)
	r := cm(t, "doctor", "--ci")
	if r.code != ExitConfig || !strings.Contains(r.out, "Sign-in works with nobody there") || !strings.Contains(r.out, "azure-cli") {
		t.Errorf("doctor --ci as a user: %d\n%s%s", r.code, r.out, r.err)
	}
	// A missing secret is named.
	os.WriteFile("countermark.yaml", []byte(ciHTTPConfig), 0o644)
	r = cm(t, "doctor", "--ci")
	if r.code != ExitConfig || !strings.Contains(r.out, "missing: AGENT_TOKEN") {
		t.Errorf("doctor --ci without the secret: %d\n%s%s", r.code, r.out, r.err)
	}
}

func TestPlanCI(t *testing.T) {
	if v := ciVersion("v0.2.6"); v != "0.2.6" {
		t.Errorf("ciVersion(v0.2.6) = %q", v)
	}
	if v := ciVersion("dev"); v != "" {
		t.Errorf("ciVersion(dev) = %q", v)
	}
}
