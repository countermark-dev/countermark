// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSetAuthTenant: auth.tenant is added or replaced, and the rest of the
// file, comments included, stays as it was.
func TestSetAuthTenant(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "countermark.yaml")
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	base := "# notes\nversion: 1\nagent:\n  kind: foundry\n  name: a\n"
	for _, c := range []struct{ in, want string }{
		{base, "auth:\n  tenant: t1"},
		{base + "auth:\n  method: user\n", "method: user\n  tenant: t1"},
		{base + "auth:\n  tenant: old\n", "tenant: t1"},
		{base + "auth:\n  tenant_id: old\n", "tenant_id: t1"},
	} {
		p := write(c.in)
		if err := SetAuthTenant(p, "t1"); err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		got := read(p)
		if !strings.Contains(got, c.want) || !strings.Contains(got, "# notes") || strings.Contains(got, "old") {
			t.Errorf("%q:\n%s", c.in, got)
		}
		if _, err := Parse([]byte(got)); err != nil {
			t.Errorf("%q: result doesn't parse: %v", c.in, err)
		}
	}
	for in, want := range map[string]string{
		"":                       "no settings",
		"- a\n- b\n":             "no settings",
		base + "auth: user\n":    "isn't a block",
		"version: 1\nagent: [\n": "line",
	} {
		err := SetAuthTenant(write(in), "t1")
		var ce *Error
		if !errors.As(err, &ce) || !strings.Contains(ce.What+ce.Fix, want) {
			t.Errorf("%q: got %v, want %q", in, err, want)
		}
	}
	if err := SetAuthTenant(filepath.Join(dir, "missing.yaml"), "t1"); err == nil {
		t.Error("a missing file was accepted")
	}
}

func TestTypeWords(t *testing.T) {
	for in, want := range map[string]string{
		"int": "a number", "float64": "a number", "bool": "true or false", "config.Duration": "a time",
		"[]string": "a list", "config.Agent": "a block", "map[string]interface {}": "a block", "chan int": "a different kind",
	} {
		if got := typeWords(in); !strings.HasPrefix(got, want) {
			t.Errorf("%s: got %q", in, got)
		}
	}
	if closest("zzzzzzzz", authKeys) != "" || closest("tenat", authKeys) != "tenant" {
		t.Error("closest")
	}
}
