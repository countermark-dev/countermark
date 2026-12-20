// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package trust

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestTrustPageNamesRealTests keeps TRUST.md honest: it has eight numbered
// guarantees, and every test and file it links to exists.
func TestTrustPageNamesRealTests(t *testing.T) {
	root := filepath.Join("..", "..")
	b, err := os.ReadFile(filepath.Join(root, "TRUST.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	if n := len(regexp.MustCompile(`(?m)^## [1-9]\. `).FindAllString(doc, -1)); n != 8 {
		t.Errorf("TRUST.md has %d numbered guarantees, want 8", n)
	}
	links := regexp.MustCompile(`\[`+"`?"+`([^\]`+"`"+`]+)`+"`?"+`\]\(([^)#]+)\)`).FindAllStringSubmatch(doc, -1)
	checked := 0
	for _, l := range links {
		name, target := l[1], l[2]
		if strings.HasPrefix(target, "http") {
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(target))
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("TRUST.md links to %s, which doesn't exist", target)
			continue
		}
		if strings.HasPrefix(name, "Test") && !info.IsDir() {
			src, _ := os.ReadFile(path)
			if !strings.Contains(string(src), "func "+name+"(") {
				t.Errorf("TRUST.md says %s is in %s, but it isn't", name, target)
			}
			checked++
		}
	}
	if checked < 20 {
		t.Errorf("only %d tests named in TRUST.md were checked", checked)
	}
}
