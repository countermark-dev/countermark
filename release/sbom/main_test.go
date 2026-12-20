// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package main

import (
	"strings"
	"testing"
	"time"
)

func TestNormalize(t *testing.T) {
	in := `{"spdxVersion":"SPDX-2.3","documentNamespace":"https://anchore.com/syft/file/a.tar.gz-1b2c","creationInfo":{"created":"2026-12-10T19:00:37Z","creators":["Tool: syft"]},"packages":[{"name":"countermark"}]}`
	when := time.Unix(1796925654, 0).UTC()
	a := string(normalize([]byte(in), "a.tar.gz", "abc123", when))
	b := string(normalize([]byte(strings.Replace(in, "1b2c", "9f9f", 1)), "a.tar.gz", "abc123", when))
	if a != b {
		t.Fatalf("not reproducible:\n%s\n%s", a, b)
	}
	for _, want := range []string{`"documentNamespace": "https://countermark.sh/spdx/a.tar.gz-abc123"`, `"created": "2026-12-10T18:00:54Z"`, `"Tool: syft"`, `"name": "countermark"`} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %s in:\n%s", want, a)
		}
	}
}
