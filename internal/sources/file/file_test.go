// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package file

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestParseAnswer(t *testing.T) {
	cases := []struct {
		in   string
		unit model.Unit
		want string
	}{
		{"38.9%", model.UnitPercent, "38.9%"},
		{"$4,812,336.52", model.UnitCurrency, "$4,812,336.52"},
		{"1204", model.UnitNumber, "1,204"},
		{"€1.200,50", model.UnitCurrency, "$1,200.50"},
		{"Helmets, Gloves and Locks", model.UnitList, "Helmets, Gloves, Locks"},
		{"Canada; Germany", model.UnitList, "Canada, Germany"},
	}
	for _, c := range cases {
		a, u, err := ParseAnswer(c.in)
		if err != nil || u != c.unit || model.FormatAnswer(a, u, "$") != c.want {
			t.Errorf("ParseAnswer(%q) = %s %q %v", c.in, u, model.FormatAnswer(a, u, "$"), err)
		}
	}
	for _, bad := range []string{"between 3 and 5", "about 4 or 5 maybe"} {
		if _, _, err := ParseAnswer(bad); err == nil {
			t.Errorf("ParseAnswer(%q) accepted", bad)
		}
	}
}

func open(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

func TestFormats(t *testing.T) {
	csv := utf8BOM + "Notes,Question,Answer,Tolerance\nfrom finance,How many orders in 2025?,1204,\n,,,\n,Gross margin in 2025?,38.9%,1%\n"
	yaml := "- question: How many orders in 2025?\n  answer: \"1204\"\n- question: Gross margin in 2025?\n  answer: 38.9%\n  tolerance: 1%\n"
	json := `[{"question":"How many orders in 2025?","answer":"1204"},{"question":"Gross margin in 2025?","answer":"38.9%","tolerance":"1%"}]`
	var xb bytes.Buffer
	x := excelize.NewFile()
	for i, row := range [][]any{{"Question", "Answer", "Tolerance"}, {"How many orders in 2025?", 1204}, {"Gross margin in 2025?", "38.9%", "1%"}} {
		cell, _ := excelize.CoordinatesToCellName(1, i+1)
		x.SetSheetRow("Sheet1", cell, &row)
	}
	x.Write(&xb)
	for name, b := range map[string][]byte{"q.csv": []byte(csv), "q.yaml": []byte(yaml), "q.json": []byte(json), "q.xlsx": xb.Bytes()} {
		s := &Source{Path: name, Open: open(b)}
		tests, err := s.Tests(context.Background(), nil, model.GenOptions{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(tests) != 2 {
			t.Errorf("%s: %d tests", name, len(tests))
			continue
		}
		if tests[0].Grade != model.GradeB || *tests[0].Expected.Num != 1204 || tests[1].Unit != model.UnitPercent || tests[1].Tolerance != "1%" {
			t.Errorf("%s: %+v", name, tests)
		}
		if tests[0].Source != "file:"+name || tests[0].SourceHash == "" {
			t.Errorf("%s: source %q", name, tests[0].Source)
		}
	}
}

func TestFileErrors(t *testing.T) {
	cases := map[string]string{
		"nohead.csv": "q,a\nx,1\n",
		"noans.csv":  "question,answer\nHow many?,\n",
		"badtol.csv": "question,answer,tolerance\nHow many?,5,lots\n",
		"empty.csv":  "",
		"q.txt":      "question,answer\n",
		"bad.json":   "{",
	}
	for name, body := range cases {
		s := &Source{Path: name, Open: open([]byte(body))}
		_, err := s.Tests(context.Background(), nil, model.GenOptions{})
		var fe *model.FileError
		if !errors.As(err, &fe) || fe.Path != name || fe.Fix == "" {
			t.Errorf("%s: %v, want a FileError with a fix", name, err)
		}
	}

	// A missing column is named, in the problem and in the fix.
	s0 := &Source{Path: "q.csv", Open: open([]byte("question,expected\nHow many?,5\n"))}
	_, err := s0.Read()
	var fe *model.FileError
	if !errors.As(err, &fe) {
		t.Fatalf("missing answer column: %v", err)
	}
	if !strings.Contains(fe.Problem, "no column named answer (found: question, expected)") || !strings.Contains(fe.Fix, "add a column named answer") {
		t.Errorf("missing answer column: %q / %q", fe.Problem, fe.Fix)
	}
	if _, err := New(filepath.Join(t.TempDir(), "missing.csv")).Read(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	s := New("tests/q.csv")
	if s.Kind() != "file" || s.Grade() != model.GradeB || !strings.HasSuffix(s.Name(), "tests/q.csv") {
		t.Error("source identity")
	}
	if cat, err := s.Discover(context.Background()); err != nil || cat.Name != "q.csv" {
		t.Error("Discover")
	}
}
