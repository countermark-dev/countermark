package cli

import (
	"bufio"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/run"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/ui"
)

func (a *App) runCmd() *cobra.Command {
	var gate, concurrency, sample int
	var only string
	var resume, badge, noOpen, yes bool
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
			if only != "" && only != "failed" {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: fmt.Sprintf("--only %s isn't known", only), Why: []string{"Use --only failed to ask the failed and unclear tests again."}}}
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
						What: "No finished run to take failures from", Fixes: []ui.Fix{{Label: "Fix", Text: "run everything first:", Command: "countermark run"}}}}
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
						What: "--sample works on a new run only", Why: []string{"It can't be used with --resume or --only."}}}
				}
				seed := int64(7)
				if cfg.Gen.Seed != nil {
					seed = *cfg.Gen.Seed
				}
				asked = gen.Sample(asked, sample, seed)
				// The run and its score cover the sample only.
				within(asked)
			}
			switch {
			case len(asked) == 0:
			case conn.AskNote != "" && !a.JSON:
				if err := a.confirmAsk(len(asked), conn.Label, conn.AskNote, yes); err != nil {
					return err
				}
			case !a.Quiet:
				// The count goes to stderr, so --json output stays clean.
				p := ui.Printer{W: a.Err, M: a.mode()}
				p.Line("%s This run asks %d %s.", p.M.Arrow(), len(asked), plural(len(asked), "question", "questions"))
			}

			agent, err := conn.Agent(ctx, tests)
			if err != nil {
				var ae *entra.AuthError
				var te *entra.TimeoutError
				if errors.As(err, &ae) || errors.As(err, &te) {
					return &ExitError{Code: ExitConfig, ErrCode: "auth", Err: err, Problem: &ui.Problem{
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

			explain := conn.Explain
			if explain == nil {
				// Platforms with no measure definitions still get causes
				// from the queries the agent shares.
				explain = score.Explainer(nil)
			}
			opts := run.Options{Concurrency: cfg.Run.Concurrency, Timeout: cfg.Run.Timeout.Duration, Retries: cfg.Run.Retries,
				Tolerance: cfg.Tolerance(), Explain: explain, MinInterval: conn.MinInterval}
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
				ResumeHint: "countermark run --resume",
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
	f.StringVar(&only, "only", "", "failed: ask only the tests that failed or were unclear last time")
	f.BoolVar(&resume, "resume", false, "pick up an interrupted run")
	f.BoolVar(&badge, "badge", false, "also write countermark-badge.svg")
	f.BoolVar(&noOpen, "no-open", false, "don't open the report in a browser")
	f.IntVar(&sample, "sample", 0, "ask only N tests, picked across every source and kind, to try a small run first")
	f.BoolVar(&yes, "yes", false, "don't ask before sending questions to an agent that may bill for them")
	return cmd
}

// confirmAsk says how many questions are about to go to an agent that may
// bill for them. In a terminal it asks to go on; in CI, plain mode or with
// --yes it only says it.
func (a *App) confirmAsk(n int, label, note string, yes bool) error {
	p := ui.Printer{W: a.Err, M: a.mode()}
	m := p.M
	if !a.Quiet {
		p.Line("%s This run sends %d %s to the %s. %s", m.Arrow(), n, plural(n, "question", "questions"), label, note)
	}
	if yes || !m.Animate || a.Stdin == nil {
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

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
