package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
	for _, f := range []string{"reference.json", "demo-full.json", "badge.svg", "install.sh", "install.ps1", "screens/07-result.color.txt"} {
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
	if len(ref.Commands) < 10 || len(ref.ExitCodes) != 5 || len(ref.Causes) < 10 {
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
}
