// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package trust

import (
	"os/exec"
	"strings"
	"testing"
)

// TestRightAnswersCannotReachTheNetwork is guarantee 3 in TRUST.md: the
// packages that work out right answers, judge replies, discover measures,
// parse SQL and write reports can't import the network packages, so no
// model or remote service can decide a right answer or a verdict.
func TestRightAnswersCannotReachTheNetwork(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("the go command isn't on PATH")
	}
	pkgs := []string{"score", "gen", "discover", "discover/dbread", "discover/sqlparse", "history", "engines/sqlm", "readonly", "report", "trust"}
	for _, p := range pkgs {
		out, err := exec.Command("go", "list", "-deps", "github.com/countermark-dev/countermark/internal/"+p).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", p, err)
		}
		for _, dep := range strings.Fields(string(out)) {
			if dep == "net" || dep == "net/http" || strings.HasPrefix(dep, "net/http/") {
				t.Errorf("internal/%s depends on %s", p, dep)
			}
		}
	}
}
