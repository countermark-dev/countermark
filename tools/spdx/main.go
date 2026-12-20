// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command spdx puts the licence header at the top of every Go file that
// lacks it:
//
//	go run ./tools/spdx
//
// The test in this folder fails in CI when a file is missing it.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Header is the first two lines of every Go file.
const Header = "// SPDX-License-Identifier: Apache-2.0\n// Copyright 2026 Izusoft Technologies and the Countermark contributors\n"

func main() {
	missing, err := Missing(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "spdx:", err)
		os.Exit(1)
	}
	for _, p := range missing {
		b, err := os.ReadFile(p) // #nosec G304 -- a Go file in the repository
		if err != nil {
			fmt.Fprintln(os.Stderr, "spdx:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(p, append([]byte(Header+"\n"), b...), 0o644); err != nil { // #nosec G306 -- source files
			fmt.Fprintln(os.Stderr, "spdx:", err)
			os.Exit(1)
		}
		fmt.Println("added:", p)
	}
}

// Missing lists the Go files under root without the header.
func Missing(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "dist", "node_modules", "vendor", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		b, err := os.ReadFile(p) // #nosec G304 -- a Go file in the repository
		if err != nil {
			return err
		}
		if !strings.HasPrefix(strings.ReplaceAll(string(b), "\r\n", "\n"), Header) {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}
