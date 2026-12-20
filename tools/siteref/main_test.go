// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The website fails CI when its copy differs, so two runs must write the
// same bytes.
func TestOutputIsStable(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, d := range []string{a, b} {
		if err := write(filepath.Join("..", ".."), d); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"reference.json", "demo-full.json", "badge.svg", "install.sh", "install.ps1", "screens/07-result.color.txt", "readme-platforms.json", "edge-cases.json"} {
		x, err := os.ReadFile(filepath.Join(a, f))
		if err != nil {
			t.Fatal(err)
		}
		y, _ := os.ReadFile(filepath.Join(b, f))
		if !bytes.Equal(x, y) {
			t.Errorf("%s differs between two runs", f)
		}
	}
	var ref reference
	raw, _ := os.ReadFile(filepath.Join(a, "reference.json"))
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatal(err)
	}
	if len(ref.Commands) < 10 || len(ref.ExitCodes) != 6 || len(ref.Causes) < 10 {
		t.Errorf("reference is missing parts: %d commands, %d exit codes, %d causes", len(ref.Commands), len(ref.ExitCodes), len(ref.Causes))
	}
	if len(ref.Messages) < 100 {
		t.Errorf("found only %d messages; the scan has stopped finding them", len(ref.Messages))
	}
	for _, m := range ref.Messages {
		if m.Area == "" || m.Title == "" {
			t.Errorf("message with no area or title: %+v", m)
		}
	}
	// The command pages show when to use each flag, an example of each, and
	// examples of each command, from the same strings as --help.
	for _, f := range ref.Global {
		if f.When == "" || f.Example == "" {
			t.Errorf("global --%s has no when or example", f.Name)
		}
	}
	for _, c := range ref.Commands {
		if len(c.Examples) < 2 || len(c.Examples) > 4 {
			t.Errorf("%s has %d examples", c.Name, len(c.Examples))
		}
		for _, f := range c.Flags {
			if f.When == "" || f.Example == "" {
				t.Errorf("%s --%s has no when or example", c.Name, f.Name)
			}
		}
	}
	if !bytes.Contains(raw, []byte(`"when":`)) || !bytes.Contains(raw, []byte(`"examples":`)) || !bytes.Contains(raw, []byte(`"platform": "Microsoft Fabric"`)) {
		t.Error("reference.json is missing when, examples or platform")
	}
}

// The README's platform table, with the website's platform IDs.
func TestReadmePlatforms(t *testing.T) {
	rows, err := readmePlatforms(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	if got := strings.Join(ids, ","); got != "fabric,databricks,foundry,snowflake,cortex-agents,http,mcp,dbt,sqlserver,postgres,bigquery,kql,files" {
		t.Errorf("rows: %s", got)
	}
	for _, r := range rows {
		switch r.ID {
		case "fabric", "foundry", "dbt":
			if r.Stage != "Generally available" || r.Limitations == nil {
				t.Errorf("%s: %s, %v", r.ID, r.Stage, r.Limitations)
			}
		}
	}
}

func TestReadmePlatformsRejectsOldTables(t *testing.T) {
	cases := map[string][]string{
		"old columns":   {"| Agent being tested | Where the right answers come from | Status |", "| --- | --- | --- |", "| Databricks Genie | x | Tested live |"},
		"unknown stage": append(header(), "| Databricks Genie | x | Tested live | |"),
		"unknown name":  append(header(), "| Genie spaces | x | Public preview | |"),
		"missing rows":  append(header(), "| Databricks Genie | x | Generally available | |"),
	}
	for name, table := range cases {
		path := filepath.Join(t.TempDir(), "README.md")
		doc := append([]string{"# x", "", "## What it works with", ""}, table...)
		doc = append(doc, "", "## Next")
		if err := os.WriteFile(path, []byte(strings.Join(doc, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readmePlatforms(path); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func header() []string {
	return []string{"| Agent being tested | Where the right answers come from | Release stage | Limitations |", "| --- | --- | --- | --- |"}
}

// Network problems are built in netx, not as ui.Problem literals. The
// messages page needs each one with its cause and fix, and the certificate
// fix for every operating system.
func TestMessagesIncludeNetworkProblems(t *testing.T) {
	ms, err := messages(filepath.Join("..", "..", "internal"))
	if err != nil {
		t.Fatal(err)
	}
	var net []message
	for _, m := range ms {
		if m.Area == "Network and proxies" {
			net = append(net, m)
		}
	}
	if len(net) < 10 {
		t.Fatalf("found %d network messages, want every one Explain can give", len(net))
	}
	trust := false
	for _, m := range net {
		if len(m.Why) == 0 || len(m.Fix) == 0 {
			t.Errorf("%q has no cause or no fix: %+v", m.Title, m)
		}
		if strings.HasPrefix(m.Title, "This machine doesn't trust") {
			trust = true
			all := strings.Join(m.Fix, "\n")
			for _, want := range []string{"Trusted Root Certification Authorities", "System keychain", "SSL_CERT_FILE"} {
				if !strings.Contains(all, want) {
					t.Errorf("certificate fix doesn't cover %q: %q", want, m.Fix)
				}
			}
		}
	}
	if !trust {
		t.Error("no certificate message found")
	}
}

// Fixes made by a helper in the same file, like gaveUpFixes, are read from
// what the helper returns.
func TestMessagesReadFixHelpers(t *testing.T) {
	ms, err := messages(filepath.Join("..", "..", "internal"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Area == "Commands" && strings.HasPrefix(m.Title, "Can't reach") && strings.Contains(strings.Join(m.Fix, " "), "--concurrency 1") {
			return
		}
	}
	t.Error(`"Can't reach …" in run has no fixes from gaveUpFixes`)
}
