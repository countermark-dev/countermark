// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"bytes"
	"context"
	"io"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/sources"
	"github.com/countermark-dev/countermark/internal/sources/file"
)

// Size is the quick demo or the full one.
type Size struct {
	Name      string
	Plan      map[string]int // model questions per kind
	FileRows  int
	Tables    bool
	Mistakes  MistakeCounts
	Phrasings int
	Seed      int64
}

// Quick is `countermark demo`: 48 tests from 3 sources.
var Quick = Size{
	Name: "quick",
	Plan: map[string]int{gen.KindFiltered: 14, gen.KindFiscal: 6, gen.KindSingle: 3, gen.KindChange: 3, gen.KindTop: 3, gen.KindRelative: 3},
	// 32 model questions, one of which conflicts with example query 4, so 31 count.
	FileRows:  6,
	Mistakes:  MistakeCounts{WrongMeasure: 4, CalendarQuarter: 2, ShortName: 1, CountForRate: 1, NoNumber: 3},
	Phrasings: 3,
	Seed:      7,
}

// Full is `countermark demo --full`: 176 tests from 4 sources.
var Full = Size{
	Name: "full",
	Plan: map[string]int{gen.KindFiltered: 72, gen.KindFiscal: 22, gen.KindSingle: 14, gen.KindChange: 14, gen.KindTop: 12, gen.KindRelative: 12},
	// 146 model questions: 2 repeat a question file row and are dropped, and 1 conflicts with example query 4, so 143 count.
	FileRows:  10,
	Tables:    true,
	Mistakes:  MistakeCounts{WrongMeasure: 11, CalendarQuarter: 6, ShortName: 4, CountForRate: 1, CountRows: 1, DropFilter: 1, NoNumber: 7},
	Phrasings: 3,
	Seed:      7,
}

// ComputedBy is what the test file says calculated the sample's answers.
const ComputedBy = "sample-engine-dax"

// Sources returns the sample's sources of truth, most trusted first.
func Sources(s Size) []model.TruthSource {
	cat := func(ctx context.Context) (*model.Catalog, error) { return Catalog(), nil }
	out := []model.TruthSource{
		&sources.Examples{KindName: "sample-examples", Label: "example-queries:" + AgentName, Read: cat},
		&sources.Model{KindName: "sample-model", Label: "semantic-model:Sales", Read: cat},
		QuestionFile(s.FileRows),
	}
	if s.Tables {
		out = append(out, &sources.Tables{KindName: "sample-tables", Label: "table:SalesLakehouse", Read: cat})
	}
	return out
}

// QuestionFile is the sample question file, cut to n rows.
func QuestionFile(n int) *file.Source {
	return &file.Source{Path: FileName, Open: func() (io.ReadCloser, error) {
		b, err := sampleFS.ReadFile("sample/" + FileName)
		if err != nil {
			return nil, err
		}
		lines := bytes.SplitAfter(b, []byte("\n"))
		if n > 0 && n+1 < len(lines) {
			lines = lines[:n+1]
		}
		return io.NopCloser(bytes.NewReader(bytes.Join(lines, nil))), nil
	}}
}

// Options are the gen options for a demo size.
func Options(s Size) model.GenOptions {
	return model.GenOptions{Phrasings: s.Phrasings, Seed: s.Seed, Now: Clock, Plan: s.Plan}
}

// SampleValues returns the real values the sample's questions use.
func SampleValues(ctx context.Context, eng model.QueryEngine) (map[string][]string, error) {
	out := map[string][]string{}
	for _, d := range Catalog().Dimensions {
		v, err := eng.SampleValues(ctx, d, 6)
		if err != nil {
			return nil, err
		}
		out[d.Ref()] = v
	}
	return out, nil
}
