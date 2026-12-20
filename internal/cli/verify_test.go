// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type verifyOut struct {
	Schema string
	Same   bool
	Checks []verifyCheck
}

func verifyJSON(t *testing.T, args ...string) (int, verifyOut) {
	t.Helper()
	r := cm(t, append([]string{"verify", "--json"}, args...)...)
	var v verifyOut
	if r.code != ExitConfig {
		if err := json.Unmarshal([]byte(r.out), &v); err != nil {
			t.Fatalf("verify --json: %v\n%s%s", err, r.out, r.err)
		}
	}
	return r.code, v
}

func status(v verifyOut, name string) string {
	for _, c := range v.Checks {
		if strings.EqualFold(c.Name, name) || strings.HasPrefix(strings.ToLower(c.Name), strings.ToLower(name)) {
			return c.Status
		}
	}
	return "missing"
}

// TestVerify is the trust contract's check that a report can be proved:
// the same files, data and answers give "same", and any change is named.
func TestVerify(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "init", "--yes", "--agent", "demo", "--name", "SalesAgent"); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %s", r.err)
	}
	if r := cm(t, "run"); r.code != 0 {
		t.Fatalf("run: %d %s", r.code, r.err)
	}
	if r := cm(t, "report", "--format", "json"); r.code != 0 {
		t.Fatalf("report: %s", r.err)
	}
	reports, _ := filepath.Glob("*.json")
	if len(reports) != 1 {
		t.Fatalf("json reports: %v", reports)
	}
	report := reports[0]

	code, v := verifyJSON(t, report)
	if code != 0 || !v.Same || v.Schema != VerifySchema {
		t.Fatalf("clean verify: %d %+v", code, v)
	}
	for _, c := range []string{"countermark version", "config", "tests", "data", "score"} {
		if s := status(v, c); s != "same" {
			t.Errorf("%s: %s", c, s)
		}
	}
	runs, _ := filepath.Glob(filepath.Join(RunsDir, "*.json"))
	if code, v := verifyJSON(t, runs[0], "--offline"); code != 0 || status(v, "data") != "not-checked" || status(v, "score") != "same" {
		t.Errorf("offline verify of the saved run: %d %+v", code, v)
	}

	// A changed score in the saved run is caught.
	b, _ := os.ReadFile(runs[0])
	var run map[string]any
	json.Unmarshal(b, &run)
	run["score"] = run["score"].(float64) + 5
	tampered, _ := json.Marshal(run)
	os.WriteFile("tampered.json", tampered, 0o644)
	if code, v := verifyJSON(t, "tampered.json", "--offline"); code != ExitBelowGate || status(v, "score") != "changed" {
		t.Errorf("tampered score: %d %+v", code, v)
	}

	// A changed config is caught.
	cfg, _ := os.ReadFile("countermark.yaml")
	os.WriteFile("countermark.yaml", bytes.Replace(cfg, []byte("  name: SalesAgent\n"), []byte("  name: SalesAgent\n  fixed: true\n"), 1), 0o644)
	if code, v := verifyJSON(t, report); code != ExitBelowGate || status(v, "config") != "changed" {
		t.Errorf("changed config: %d %+v", code, v)
	}

	if r := cm(t, "verify", "nothing.json"); r.code != ExitConfig || !strings.Contains(r.err, "Fix") {
		t.Errorf("missing file: %d %s", r.code, r.err)
	}
}
