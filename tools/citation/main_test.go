// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCitationIsCurrent fails when CITATION.cff, codemeta.json or the
// README's citation block don't name the newest release in CHANGELOG.md.
func TestCitationIsCurrent(t *testing.T) {
	if err := Check(filepath.Join("..", "..")); err != nil {
		t.Fatal(err)
	}
}

func TestUpdate(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"CITATION.cff", "codemeta.json", "README.md", "CHANGELOG.md"} {
		b, err := os.ReadFile(filepath.Join("..", "..", f))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, f), b, 0o644)
	}
	if err := Update(dir, "9.8.7", "2031-02-03"); err != nil {
		t.Fatal(err)
	}
	cff, _ := os.ReadFile(filepath.Join(dir, "CITATION.cff"))
	meta, _ := os.ReadFile(filepath.Join(dir, "codemeta.json"))
	readme, _ := os.ReadFile(filepath.Join(dir, "README.md"))
	for name, want := range map[string]string{
		"CITATION.cff":  "version: 9.8.7\n",
		"codemeta.json": `"dateModified": "2031-02-03"`,
		"README.md":     "(Version 9.8.7)",
	} {
		got := map[string][]byte{"CITATION.cff": cff, "codemeta.json": meta, "README.md": readme}[name]
		if !strings.Contains(string(got), want) {
			t.Errorf("%s has no %q", name, want)
		}
	}
	if !strings.Contains(string(readme), "year      = {2031}") || strings.Count(string(readme), blockStart) != 1 {
		t.Error("README block wasn't replaced once")
	}
	if err := Check(dir); err == nil || !strings.Contains(err.Error(), "-version") {
		t.Errorf("a release missing from CHANGELOG.md: %v", err)
	}
	if err := Update(dir, "v1", "tomorrow"); err == nil {
		t.Error("a bad version was taken")
	}
}
