// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"bytes"
	"encoding/csv"
	"flag"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

var update = flag.Bool("update", false, "rewrite the sample question file from the sample data")

// TestQuestionFile checks every answer in the sample question file against the
// sample data. Run with -update to rewrite the file after changing the data.
func TestQuestionFile(t *testing.T) {
	eng := NewEngine()
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.Write([]string{"question", "answer", "notes"})
	for _, f := range fileQuestions {
		a, err := eng.Evaluate(f.Query)
		if err != nil {
			t.Fatalf("%s: %v", f.Question, err)
		}
		w.Write([]string{f.Question, formatFileAnswer(*a.Num, f.Unit), ""})
	}
	w.Flush()
	path := filepath.Join("sample", FileName)
	if *update {
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	src := QuestionFile(0)
	tests, err := src.Tests(t.Context(), nil, model.GenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) != len(fileQuestions) {
		t.Fatalf("file has %d questions, want %d (run go test -run TestQuestionFile -update)", len(tests), len(fileQuestions))
	}
	for i, tt := range tests {
		want, _ := eng.Evaluate(fileQuestions[i].Query)
		got := *tt.Expected.Num
		if math.Abs(got-*want.Num) > 0.005*math.Abs(*want.Num) {
			t.Errorf("%s: file says %v, data says %v (run go test -run TestQuestionFile -update)", tt.Question, got, *want.Num)
		}
	}
}

func formatFileAnswer(v float64, u model.Unit) string {
	switch u {
	case model.UnitCurrency:
		return "$" + commas(v, 2)
	case model.UnitPercent:
		return trimFloat(v*100, 2) + "%"
	default:
		return commas(v, 0)
	}
}
