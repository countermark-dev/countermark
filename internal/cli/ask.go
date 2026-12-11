package cli

import (
	"context"
	"fmt"
	"os"
	"time"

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
		view = ui.NewRunView(a.Out, m, j.Info.Name, len(j.Asked), conc, j.Sample)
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

	results := mergeResults(j.Prior, o.Results, j.Tests)
	counts, sc := score.Summarize(j.Tests, results, j.Headline)
	r := &model.Run{
		ID: j.ID, Version: a.Build.Version, Agent: *j.Info, StartedAt: j.StartedAt, Duration: a.Now().Sub(started).Round(time.Millisecond),
		Headline: j.Headline, Tolerance: j.Tolerance, Gate: j.Gate, Score: sc, Counts: counts,
		Tests: j.Tests, Results: results, Finished: !o.Interrupted && o.Unreachable == nil,
	}
	if j.Currency != "" {
		// Saved so `countermark report` can show money the same way later.
		r.SourceInfo = map[string]string{"currency": j.Currency}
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
			What: "Can't save the run", Why: []string{err.Error()}}}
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
			What: "Can't reach " + j.Info.Name,
			Why:  []string{capital(o.Unreachable.Error()) + "."},
			Fixes: []ui.Fix{{Label: "Fix", Text: "run slower:", Command: "countermark run --concurrency 1"},
				{Label: "Or", Text: "pick up later:", Command: j.ResumeHint}},
			Note: fmt.Sprintf("%d of %d answers saved. Nothing was lost.", len(o.Results), len(j.Asked)),
		}}
	}
	a.event.ScoreBand = score.Band(sc)

	prev := j.Previous
	if prev == nil {
		prev = j.Store.before(r.ID)
	}
	in := report.Input{Run: r, Previous: prev, Currency: j.Currency, Sample: j.Sample}
	view2 := report.Build(in)
	files := []string{}
	if j.Report != "" {
		if err := writeReport(j.Report, report.HTML, in); err != nil {
			return r, err
		}
		files = append(files, j.Report)
	}
	if j.Badge != "" {
		if err := os.WriteFile(j.Badge, report.Badge(sc), 0o644); err != nil {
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
		ui.Printer{W: a.Out, M: ui.Plain}.Raw("score=%d pass=%d fail=%d unclear=%d gate=%d", sc, counts.Pass, counts.Fail, counts.Unclear, j.Gate)
	default:
		res := ui.Result{Agent: j.Info.Name, Score: sc, Delta: view2.Delta, Since: view2.SinceDate, Pass: counts.Pass, Fail: counts.Fail,
			Unclear: counts.Unclear, GradeC: counts.GradeC, Conflicts: counts.Conflicts, Skipped: counts.Skipped,
			ReportPath: displayPath(j.Report), Opened: opened, Gate: j.Gate, Files: files}
		for _, c := range view2.Causes {
			res.Causes = append(res.Causes, ui.Cause{Count: c.Count, Text: c.Short})
		}
		ui.ResultBlock(a.Out, m, res)
	}
	if j.Gate > 0 && sc < j.Gate {
		return r, &ExitError{Code: ExitBelowGate, ErrCode: "gate"}
	}
	return r, nil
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
	fh, err := os.Create(path)
	if err != nil {
		return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{
			What: "Can't write " + path, Why: []string{err.Error()},
			Fixes: []ui.Fix{{Label: "Fix", Text: "write it somewhere else, with report.out in countermark.yaml"}}}}
	}
	if err := report.Write(fh, f, in); err != nil {
		fh.Close()
		return err
	}
	return fh.Close()
}

// displayPath shows a relative path the way people type it: ./countermark-report.html.
func displayPath(p string) string {
	if p == "" || p[0] == '.' || p[0] == '/' || (len(p) > 1 && p[1] == ':') {
		return p
	}
	return "./" + p
}
