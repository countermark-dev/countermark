// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command sbom writes an SPDX SBOM for a release archive with syft, and
// makes it reproducible: syft stamps each SBOM with the current time and a
// random document namespace, so the same archive gives a different file
// each time. This sets the time to SOURCE_DATE_EPOCH (the commit time) and
// derives the namespace from the archive's SHA-256, which keeps it unique
// per document, as SPDX asks.
//
// GoReleaser runs it for each archive:
//
//	go run ./release/sbom <archive> <sbom.json>
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "sbom:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: sbom <archive> <sbom.json>")
	}
	archive, out := args[0], args[1]
	created := time.Now().UTC()
	if s := os.Getenv("SOURCE_DATE_EPOCH"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("SOURCE_DATE_EPOCH %q isn't a number", s)
		}
		created = time.Unix(n, 0).UTC()
	}
	sum, err := fileSHA256(archive)
	if err != nil {
		return err
	}
	cmd := exec.Command("syft", "scan", "file:"+archive, "--output", "spdx-json="+out, "--quiet")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("syft: %w", err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		return err
	}
	return os.WriteFile(out, normalize(b, filepath.Base(archive), sum, created), 0o644)
}

// normalize sets the creation time and namespace. Everything else syft
// wrote stays as it was, in syft's order.
func normalize(b []byte, name, sum string, created time.Time) []byte {
	var doc map[string]json.RawMessage
	if json.Unmarshal(b, &doc) != nil {
		return b
	}
	ns, _ := json.Marshal("https://countermark.sh/spdx/" + name + "-" + sum)
	doc["documentNamespace"] = ns
	var info map[string]json.RawMessage
	if json.Unmarshal(doc["creationInfo"], &info) == nil {
		t, _ := json.Marshal(created.Format(time.RFC3339))
		info["created"] = t
		doc["creationInfo"], _ = json.Marshal(info)
	}
	// encoding/json sorts map keys, so the output is the same every time.
	out, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return b
	}
	return append(out, '\n')
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
