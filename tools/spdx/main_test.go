// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package main

import (
	"path/filepath"
	"testing"
)

// TestEveryGoFileHasTheHeader fails when a Go file doesn't start with the
// SPDX licence line. Fix it with: go run ./tools/spdx
func TestEveryGoFileHasTheHeader(t *testing.T) {
	missing, err := Missing(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range missing {
		t.Errorf("%s has no licence header; run: go run ./tools/spdx", p)
	}
}
