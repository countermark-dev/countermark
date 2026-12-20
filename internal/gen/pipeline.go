// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// Steps receives progress for the terminal.
type Steps interface {
	Start(step string)
	Done(step, summary string)
	Progress(done, total int)
}

type noSteps struct{}

func (noSteps) Start(string)        {}
func (noSteps) Done(string, string) {}
func (noSteps) Progress(int, int)   {}

// Input is everything gen needs.
type Input struct {
	Sources    []model.TruthSource
	Engine     model.QueryEngine
	ComputedBy string
	Options    model.GenOptions
	Tolerance  score.Tolerance
	Existing   []model.Test
	Now        time.Time
	// ValueSampler picks real values for questions. Nil means use the engine for every dimension.
	ValueSampler func(ctx context.Context, cat *model.Catalog) (map[string][]string, error)
	// History, when set, takes questions from query history (gen --from-history).
	History *HistoryInput
}

// Output is what gen wrote.
type Output struct {
	Tests      []model.Test
	Changes    []Change
	Failed     []Failed
	Duplicates int
	Conflicts  int
	Catalogs   []*model.Catalog
	Measures   int
	Dates      int
	Values     []string // a few sampled values, for the progress line
	PerSource  map[string]int
	Phrasings  int
	// Skipped counts what sources read but couldn't make tests from, by reason.
	Skipped []Skipped
	// History says what gen made of query history; nil without --from-history.
	History *HistoryInfo
	// FromHistory counts the tests written that are from query history.
	FromHistory int
}

// Count is the number of tests that will be asked: everything except conflicts.
func (o *Output) Count() int {
	n := 0
	for _, t := range o.Tests {
		if t.Status != model.StatusConflict {
			n++
		}
	}
	return n
}

// Step names, shown in the terminal.
const (
	StepRead    = "Reading the sources"
	StepSample  = "Sampling real values"
	StepWrite   = "Writing questions"
	StepAnswers = "Getting right answers"
	StepHistory = "Reading query history"
)

// Generate reads every source, writes questions, gets their answers and merges with the existing file.
func Generate(ctx context.Context, in Input, steps Steps) (*Output, error) {
	if steps == nil {
		steps = noSteps{}
	}
	out := &Output{PerSource: map[string]int{}, Phrasings: in.Options.Phrasings}
	opt := in.Options
	if opt.Taken == nil {
		opt.Taken = map[string]bool{}
	}
	if opt.Now.IsZero() {
		opt.Now = in.Now
	}

	steps.Start(StepRead)
	cats := make([]*model.Catalog, len(in.Sources))
	for i, s := range in.Sources {
		cat, err := s.Discover(ctx)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", s.Kind(), err)
		}
		cats[i] = cat
		if cat.Calendar != nil && len(cat.Measures) > 0 {
			out.Measures = len(cat.Measures)
			out.Dates = 1
		}
	}
	out.Catalogs = cats
	steps.Done(StepRead, readSummary(out))

	steps.Start(StepSample)
	values := map[string][]string{}
	for _, cat := range cats {
		if len(cat.Dimensions) == 0 || in.Engine == nil {
			continue
		}
		var v map[string][]string
		var err error
		if in.ValueSampler != nil {
			v, err = in.ValueSampler(ctx, cat)
		} else {
			v, err = sampleAll(ctx, in.Engine, cat)
		}
		if err != nil {
			return nil, fmt.Errorf("sampling values: %w", err)
		}
		for k, vals := range v {
			values[k] = vals
			if len(out.Values) < 4 && len(vals) > 0 && !contains(out.Values, vals[0]) {
				out.Values = append(out.Values, vals[0])
			}
		}
	}
	opt.Values = values
	steps.Done(StepSample, sampleSummary(out.Values))

	if in.History != nil && in.History.Source != nil {
		steps.Start(StepHistory)
		limit := in.History.Max
		if limit <= 0 {
			limit = DefaultHistoryMax
		}
		if opt.Max > 0 && opt.Max < limit {
			limit = opt.Max
		}
		h, err := pickHistory(ctx, in, cats, values, limit)
		if err != nil {
			return nil, fmt.Errorf("reading query history: %w", err)
		}
		opt.History = h.Picks
		out.History = h
		steps.Done(StepHistory, historySummary(h))
	}

	steps.Start(StepWrite)
	var all []model.Test
	for i, s := range in.Sources {
		tests, err := s.Tests(ctx, cats[i], opt)
		if err != nil {
			return nil, err
		}
		for _, t := range tests {
			if t.Query != nil {
				opt.Taken[t.Query.Key()] = true
			}
		}
		all = append(all, tests...)
		if sk, ok := s.(Skipper); ok {
			out.Skipped = append(out.Skipped, sk.Skips()...)
		}
	}
	steps.Done(StepWrite, fmt.Sprintf("%d questions, %d ways each", len(all), max(1, in.Options.Phrasings)))

	steps.Start(StepAnswers)
	answered, failed, err := Answer(ctx, in.Engine, in.ComputedBy, in.Now, all, steps.Progress)
	if err != nil {
		return nil, err
	}
	out.Failed = failed
	kept, dup := Reconcile(answered, in.Tolerance)
	out.Duplicates = dup
	merged, changes := Merge(in.Existing, kept)
	out.Tests = merged
	out.Changes = changes
	for _, t := range merged {
		if t.FromHistory() {
			out.FromHistory++
		}
		if t.Status == model.StatusConflict {
			out.Conflicts++
			continue
		}
		out.PerSource[t.Source]++
	}
	out.Conflicts /= 2
	steps.Done(StepAnswers, fmt.Sprintf("%d right answers", len(answered)))
	return out, nil
}

func sampleAll(ctx context.Context, eng model.QueryEngine, cat *model.Catalog) (map[string][]string, error) {
	out := map[string][]string{}
	for _, d := range cat.Dimensions {
		v, err := eng.SampleValues(ctx, d, 6)
		if err != nil {
			return nil, err
		}
		if onlyTrueFalse(v) {
			continue // "the revenue for False" isn't a question a person asks
		}
		out[d.Ref()] = v
	}
	return out, nil
}

// onlyTrueFalse reports whether a dimension's values are just true and false.
func onlyTrueFalse(vals []string) bool {
	if len(vals) == 0 {
		return false
	}
	for _, v := range vals {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "false":
		default:
			return false
		}
	}
	return true
}

func readSummary(o *Output) string {
	if o.Measures == 0 {
		return fmt.Sprintf("%d sources", len(o.Catalogs))
	}
	return fmt.Sprintf("%d measures, %d sources", o.Measures, len(o.Catalogs))
}

func sampleSummary(vals []string) string {
	if len(vals) == 0 {
		return "no dimensions to sample"
	}
	s := ""
	for i, v := range vals {
		if i > 0 {
			s += ", "
		}
		s += v
	}
	return s + " ..."
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
