// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/platform"
	"github.com/countermark-dev/countermark/internal/report"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/telemetry"
	"github.com/countermark-dev/countermark/internal/ui"
	"github.com/countermark-dev/countermark/internal/update"
)

func noRuns() error {
	return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
		What: "No saved runs here", Why: []string{"Runs are saved in " + RunsDir + " when countermark run finishes."},
		Fixes: []ui.Fix{{Label: "Fix", Text: "run your tests:", Command: "countermark run"}}}}
}

func (a *App) reportCmd() *cobra.Command {
	var format, out, runID string
	var open bool
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Rebuilds or exports the last report",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := report.ParseFormat(format)
			if err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: capital(err.Error())}}
			}
			st := store{dir: RunsDir}
			var r *model.Run
			if runID != "" {
				if r, err = st.load(runID); err != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Err: err}
				}
			} else if r = st.latest(nil); r == nil {
				return noRuns()
			}
			in := report.Input{Run: r, Previous: st.before(r.ID), Currency: r.SourceInfo["currency"], Sample: r.SourceInfo["data"] == "sample",
				NoCredit: r.SourceInfo["credit"] == "off", FullReplies: a.Debug == "full"}
			if out == "-" {
				return report.Write(a.Out, f, in)
			}
			if out == "" {
				out = report.FileName(f)
			}
			if err := writeReport(out, f, in); err != nil {
				return err
			}
			p := a.printer()
			if !a.Quiet {
				if p.M.Animate {
					p.Line("%s Wrote %s", p.M.Ok(), p.M.Blue(displayPath(out)))
				} else {
					p.Raw("wrote %s", out)
				}
			}
			if open && f == report.HTML {
				_ = a.OpenBrowser(out)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "html", "html, md, json or junit")
	cmd.Flags().StringVar(&out, "out", "", "file to write, or - for the terminal")
	cmd.Flags().StringVar(&runID, "run", "", "a saved run ID instead of the latest")
	cmd.Flags().BoolVar(&open, "open", false, "open the report in a browser")
	document(cmd.Flags(),
		flagDoc{Name: "format", When: "md for a pull request or wiki, json for scripts, junit for CI test results", Example: "countermark report --format junit"},
		flagDoc{Name: "out", When: "to pick the file name, or - to print the report", Example: "countermark report --format md --out -"},
		flagDoc{Name: "run", When: "to rebuild an older run's report; run IDs are the file names in " + RunsDir, Example: "countermark report --run 20261214-084812.000"},
		flagDoc{Name: "open", When: "to look at the rebuilt report straight away", Example: "countermark report --open"},
	)
	return withExamples(cmd,
		Example{"Rebuild the last report and open it", "countermark report --open"},
		Example{"Write JUnit XML for your CI's test results", "countermark report --format junit"},
		Example{"Print Markdown for a pull request comment", "countermark report --format md --out -"},
		Example{"Write the results as JSON for a script", "countermark report --format json"},
	)
}

func (a *App) diffCmd() *cobra.Command {
	var format string
	var all bool
	cmd := &cobra.Command{
		Use:   "diff [old-run] [new-run]",
		Short: "Compares two runs",
		Long:  "Compares the last two runs, or the two run IDs given. Run IDs are the file\nnames in " + RunsDir + ".",
		Args:  cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			st := store{dir: RunsDir}
			var from, to *model.Run
			var err error
			switch len(args) {
			case 2:
				if from, err = st.load(args[0]); err == nil {
					to, err = st.load(args[1])
				}
			case 1:
				if from, err = st.load(args[0]); err == nil {
					to = st.latest(finished)
				}
			default:
				if to = st.latest(finished); to != nil {
					from = st.before(to.ID)
				}
			}
			if err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Err: err}
			}
			if to == nil {
				return noRuns()
			}
			if from == nil {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: "Only one run so far", Why: []string{"diff needs two runs to compare."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "fix something in the agent, then:", Command: "countermark run"}}}}
			}
			d := diffRuns(from, to, a.Now())
			d.All = all
			if format == "md" || format == "markdown" {
				fmt.Fprint(a.Out, diffMarkdown(d))
				return nil
			}
			if a.JSON {
				enc := json.NewEncoder(a.Out)
				enc.SetIndent("", "  ")
				return enc.Encode(struct {
					Schema string `json:"schema"`
					ui.DiffView
				}{DiffSchema, d})
			}
			ui.Diff(a.Out, a.mode(), d)
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "", "md for a pull request comment")
	cmd.Flags().BoolVar(&all, "all", false, "list every fixed test, not just the first few")
	document(cmd.Flags(),
		flagDoc{Name: "format", When: "to post the comparison in a pull request comment", Example: "countermark diff --format md"},
		flagDoc{Name: "all", When: "a fix changed many tests and you want to see each one", Example: "countermark diff --all"},
	)
	return withExamples(cmd,
		Example{"Compare the last two runs", "countermark diff"},
		Example{"Compare two saved runs by run ID", "countermark diff 20261213-101500.000 20261214-084812.000"},
		Example{"Write the comparison as Markdown for a pull request", "countermark diff --format md"},
		Example{"List every fixed test", "countermark diff --all"},
	)
}

func diffRuns(from, to *model.Run, now time.Time) ui.DiffView {
	before := map[string]model.Result{}
	for _, r := range from.Results {
		before[r.TestID] = r
	}
	tests := map[string]model.Test{}
	for _, t := range to.Tests {
		tests[t.ID] = t
	}
	label := func(t time.Time) string {
		if t.Format("2006-01-02") == now.Format("2006-01-02") {
			return "today"
		}
		return t.Format("Jan 2")
	}
	d := ui.DiffView{From: label(from.StartedAt), To: label(to.StartedAt), ScoreFrom: from.Score, ScoreTo: to.Score}
	if from.StartedAt.Format("2006-01-02") == to.StartedAt.Format("2006-01-02") {
		d.From = "last run"
	}
	cur := to.SourceInfo["currency"]
	for _, r := range to.Results {
		t, ok := tests[r.TestID]
		if !ok || !score.InScore(t, to.Headline) {
			continue
		}
		old, ok := before[r.TestID]
		if !ok {
			continue
		}
		if r.Flipped() && !old.Flipped() {
			d.Flipping = append(d.Flipping, ui.DiffFlip{Question: t.Question, Answers: strings.Join(report.RunsSaid(r, t.Unit, cur), " · ")})
		}
		switch {
		case old.Verdict != model.Pass && r.Verdict == model.Pass:
			d.Fixed = append(d.Fixed, t.Question)
		case old.Verdict == model.Pass && r.Verdict != model.Pass:
			now := r.GotText
			if now == "" {
				now = "no clear answer"
			}
			if len(r.Attempts) > 1 {
				now = strings.Join(report.RunsSaid(r, t.Unit, cur), " · ")
			}
			was := old.GotText
			if was == "" {
				was = model.FormatAnswer(t.Expected, t.Unit, cur)
			}
			if len(old.Attempts) > 1 {
				was = strings.Join(report.RunsSaid(old, t.Unit, from.SourceInfo["currency"]), " · ")
			}
			d.Broken = append(d.Broken, ui.DiffBroken{Question: t.Question, Was: was, Now: now})
		default:
			d.Unchanged++
		}
	}
	// Runs asked with --repeat also compare how often answers changed.
	if c := score.ConsistencyOf(from.Repeat, from.Tests, from.Results, from.Headline); c != nil {
		d.FlipFrom = &c.FlipRate
	}
	if c := score.ConsistencyOf(to.Repeat, to.Tests, to.Results, to.Headline); c != nil {
		d.FlipTo = &c.FlipRate
	}
	return d
}

func diffMarkdown(d ui.DiffView) string {
	since := d.From
	if since == "last run" || since == "today" {
		since = "the last run"
	}
	s := fmt.Sprintf("**Countermark: %d → %d** (%s since %s)\n\n", d.ScoreFrom, d.ScoreTo, signedInt(d.ScoreTo-d.ScoreFrom), since)
	if len(d.Broken) > 0 {
		s += "| Newly broken | Was | Now |\n|---|---:|---:|\n"
		for _, b := range d.Broken {
			s += fmt.Sprintf("| %s | %s | %s |\n", b.Question, b.Was, b.Now)
		}
		s += "\n"
	}
	if d.FlipFrom != nil || d.FlipTo != nil {
		s += fmt.Sprintf("Flip rate: %s → %s.\n\n", flipMD(d.FlipFrom), flipMD(d.FlipTo))
	}
	if len(d.Flipping) > 0 {
		s += "| Now gives different answers | Each run's answer |\n|---|---|\n"
		for _, f := range d.Flipping {
			s += fmt.Sprintf("| %s | %s |\n", f.Question, f.Answers)
		}
		s += "\n"
	}
	if len(d.Fixed) > 0 {
		s += fmt.Sprintf("%d fixed", len(d.Fixed))
		if d.All {
			s += ":\n\n"
			for _, f := range d.Fixed {
				s += "- " + f + "\n"
			}
		} else {
			s += ".\n"
		}
	}
	return s + fmt.Sprintf("\n%d unchanged.\n", d.Unchanged)
}

func flipMD(rate *int) string {
	if rate == nil {
		return "asked once"
	}
	return fmt.Sprintf("%d%%", *rate)
}

func signedInt(n int) string {
	if n > 0 {
		return fmt.Sprintf("+%d", n)
	}
	return fmt.Sprint(n)
}

func (a *App) doctorCmd() *cobra.Command {
	var ci bool
	cmd := withExamples(&cobra.Command{
		Use:   "doctor",
		Short: "Checks every connection and permission, with fixes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			var checks []platform.Check
			ciFailed := false
			if ci {
				getenv := a.Getenv
				if getenv == nil {
					getenv = os.Getenv
				}
				for _, c := range ciChecks(cfg, getenv) {
					checks = append(checks, platform.Check{Name: c.Name, OK: c.OK, Warn: c.Warn, Detail: c.Detail, Fix: c.Fix, Code: "config"})
					ciFailed = ciFailed || (!c.OK && !c.Warn)
				}
			}
			label := ""
			// A CI setup that can't sign in unattended stops here, before a
			// sign-in that would wait for a person.
			if !ciFailed {
				conn, err := a.connect(ctx, cfg)
				if err != nil {
					return err
				}
				defer func() { _ = conn.Close() }()
				label = conn.Label
				if conn.Doctor != nil {
					checks = append(checks, conn.Doctor(a.withProgress(ctx))...)
				}
				if c, ok := discoveryCheck(ctx, conn, checks); ok {
					checks = append(checks, c)
				}
			}
			if a.JSON {
				if err := writeDoctorJSON(a.Out, checks); err != nil {
					return err
				}
			}
			var uc []ui.Check
			code := ""
			for _, c := range checks {
				uc = append(uc, ui.Check{Name: c.Name, OK: c.OK, Warn: c.Warn, Detail: c.Detail, Why: c.Why, Fix: c.Fix, Command: c.Command, Note: c.Note})
				if !c.OK && !c.Warn && code == "" {
					code = c.Code
				}
			}
			problems := 0
			if !a.JSON {
				w := a.Out
				if a.Quiet {
					w = discard{}
				}
				_, _, problems = ui.Doctor(w, a.mode(), displayName(cfg.Agent.Name, label), uc)
			} else {
				for _, c := range uc {
					if !c.OK && !c.Warn {
						problems++
					}
				}
			}
			if problems > 0 {
				if code == "" {
					code = "permission"
				}
				exit := ExitConfig
				if code == "auth" || code == "unreachable" {
					exit = ExitUnreachable // can't reach or sign in, as opposed to a setting to fix
				}
				return &ExitError{Code: exit, ErrCode: code}
			}
			return nil
		},
	},
		Example{"Check every connection and permission, with the fix for each", "countermark doctor"},
		Example{"Get the checks as JSON, for a script", "countermark doctor --json"},
		Example{"See full errors and HTTP logs when a check fails", "countermark doctor --debug"},
		Example{"Check the setup can run in CI, with nobody there", "countermark doctor --ci"},
	)
	cmd.Flags().BoolVar(&ci, "ci", false, "also check the setup runs unattended: sign-in, secrets, the committed tests file")
	document(cmd.Flags(), flagDoc{Name: "ci", When: "In a CI job before countermark run, or on your machine before you commit the workflow",
		Example: "countermark doctor --ci"})
	return cmd
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func (a *App) telemetryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:       "telemetry [status|off|on]",
		Short:     "Shows or changes usage data",
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: []string{"status", "off", "on"},
		RunE: func(cmd *cobra.Command, args []string) error {
			t := a.Telemetry
			if t == nil {
				t = telemetry.New(a.Build.Version)
			}
			what := "status"
			if len(args) == 1 {
				what = args[0]
			}
			p := a.printer()
			switch what {
			case "status":
				p.Blank()
				t.Status(a.Out)
				p.Blank()
			case "off", "on":
				if err := t.SetEnabled(what == "on"); err != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{
						What: "Can't save the setting", Why: []string{err.Error()},
						Fixes: []ui.Fix{{Label: "Or", Text: "set it for this shell:", Command: "DO_NOT_TRACK=1"}}}}
				}
				if what == "off" {
					// Turning it off is never itself reported.
					a.event.Command = ""
					p.Line("%s Usage data is off.", p.M.Ok())
				} else {
					p.Line("%s Usage data is on. See exactly what's sent: countermark telemetry status", p.M.Ok())
				}
			default:
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: fmt.Sprintf("%q isn't a telemetry command", what), Why: []string{"Use status, off or on."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "see whether usage data is on:", Command: "countermark telemetry status"}}}}
			}
			return nil
		},
	}
	return withExamples(cmd,
		Example{"See whether usage data is on, and the exact event it sends", "countermark telemetry status"},
		Example{"Turn usage data off on this machine", "countermark telemetry off"},
		Example{"Turn it back on", "countermark telemetry on"},
	)
}

// UpdateAPI overrides the GitHub API address for self-update, for tests.
var UpdateAPI = ""

func (a *App) selfUpdateCmd() *cobra.Command {
	var check bool
	return func() *cobra.Command {
		c := &cobra.Command{
			Use:   "self-update",
			Short: "Updates a script install",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				ctx := cmd.Context()
				p := a.printer()
				exe, err := os.Executable()
				if err != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "update", Err: err}
				}
				if how := update.Managed(exe); how != "" {
					p.Line("%s This copy was installed by a package manager. Update it with: %s", p.M.Arrow(), p.M.Bold(how))
					return nil
				}
				u := update.New(a.Build.Version)
				if UpdateAPI != "" {
					u.API = UpdateAPI
				}
				rel, err := u.Latest(ctx)
				if err != nil {
					// A failed check isn't a problem with this copy: one line, and exit 0.
					p.Line("%s Can't check for updates right now: %s. countermark %s still works.", p.M.Arrow(), err, a.Build.Version)
					return nil
				}
				if !update.Newer(rel.Version(), a.Build.Version) {
					p.Line("%s countermark %s is the latest.", p.M.Ok(), a.Build.Version)
					return nil
				}
				if check {
					p.Line("%s countermark %s is out. You have %s. Update with: countermark self-update", p.M.Arrow(), rel.Version(), a.Build.Version)
					return nil
				}
				res, err := u.Apply(ctx, rel, exe)
				if err != nil {
					return &ExitError{Code: ExitUnreachable, ErrCode: "update", Err: err, Problem: &ui.Problem{
						What: "Update failed", Why: []string{sentence(err.Error())}, Note: "The installed version still works.",
						Fixes: []ui.Fix{{Label: "Fix", Text: "try again later:", Command: "countermark self-update"}}}}
				}
				p.Line("%s Updated countermark %s %s %s", p.M.Ok(), res.From, p.M.Arrow(), res.To)
				return nil
			},
		}
		c.Flags().BoolVar(&check, "check", false, "only say whether an update is out")
		document(c.Flags(),
			flagDoc{Name: "check", When: "to see whether a new version is out without installing it", Example: "countermark self-update --check"},
		)
		return withExamples(c,
			Example{"Update a copy installed with the install script", "countermark self-update"},
			Example{"Check for a new version without installing it", "countermark self-update --check"},
		)
	}()
}

func (a *App) versionCmd() *cobra.Command {
	return withExamples(&cobra.Command{
		Use:   "version",
		Short: "Version and build",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			b := a.Build
			info := map[string]string{"schema": VersionSchema, "version": b.Version, "commit": b.Commit, "date": b.Date, "go": goVersion(), "os": goOS() + "/" + goArch()}
			if a.JSON {
				enc := json.NewEncoder(a.Out)
				enc.SetIndent("", "  ")
				return enc.Encode(info)
			}
			fmt.Fprintf(a.Out, "countermark %s (%s, %s, %s, %s)\n", b.Version, orDash(b.Commit), orDash(b.Date), info["go"], info["os"])
			return nil
		},
	},
		Example{"Show the version, commit and build date", "countermark version"},
		Example{"Get the same as JSON, for a bug report or a script", "countermark version --json"},
	)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
