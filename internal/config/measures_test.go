// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func measureNode(t *testing.T, src string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Content[0]
}

// TestAddMeasures checks discovered measures are appended, hand-written ones
// win on a name clash, comments survive, and broken files are refused.
func TestAddMeasures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "countermark.yaml")
	src := "version: 1\n# the agent\nagent:\n  kind: demo\nengine:\n  postgres:\n    host: db\n    measures:\n      - name: Revenue # mine\n        expr: SUM(net)\n        table: orders\n"
	os.WriteFile(path, []byte(src), 0o644)
	added, err := AddMeasures(path, "postgres", []*yaml.Node{
		measureNode(t, "name: revenue\nexpr: SUM(amount)\ntable: orders\n"),
		measureNode(t, "name: Orders\nexpr: COUNT(*)\ntable: orders\ngrade: C\n"),
		measureNode(t, "expr: COUNT(*)\n"),
	})
	if err != nil || !reflect.DeepEqual(added, []string{"Orders"}) {
		t.Fatalf("added %v, %v", added, err)
	}
	b, _ := os.ReadFile(path)
	for _, want := range []string{"# the agent", "SUM(net)", "# mine", "name: Orders", "grade: C"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "SUM(amount)") {
		t.Error("a discovered measure replaced a hand-written one")
	}

	// A file with no engine block gets one.
	os.WriteFile(path, []byte("version: 1\nagent:\n  kind: demo\n"), 0o644)
	if added, err := AddMeasures(path, "files", []*yaml.Node{measureNode(t, "name: Rows\nexpr: COUNT(*)\ntable: t\n")}); err != nil || len(added) != 1 {
		t.Fatalf("no engine block: %v %v", added, err)
	}
	b, _ = os.ReadFile(path)
	if !strings.Contains(string(b), "engine:\n    files:\n        measures:") && !strings.Contains(string(b), "files:") {
		t.Errorf("engine block not added:\n%s", b)
	}

	// An empty engine entry is filled in.
	os.WriteFile(path, []byte("version: 1\nengine:\n  postgres:\n"), 0o644)
	if _, err := AddMeasures(path, "postgres", []*yaml.Node{measureNode(t, "name: Rows\nexpr: COUNT(*)\ntable: t\n")}); err != nil {
		t.Errorf("empty engine entry: %v", err)
	}

	for name, bad := range map[string]string{
		"not yaml":   "version: [1\n",
		"empty":      "",
		"wrong kind": "version: 1\nengine: [postgres]\n",
	} {
		os.WriteFile(path, []byte(bad), 0o644)
		if _, err := AddMeasures(path, "postgres", nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := AddMeasures(filepath.Join(dir, "missing.yaml"), "postgres", nil); err == nil {
		t.Error("missing file: no error")
	}
}

// TestDiscoveredMeasureSettings reads the settings discovery writes.
func TestDiscoveredMeasureSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "countermark.yaml")
	os.WriteFile(path, []byte(`version: 1
agent: { kind: demo }
score: { fail_on_ambiguous: true }
`), 0o644)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Score.FailOnAmbiguous {
		t.Error("fail_on_ambiguous not read")
	}
}
