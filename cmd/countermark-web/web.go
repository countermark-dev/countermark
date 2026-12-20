// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command countermark-web is `countermark demo` for the browser. The website
// compiles it to WebAssembly and runs it when a visitor asks for it. It uses
// the same sample model, tests, sample agent, scoring, terminal screens and
// report as the CLI. It reads no files, writes no files and sends nothing.
package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/report"
	"github.com/countermark-dev/countermark/internal/ui"
)

// version is set by the build, like the CLI's.
var version = "dev"

// reportName is what the CLI's demo calls its report.
const reportName = "countermark-demo-report.html"

// Options is one demo run.
type Options struct {
	Full    bool          // the bigger sample, like --full
	Fix     bool          // the sample agent with its mistakes fixed, like --fix
	Latency time.Duration // per answer; the CLI uses 750ms in a terminal
	Width   int           // terminal columns
}

// Result is what a run gives back.
type Result struct {
	Report string // the HTML report
	Score  int
	Counts model.Counts
}

// Demo runs the demo and draws it on w the way the CLI draws it in a
// terminal, colours and redraws included.
func Demo(ctx context.Context, w io.Writer, o Options) (*Result, error) {
	m := ui.Mode{Color: true, Animate: true, Width: o.Width}
	if m.Width < 40 {
		m.Width = 80
	}
	p := ui.Printer{W: w, M: m}
	size := demo.Quick
	if o.Full {
		size = demo.Full
	}
	p.Line("%s", "Using the built-in sample: a sales model and a sample agent")
	prep, err := demo.Prepare(ctx, size, o.Fix, nil)
	if err != nil {
		return nil, err
	}
	p.Line("%s Wrote %d tests from %d sources", m.Ok(), len(prep.Asked), sourceCount(prep.Tests))

	byID := map[string]model.Test{}
	for _, t := range prep.Tests {
		byID[t.ID] = t
	}
	info, _ := prep.Agent.Describe(ctx)
	view := ui.NewRunView(w, m, info.Name, len(prep.Asked), 4, 1, true)
	r, _ := prep.Run(ctx, demo.RunOptions{
		Version: version, Concurrency: 4, Latency: o.Latency,
		OnResult: func(res model.Result) {
			t := byID[res.TestID]
			l := ui.Latest{Verdict: string(res.Verdict), Question: res.Question, Got: res.GotText,
				Expected: model.FormatAnswer(t.Expected, t.Unit, "$")}
			switch res.Verdict {
			case model.Unclear:
				l.Note = "no clear number in reply"
			case model.Errored:
				l.Verdict, l.Note = "unclear", "not answered"
			}
			view.Add(l)
		},
	})
	view.Finish()

	in := report.Input{Run: r, Currency: "$", Sample: true}
	v := report.Build(in)
	var html bytes.Buffer
	if err := report.WriteHTML(&html, v); err != nil {
		return nil, err
	}
	res := ui.Result{Agent: info.Name, Score: r.Score, Pass: r.Counts.Pass, Fail: r.Counts.Fail,
		Unclear: r.Counts.Unclear, GradeC: r.Counts.GradeC, Conflicts: r.Counts.Conflicts, Skipped: r.Counts.Skipped,
		ReportPath: "./" + reportName}
	for _, c := range v.Causes {
		res.Causes = append(res.Causes, ui.Cause{Count: c.Count, Text: c.Short})
	}
	ui.ResultBlock(w, m, res)
	if !o.Fix {
		p.Line("%s", m.Grey("Try `countermark demo --fix` to run it again with the sample agent fixed."))
		p.Blank()
	}
	return &Result{Report: html.String(), Score: r.Score, Counts: r.Counts}, nil
}

// sourceCount matches the CLI's: one per kind of source.
func sourceCount(tests []model.Test) int {
	seen := map[string]bool{}
	for _, t := range tests {
		kind, _, _ := strings.Cut(t.Source, ":")
		seen[kind] = true
	}
	return len(seen)
}
