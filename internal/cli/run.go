// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/run"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/ui"
)

func (a *App) runCmd() *cobra.Command {
	var gate, concurrency, sample, repeat, minConsistency, phrasings int
	var only string
	var resume, badge, noOpen, yes, failAmbiguous, failPhrasing bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Asks the agent, scores, writes the report",
		Long:  "Asks your agent every question in the test file, compares each answer with the\nright one, and writes the report. Ctrl+C keeps every finished answer.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("gate") {
				cfg.Score.Gate = gate
			}
			if cmd.Flags().Changed("concurrency") {
				cfg.Run.Concurrency = concurrency
			}
			if cmd.Flags().Changed("repeat") {
				cfg.Run.Repeat = repeat
			}
			if cmd.Flags().Changed("min-consistency") {
				cfg.Score.MinConsistency = &minConsistency
			}
			if cmd.Flags().Changed("fail-on-ambiguous") {
				cfg.Score.FailOnAmbiguous = failAmbiguous
			}
			if cmd.Flags().Changed("phrasings") {
				cfg.Run.Phrasings = phrasings
			}
			if cmd.Flags().Changed("fail-on-phrasing") {
				cfg.Score.FailOnPhrasing = failPhrasing
			}
			if cfg.Run.Phrasings < 0 || cfg.Run.Phrasings > score.MaxPhrasings {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: fmt.Sprintf("--phrasings %d isn't allowed", cfg.Run.Phrasings), Why: []string{fmt.Sprintf("Ask from 0 to %d other phrasings of each question.", score.MaxPhrasings)},
					Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark run --phrasings 2"}}}}
			}
			if cfg.Run.Repeat < 1 || cfg.Run.Repeat > score.MaxRepeat {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: fmt.Sprintf("--repeat %d isn't allowed", cfg.Run.Repeat), Why: []string{fmt.Sprintf("Ask each question from 1 to %d times.", score.MaxRepeat)},
					Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark run --repeat 3"}}}}
			}
			maxFlip := -1 // no consistency check
			if m := cfg.Score.MinConsistency; m != nil {
				if *m < 0 || *m > 100 {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
						What: fmt.Sprintf("--min-consistency %d isn't allowed", *m), Why: []string{"Use a percent from 0 to 100."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark run --repeat 3 --min-consistency 5"}}}}
				}
				if cfg.Run.Repeat < 2 {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
						What: "--min-consistency needs --repeat", Why: []string{"Flips are found by asking each question more than once."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "ask each question three times:", Command: fmt.Sprintf("countermark run --repeat 3 --min-consistency %d", *m)}}}}
				}
				maxFlip = *m
			}
			if cfg.Score.FailOnPhrasing && cfg.Run.Phrasings == 0 && !resume {
				// Checked again after --resume, which keeps the last run's --phrasings.
				return needPhrasings()
			}
			if only != "" && only != "failed" {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: fmt.Sprintf("--only %s isn't known", only), Why: []string{"failed is the only value it takes."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "ask the failed and unclear tests again:", Command: "countermark run --only failed"}}}}
			}
			tests, err := gen.ReadTests(cfg.Gen.Tests)
			if err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "tests", Err: err, Problem: &ui.Problem{What: "Can't read " + cfg.Gen.Tests, Why: []string{sentence(strings.TrimPrefix(err.Error(), "yaml: "))},
					Fixes: []ui.Fix{{Label: "Fix", Text: "fix the line it names, or write the tests again:", Command: "countermark gen --refresh"}}}}
			}
			if len(tests) == 0 {
				return &ExitError{Code: ExitConfig, ErrCode: "tests", Problem: &ui.Problem{
					What: "No tests yet", Why: []string{cfg.Gen.Tests + " is missing or empty."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "write them:", Command: "countermark gen"}}}}
			}
			conn, err := a.connect(ctx, cfg)
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close() }()

			st := store{dir: RunsDir}
			var prior []model.Result
			id := ""
			var started time.Time
			tests = a.refreshRelative(ctx, conn, tests)
			askable := map[string]bool{}
			for _, t := range tests {
				askable[t.ID] = t.Status == model.StatusActive
			}
			pick := func(keep func(id string) bool) []model.Test {
				var out []model.Test
				for _, t := range tests {
					if askable[t.ID] && keep(t.ID) {
						out = append(out, t)
					}
				}
				return out
			}
			// within keeps only the tests a saved run held, so a resumed or
			// repeated sample stays a sample. Older saved runs hold no list.
			within := func(held []model.Test) {
				if len(held) == 0 {
					return
				}
				in := map[string]bool{}
				for _, t := range held {
					in[t.ID] = true
				}
				var kept []model.Test
				for _, t := range tests {
					if in[t.ID] {
						kept = append(kept, t)
					}
				}
				tests = kept
			}
			asked := pick(func(string) bool { return true })
			switch {
			case resume:
				last := st.latest(nil)
				if last == nil || last.Finished {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
						What: "Nothing to resume", Why: []string{"The last run finished."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "start a new run:", Command: "countermark run"}}}}
				}
				within(last.Tests)
				// The rest is asked as often as the run asked the first part,
				// so its answers and flip rate stay comparable.
				if !cmd.Flags().Changed("repeat") && last.Repeat > 1 {
					cfg.Run.Repeat = last.Repeat
				}
				if !cmd.Flags().Changed("phrasings") && last.Phrasings > 0 {
					cfg.Run.Phrasings = last.Phrasings
				}
				done := map[string]bool{}
				for _, r := range last.Results {
					if r.Verdict != model.Errored {
						done[r.TestID] = true
						prior = append(prior, r)
					}
				}
				asked = pick(func(id string) bool { return !done[id] })
				id, started = last.ID, last.StartedAt
			case only == "failed":
				last := st.latest(finished)
				if last == nil {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
						What: "No finished run to take failures from", Why: []string{"--only failed asks again the tests that failed in the last finished run."}, Fixes: []ui.Fix{{Label: "Fix", Text: "run everything first:", Command: "countermark run"}}}}
				}
				within(last.Tests)
				again := map[string]bool{}
				for _, r := range last.Results {
					if r.Verdict == model.Pass {
						prior = append(prior, r)
					} else {
						again[r.TestID] = true
					}
				}
				asked = pick(func(id string) bool { return again[id] })
			}

			if sample > 0 && len(asked) > sample {
				if resume || only != "" {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
						What: "--sample works on a new run only", Why: []string{"It can't be used with --resume or --only."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "leave out --sample, or start a new sample run:", Command: "countermark run --sample 10"}}}}
				}
				seed := int64(7)
				if cfg.Gen.Seed != nil {
					seed = *cfg.Gen.Seed
				}
				asked = gen.Sample(asked, sample, seed)
				// The run and its score cover the sample only.
				within(asked)
			}
			if cfg.Score.FailOnPhrasing && cfg.Run.Phrasings == 0 {
				return needPhrasings()
			}
			others := 0
			for _, t := range asked {
				others += run.PhrasingsToAsk(t, cfg.Run.Phrasings)
			}
			switch {
			case len(asked) == 0:
			case conn.AskNote != "" && !a.JSON:
				if err := a.confirmAsk(len(asked), cfg.Run.Repeat, others, conn.Label, conn.AskNote, yes); err != nil {
					return err
				}
			case !a.Quiet:
				// The count goes to stderr, so --json output stays clean.
				p := ui.Printer{W: a.Err, M: a.mode()}
				p.Line("%s This run asks %s.", p.M.Arrow(), questionCount(len(asked), cfg.Run.Repeat, others))
			}

			agent, err := conn.Agent(ctx, tests)
			if err != nil {
				var ae *entra.AuthError
				var te *entra.TimeoutError
				if errors.As(err, &ae) || errors.As(err, &te) {
					return &ExitError{Code: ExitUnreachable, ErrCode: "auth", Err: err, Problem: &ui.Problem{
						What: "Couldn't sign in", Why: []string{capital(strings.TrimSuffix(err.Error(), ".")) + "."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "check the sign-in:", Command: "countermark doctor"}}}}
				}
				return &ExitError{Code: ExitUnreachable, ErrCode: "unreachable", Err: err, Problem: &ui.Problem{
					What: "Can't reach the agent", Why: []string{sentence(err.Error())},
					Fixes: []ui.Fix{{Label: "Fix", Text: "check every connection and permission:", Command: "countermark doctor"}}}}
			}
			info, err := agent.Describe(ctx)
			if err != nil {
				return &ExitError{Code: ExitUnreachable, ErrCode: "unreachable", Err: err, Problem: &ui.Problem{
					What: "Can't reach the agent", Why: []string{sentence(err.Error())},
					Fixes: []ui.Fix{{Label: "Fix", Text: "check every connection and permission:", Command: "countermark doctor"}}}}
			}
			if cfg.Agent.Name != "" && info.Name == "" {
				info.Name = cfg.Agent.Name
			}

			cfg.Run.Timeout.Duration = answerTimeout(cfg.Run, conn.Timeout)
			explain := conn.Explain
			if explain == nil {
				// Platforms with no measure definitions still get causes
				// from the queries the agent shares.
				explain = score.Explainer(nil)
			}
			opts := run.Options{Concurrency: cfg.Run.Concurrency, Timeout: cfg.Run.Timeout.Duration, Retries: cfg.Run.Retries,
				Tolerance: cfg.Tolerance(), Explain: explain, Engine: conn.Engine, MinInterval: conn.MinInterval, Repeat: cfg.Run.Repeat,
				Phrasings: cfg.Run.Phrasings}
			if cfg.Run.RatePerMinute > 0 {
				if d := time.Minute / time.Duration(cfg.Run.RatePerMinute); d > opts.MinInterval {
					opts.MinInterval = d
				}
			}
			badgePath := ""
			if badge {
				badgePath = cfg.Report.Badge
			}
			_, err = a.ask(ctx, askJob{
				Agent: agent, Info: info, Tests: tests, Asked: asked, Prior: prior, Opts: opts,
				Headline: cfg.Score.HeadlineGrades, Tolerance: cfg.Score.Tolerance, Gate: cfg.Score.Gate, Currency: conn.Currency,
				Store: st, Report: cfg.Report.Out, Badge: badgePath, Open: !noOpen, ID: id, StartedAt: started,
				ResumeHint: "countermark run --resume", Repeat: cfg.Run.Repeat, MaxFlipRate: maxFlip,
				FailOnAmbiguous: cfg.Score.FailOnAmbiguous,
				Phrasings:       cfg.Run.Phrasings,
				FailOnPhrasing:  cfg.Score.FailOnPhrasing,
				NoCredit:        !cfg.Report.ShowCredit(),
				Provenance:      a.provenance(ctx, cfg, conn.Engine, tests),
			})
			if conn.LeftBehind != nil && !a.JSON {
				if left := conn.LeftBehind(); left != "" {
					p := ui.Printer{W: a.Err, M: a.mode()}
					p.Line("%s %s", p.M.Warn(), left)
				}
			}
			return err
		},
	}
	f := cmd.Flags()
	f.IntVar(&gate, "gate", 0, "fail (exit 1) when the score is below this")
	f.IntVar(&concurrency, "concurrency", 4, "questions asked at the same time")
	f.IntVar(&repeat, "repeat", 1, fmt.Sprintf("ask each question N times, 1 to %d; a question passes only when every run is right", score.MaxRepeat))
	f.IntVar(&minConsistency, "min-consistency", 0, "with --repeat: fail (exit 1) when the flip rate, the percent of questions that gave different answers, is above this")
	f.BoolVar(&failAmbiguous, "fail-on-ambiguous", false, "fail (exit 1) when an answer matches another definition of a measure instead of the one in countermark.yaml")
	f.IntVar(&phrasings, "phrasings", 0, fmt.Sprintf("also ask up to N other phrasings of each question from the tests file, 0 to %d; each is one more question sent to the agent", score.MaxPhrasings))
	f.BoolVar(&failPhrasing, "fail-on-phrasing", false, "with --phrasings: fail (exit 1) when another phrasing of any question gets a different answer")
	f.StringVar(&only, "only", "", "failed: ask only the tests that failed or were unclear last time")
	f.BoolVar(&resume, "resume", false, "pick up an interrupted run")
	f.BoolVar(&badge, "badge", false, "also write countermark-badge.svg")
	f.BoolVar(&noOpen, "no-open", false, "don't open the report in a browser")
	f.IntVar(&sample, "sample", 0, "ask only N tests, picked across every source and kind, to try a small run first")
	f.BoolVar(&yes, "yes", false, "don't ask before sending questions to an agent that may bill for them")
	document(f,
		flagDoc{Name: "gate", When: "in CI, so the job fails when the agent gets worse", Example: "countermark run --gate 75"},
		flagDoc{Name: "concurrency", When: "lower it when the agent says too many requests (429)", Example: "countermark run --concurrency 1"},
		flagDoc{Name: "repeat", When: "to find questions the agent answers differently each time", Example: "countermark run --repeat 3"},
		flagDoc{Name: "min-consistency", When: "in CI with --repeat, so too many changing answers fail the job", Example: "countermark run --repeat 3 --min-consistency 5"},
		flagDoc{Name: "fail-on-ambiguous", When: "in CI, once your team has settled which definition each measure uses", Example: "countermark run --fail-on-ambiguous"},
		flagDoc{Name: "phrasings", When: "to find questions the agent answers differently when they're worded another way", Example: "countermark run --phrasings 2"},
		flagDoc{Name: "fail-on-phrasing", When: "in CI with --phrasings, so an answer that changes with the wording fails the job", Example: "countermark run --phrasings 2 --fail-on-phrasing"},
		flagDoc{Name: "only", When: "after a fix, to ask again only what went wrong", Example: "countermark run --only failed"},
		flagDoc{Name: "resume", When: "a run stopped part way: Ctrl+C, a lost connection, exit 3 or 4", Example: "countermark run --resume"},
		flagDoc{Name: "badge", When: "you show the score in your README", Example: "countermark run --badge"},
		flagDoc{Name: "no-open", When: "over SSH, in CI or anywhere without a browser", Example: "countermark run --no-open"},
		flagDoc{Name: "sample", When: "a first run on a real agent, to check the setup and cost", Example: "countermark run --sample 10"},
		flagDoc{Name: "yes", When: "in a terminal, to skip the cost question; CI never asks", Example: "countermark run --yes"},
	)
	return withExamples(cmd,
		Example{"Ask every test and open the report", "countermark run"},
		Example{"Try 10 tests first, to check the setup and cost", "countermark run --sample 10"},
		Example{"Fail a CI job when the score is below 75", "countermark run --gate 75"},
		Example{"Ask again only the tests that failed last time", "countermark run --only failed"},
	)
}

// confirmAsk says how many questions are about to go to an agent that may
// bill for them. In a terminal it asks to go on; in CI, plain mode or with
// --yes it only says it.
func (a *App) confirmAsk(n, repeat, others int, label, note string, yes bool) error {
	p := ui.Printer{W: a.Err, M: a.mode()}
	m := p.M
	if !a.Quiet {
		// Wrapped at 80 columns (less in a narrower terminal), with each
		// further line lined up after the arrow.
		arrow := m.Arrow()
		indent := strings.Repeat(" ", ui.Columns(arrow)+1)
		width := helpWidth(m) - len(indent)
		text := fmt.Sprintf("This run sends %s to the %s. %s", questionCount(n, repeat, others), label, note)
		for i, l := range ui.Wrap(text, width) {
			if i == 0 {
				p.Line("%s %s", arrow, l)
			} else {
				p.Line("%s%s", indent, l)
			}
		}
	}
	if yes || !a.canAsk() {
		return nil
	}
	fmt.Fprint(a.Err, "Go on? [y/N] ")
	line, _ := bufio.NewReader(a.Stdin).ReadString('\n')
	if v := strings.ToLower(strings.TrimSpace(line)); v == "y" || v == "yes" {
		return nil
	}
	p.Line("%s Nothing was sent. Try a smaller run first: %s", m.Arrow(), m.Bold("countermark run --sample 20"))
	return silent(ExitInterrupted)
}

// needPhrasings is the error for --fail-on-phrasing without --phrasings.
func needPhrasings() error {
	return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
		What: "--fail-on-phrasing needs --phrasings", Why: []string{"Phrasing-sensitive questions are found by asking each question in other words too."},
		Fixes: []ui.Fix{{Label: "Fix", Text: "also ask up to 2 other phrasings of each question:", Command: "countermark run --phrasings 2 --fail-on-phrasing"}}}}
}

// answerTimeout is how long to wait for one answer: run.timeout when it's
// set, otherwise the longer of the general default and the platform's.
func answerTimeout(r config.Run, platform time.Duration) time.Duration {
	if r.TimeoutIsDefault && platform > r.Timeout.Duration {
		return platform
	}
	return r.Timeout.Duration
}

// questionCount says how many questions a run sends: "60 questions",
// "60 questions, 3 times each (180 in all)" with --repeat, and
// "60 questions and 120 other phrasings of them (180 in all)" with
// --phrasings. Each other phrasing is asked once.
func questionCount(n, repeat, others int) string {
	s := fmt.Sprintf("%d %s", n, plural(n, "question", "questions"))
	ph := fmt.Sprintf("%d other %s of %s", others, plural(others, "phrasing", "phrasings"), plural(n, "it", "them"))
	switch {
	case repeat > 1 && others > 0:
		s += fmt.Sprintf(", %d times each, and %s (%d in all)", repeat, ph, n*repeat+others)
	case repeat > 1:
		s += fmt.Sprintf(", %d times each (%d in all)", repeat, n*repeat)
	case others > 0:
		s += fmt.Sprintf(" and %s (%d in all)", ph, n+others)
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
