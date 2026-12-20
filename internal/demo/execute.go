// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"context"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/run"
	"github.com/countermark-dev/countermark/internal/score"
)

// Headline is the grades in the demo's score.
var Headline = []model.Grade{model.GradeA, model.GradeB}

// Prepared is a demo with its tests written and its agent ready.
type Prepared struct {
	Size   Size
	Tests  []model.Test // every test, conflicts included
	Asked  []model.Test // the tests that get asked
	Agent  *Agent
	Output *gen.Output
}

// Prepare writes the demo's tests. steps may be nil.
func Prepare(ctx context.Context, s Size, fixed bool, steps gen.Steps) (*Prepared, error) {
	out, err := gen.Generate(ctx, gen.Input{
		Sources: Sources(s), Engine: NewEngine(), ComputedBy: ComputedBy, Options: Options(s),
		Tolerance: score.DefaultTolerance, Now: Clock,
	}, steps)
	if err != nil {
		return nil, err
	}
	p := &Prepared{Size: s, Tests: out.Tests, Output: out}
	for _, t := range out.Tests {
		if t.Status != model.StatusConflict {
			p.Asked = append(p.Asked, t)
		}
	}
	p.Agent = NewAgent(out.Tests, Plan(out.Tests, s.Mistakes, Headline), fixed)
	return p, nil
}

// RunOptions controls how the demo asks its questions.
type RunOptions struct {
	Version     string
	Concurrency int
	Latency     time.Duration // per answer, so the run looks like a real one; 0 answers at once
	OnResult    func(model.Result)
	// Phrasings also asks up to this many other phrasings of each question
	// (run --phrasings).
	Phrasings int
}

// Run asks the sample agent every question and scores the answers.
func (p *Prepared) Run(ctx context.Context, opt RunOptions) (*model.Run, run.Outcome) {
	if opt.Concurrency <= 0 {
		opt.Concurrency = 4
	}
	p.Agent.Latency = opt.Latency
	info, _ := p.Agent.Describe(ctx)
	start := time.Now()
	o := run.Ask(ctx, p.Agent, p.Asked, run.Options{Concurrency: opt.Concurrency, Explain: Explainer(), OnResult: opt.OnResult, Phrasings: opt.Phrasings})
	c, sc := score.Summarize(p.Tests, o.Results, Headline)
	r := &model.Run{
		ID: start.UTC().Format("20060102-150405") + "-demo-" + p.Size.Name, Version: opt.Version, Agent: *info,
		// The sample world's clock, so the report reads the same on every machine.
		StartedAt: Clock, Duration: time.Since(start).Round(time.Millisecond),
		Headline: Headline, Tolerance: score.DefaultTolerance.String(), Phrasings: opt.Phrasings, Score: sc, Counts: c,
		Tests: p.Tests, Results: o.Results, Finished: !o.Interrupted && o.Unreachable == nil,
		SourceInfo: map[string]string{"currency": "$", "data": "sample"},
	}
	return r, o
}
