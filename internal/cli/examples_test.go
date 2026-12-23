// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadExamples(t *testing.T) {
	dir := t.TempDir()
	fabric := filepath.Join(dir, "fewshots.json")
	if err := os.WriteFile(fabric, []byte(`{"fewShots":[{"id":"1","question":"Total sales","query":"SELECT SUM(amount) AS total_sales FROM sales"},{"id":"2","question":"blank","query":" "}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readExamples(fabric)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Kind != "example" || got[0].Name != "Total sales" {
		t.Fatalf("fewshots.json: got %+v", got)
	}
	list := filepath.Join(dir, "list.json")
	if err := os.WriteFile(list, []byte(`[{"question":"Orders","query":"SELECT COUNT(*) FROM orders"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err = readExamples(list); err != nil || len(got) != 1 {
		t.Fatalf("list: got %+v, %v", got, err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = readExamples(bad); err == nil {
		t.Fatal("bad file: want an error")
	}
}
