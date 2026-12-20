// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/fsx"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/report"
	"github.com/countermark-dev/countermark/internal/run"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/ui"
)

// askJob is one run: ask, score, save, report.
type askJob struct {
	Agent     model.AgentClient
	Info      *model.AgentInfo
	Tests     []model.Test   // every test in the file
	Asked     []model.Test   // the ones asked now
	Prior     []model.Result // kept from an earlier run (--only failed, --resume)
	Opts      run.Options
	Headline  []model.Grade
	Tolerance string
	Gate      int
	Currency  string
	Sample    bool
	Store     store
	Report    string // HTML report path
	Badge     string // badge path, or ""
	Open      bool
	ID        string
	// StartedAt is shown in the report; zero means now.
	StartedAt time.Time
	// Previous is compared with for "since last run"; nil looks it up in Store.
	Previous *model.Run
	// ResumeHint is the command that picks up an interrupted run.
	ResumeHint string
	// Repeat is how many times each question is asked (run --repeat).
	Repeat int
	// MaxFlipRate fails the run when the flip rate is above it
	// (--min-consistency). Below 0 means no check.
	MaxFlipRate int
	// FailOnAmbiguous fails the run when any answer is ambiguous.
	FailOnAmbiguous bool
	// Phrasings is the most other phrasings asked for each question (run
	// --phrasings), and FailOnPhrasing fails the run when any question is
	// phrasing-sensitive.
	Phrasings      int
	FailOnPhrasing bool
	// NoCredit leaves the "Tested with Countermark" link out of the report.
	NoCredit bool
	// Provenance is what the run was made from, saved with it.
	Provenance *model.Provenance
}

func (a *App) ask(ctx context.Context, j askJob) (*model.Run, error) {
	m := a.mode()
	byID := map[string]model.Test{}
	for _, t := range j.Tests {
		byID[t.ID] = t
	}
	conc := j.Opts.Concurrency
	if conc <= 0 {
		conc = 4
	}
	var view *ui.RunView
	if !a.Quiet && !a.JSON {
		view = ui.NewRunView(a.Out, m, j.Info.Name, len(j.Asked), conc, j.Opts.Repeat, j.Sample)
		j.Opts.OnAttempt = view.Answered
		j.Opts.OnResult = func(r model.Result) {
			t := byID[r.TestID]
			l := ui.Latest{Verdict: string(r.Verdict), Question: r.Question, Got: r.GotText,
				Expected: model.FormatAnswer(t.Expected, t.Unit, j.Currency)}
			switch r.Verdict {
			case model.Unclear:
				l.Note = "no clear number in reply"
			case model.Errored:
				l.Verdict, l.Note = "unclear", "not answered"
			}
			view.Add(l)
		}
	}
	started := a.Now()
	o := run.Ask(ctx, j.Agent, j.Asked, j.Opts)
	if view != nil {
		view.Finish()
	}

	var unanswered []model.Result
	for _, x := range o.Results {
		if x.Verdict == model.Errored {
			unanswered = append(unanswered, x)
		}
	}
	results := mergeResults(j.Prior, o.Results, j.Tests)
	counts, sc := score.Summarize(j.Tests, results, j.Headline)
	r := &model.Run{
		ID: j.ID, Version: a.Build.Version, Agent: *j.Info, StartedAt: j.StartedAt, Duration: a.Now().Sub(started).Round(time.Millisecond),
		Headline: j.Headline, Tolerance: j.Tolerance, Gate: j.Gate, Repeat: j.Repeat, Phrasings: j.Phrasings, Score: sc, Counts: counts,
		Tests: j.Tests, Results: results, Finished: !o.Interrupted && o.Unreachable == nil && len(unanswered) == 0,
		Provenance: j.Provenance,
	}
	if j.Currency != "" {
		// Saved so `countermark report` can show money the same way later.
		r.SourceInfo = map[string]string{"currency": j.Currency}
	}
	if j.Repeat <= 1 {
		r.Repeat = 0 // asked once: nothing to save
	}
	if j.NoCredit {
		// Saved so `countermark report` leaves the link out later too.
		if r.SourceInfo == nil {
			r.SourceInfo = map[string]string{}
		}
		r.SourceInfo["credit"] = "off"
	}
	if r.StartedAt.IsZero() {
		r.StartedAt = started
	}
	if r.ID == "" {
		r.ID = j.Store.newID(started)
	}
	a.event.Tests = len(j.Asked)
	runPath, err := j.Store.save(r)
	if err != nil {
		return r, &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{
			What: "Can't save the run", Why: []string{err.Error()},
			Fixes: []ui.Fix{{Label: "Fix", Text: "make sure " + RunsDir + " can be written to, then run again:", Command: "countermark run"}}}}
	}

	if o.Interrupted {
		return r, &ExitError{Code: ExitInterrupted, ErrCode: "interrupted", Problem: &ui.Problem{
			What:  "Stopped",
			Why:   []string{fmt.Sprintf("%d of %d answers saved. Nothing was lost.", len(o.Results), len(j.Asked))},
			Fixes: []ui.Fix{{Label: "Fix", Text: "pick up where it stopped:", Command: j.ResumeHint}},
			Warn:  true,
		}}
	}
	if o.Unreachable != nil {
		return r, &ExitError{Code: ExitUnreachable, ErrCode: "unreachable", Err: o.Unreachable, Problem: &ui.Problem{
			What:  "Can't reach " + j.Info.Name,
			Why:   []string{capital(o.Unreachable.Error()) + "."},
			Fixes: gaveUpFixes(o.Unreachable, j.ResumeHint),
			Note:  fmt.Sprintf("%d of %d answers saved. Nothing was lost.", len(o.Results), len(j.Asked)),
		}}
	}
	if len(unanswered) > 0 && len(unanswered) == len(o.Results) {
		// Nothing reached the agent: there's no score to show.
		return r, unansweredProblem(j, unanswered, len(j.Asked))
	}
	a.event.ScoreBand = score.Band(sc)

	prev := j.Previous
	if prev == nil {
		prev = j.Store.before(r.ID)
	}
	in := report.Input{Run: r, Previous: prev, Currency: j.Currency, Sample: j.Sample, NoCredit: j.NoCredit, FullReplies: a.Debug == "full",
		FailOnPhrasing: j.FailOnPhrasing}
	if j.MaxFlipRate >= 0 {
		in.MaxFlipRate = &j.MaxFlipRate
	}
	view2 := report.Build(in)
	view2.AmbiguousGate = j.FailOnAmbiguous && len(view2.Ambiguous) > 0
	files := []string{}
	if j.Report != "" {
		if err := writeReport(j.Report, report.HTML, in); err != nil {
			return r, err
		}
		files = append(files, j.Report)
	}
	if j.Badge != "" {
		if err := fsx.WriteAtomic(j.Badge, report.Badge(sc)); err != nil {
			return r, &ExitError{Code: ExitConfig, ErrCode: "write", Err: err}
		}
		files = append(files, j.Badge)
	}
	files = append(files, runPath)

	opened := false
	if j.Open && j.Report != "" && m.Animate && !a.Quiet && !a.JSON {
		opened = a.OpenBrowser(j.Report) == nil
	}

	switch {
	case a.JSON:
		if err := report.WriteJSON(a.Out, view2); err != nil {
			return r, err
		}
	case a.Quiet:
		line := fmt.Sprintf("score=%d pass=%d fail=%d unclear=%d gate=%d", sc, counts.Pass, counts.Fail, counts.Unclear, j.Gate)
		if counts.Ambiguous > 0 {
			line += fmt.Sprintf(" ambiguous=%d", counts.Ambiguous)
		}
		if c := view2.Consistency; c != nil {
			line += fmt.Sprintf(" repeat=%d flip_rate=%d", c.Repeat, c.FlipRate)
		}
		if ph := view2.Phrasing; ph != nil {
			line += fmt.Sprintf(" phrasing_sensitive=%d phrasing_rate=%d", ph.Sensitive, ph.Rate)
		}
		ui.Printer{W: a.Out, M: ui.Plain}.Raw("%s", line)
	default:
		res := ui.Result{Agent: j.Info.Name, Score: sc, Delta: view2.Delta, Since: view2.SinceDate, Pass: counts.Pass, Fail: counts.Fail,
			Unclear: counts.Unclear, Ambiguous: counts.Ambiguous, FailOnAmbiguous: j.FailOnAmbiguous, GradeC: counts.GradeC, Conflicts: counts.Conflicts, Skipped: counts.Skipped,
			ReportPath: displayPath(j.Report), Opened: opened, Gate: j.Gate, Files: files}
		for _, c := range view2.Causes {
			res.Causes = append(res.Causes, ui.Cause{Count: c.Count, Text: c.Short})
		}
		if c := view2.Consistency; c != nil {
			res.Repeat = &ui.Repeat{Runs: c.Repeat, Asked: c.Asked, RightEvery: c.RightEvery, Flipped: c.Flipped, FlipRate: c.FlipRate, Max: j.MaxFlipRate}
			for _, f := range c.Flips {
				res.Repeat.Flips = append(res.Repeat.Flips, ui.Flip{Question: f.Question, Answers: f.Answers})
			}
		}
		if ph := view2.Phrasing; ph != nil {
			res.Phrasing = &ui.Phrasing{Checked: ph.Checked, Sensitive: ph.Sensitive, Rate: ph.Rate, FailOn: ph.Gate}
			for _, q := range ph.Questions {
				var said []string
				for _, p := range q.Phrasing {
					said = append(said, p.Said)
				}
				res.Phrasing.Questions = append(res.Phrasing.Questions, ui.Flip{Question: q.Phrasing[0].Question, Answers: said})
			}
		}
		ui.ResultBlock(a.Out, m, res)
	}
	if len(unanswered) > 0 {
		// A run with unanswered questions isn't finished, whatever the score.
		return r, unansweredProblem(j, unanswered, len(j.Asked))
	}
	if j.Gate > 0 && sc < j.Gate {
		return r, &ExitError{Code: ExitBelowGate, ErrCode: "gate"}
	}
	if c := view2.Consistency; c != nil && !c.Passed {
		return r, &ExitError{Code: ExitBelowGate, ErrCode: "consistency"}
	}
	if view2.AmbiguousGate {
		return r, &ExitError{Code: ExitBelowGate, ErrCode: "ambiguous"}
	}
	if ph := view2.Phrasing; ph != nil && ph.Gate && !ph.Passed {
		return r, &ExitError{Code: ExitBelowGate, ErrCode: "phrasing"}
	}
	return r, nil
}

// unansweredProblem says how many questions got an error instead of an
// answer, shows the first error, and how to ask them again.
func unansweredProblem(j askJob, errs []model.Result, asked int) *ExitError {
	what := fmt.Sprintf("%d of %d questions weren't answered", len(errs), asked)
	why := []string{capital(strings.TrimSuffix(errs[0].Error, ".")) + "."}
	if len(errs) == asked {
		what = j.Info.Name + " didn't answer any question"
	} else {
		why = append(why, "The score leaves them out, so this run doesn't count as finished.")
	}
	noAccess := 0
	for _, e := range errs {
		if e.Cause == score.CauseNoAccess {
			noAccess++
		}
	}
	if noAccess > 0 {
		// The agent's own identity can't reach its data: a permission to
		// grant, not an answer to score.
		c := score.Cause{Key: score.CauseNoAccess}
		what = fmt.Sprintf("%s: %d of %d questions", c.Long(), noAccess, asked)
		for _, e := range errs {
			if e.Cause == score.CauseNoAccess {
				why = []string{capital(strings.TrimSuffix(e.Error, ".")) + "."}
				break
			}
		}
		why = append(why, "These questions aren't scored, so this run doesn't count as finished.")
		return &ExitError{Code: ExitUnreachable, ErrCode: "no-access", Problem: &ui.Problem{
			What: what, Why: why,
			Fixes: []ui.Fix{{Label: "Fix", Text: capital(strings.TrimSuffix(score.NoAccessFix, ".")) + ", then:", Command: j.ResumeHint}}}}
	}
	return &ExitError{Code: ExitUnreachable, ErrCode: "unanswered", Problem: &ui.Problem{
		What: what, Why: why,
		Fixes: []ui.Fix{{Label: "Fix", Text: "check every connection and permission:", Command: "countermark doctor"},
			{Label: "Then", Text: "ask them again:", Command: j.ResumeHint}}}}
}

// gaveUpFixes picks the fix for a run that ran out of retries.
func gaveUpFixes(err error, resume string) []ui.Fix {
	again := ui.Fix{Label: "Or", Text: "pick up later:", Command: resume}
	var g *run.GaveUpError
	if errors.As(err, &g) {
		switch {
		case g.TimedOut:
			return []ui.Fix{{Label: "Fix", Text: fmt.Sprintf("give it longer than %s: set run: { timeout: 3m } in countermark.yaml, then:", g.Timeout), Command: resume}}
		case g.Status >= 500:
			return []ui.Fix{{Label: "Fix", Text: fmt.Sprintf("the agent is failing (HTTP %d): check its logs, then:", g.Status), Command: resume}}
		case g.Status == 0:
			return []ui.Fix{{Label: "Fix", Text: "check your network, then:", Command: resume}}
		}
	}
	return []ui.Fix{{Label: "Fix", Text: "run slower:", Command: "countermark run --concurrency 1"}, again}
}

// mergeResults keeps earlier results for tests not asked again, in test order.
func mergeResults(prior, fresh []model.Result, tests []model.Test) []model.Result {
	by := map[string]model.Result{}
	for _, r := range prior {
		by[r.TestID] = r
	}
	for _, r := range fresh {
		by[r.TestID] = r
	}
	out := make([]model.Result, 0, len(by))
	for _, t := range tests {
		if r, ok := by[t.ID]; ok {
			out = append(out, r)
		}
	}
	return out
}

func writeReport(path string, f report.Format, in report.Input) error {
	var buf bytes.Buffer
	if err := report.Write(&buf, f, in); err != nil {
		return err
	}
	if err := fsx.WriteAtomic(path, buf.Bytes()); err != nil {
		return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{
			What: "Can't write " + path, Why: []string{err.Error()},
			Fixes: []ui.Fix{{Label: "Fix", Text: "write it somewhere else, with report.out in countermark.yaml"}}}}
	}
	return nil
}

// displayPath shows a relative path the way people type it: ./countermark-report.html.
func displayPath(p string) string {
	if p == "" || p[0] == '.' || p[0] == '/' || (len(p) > 1 && p[1] == ':') {
		return p
	}
	return "./" + p
}
