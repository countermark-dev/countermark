package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/run"
	"github.com/countermark-dev/countermark/internal/ui"
)

func (a *App) runCmd() *cobra.Command {
	var gate, concurrency int
	var only string
	var resume, badge, noOpen bool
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
				return &ExitError{Code: ExitConfig, ErrCode: "tests", Err: err, Problem: &ui.Problem{What: "Can't read " + cfg.Gen.Tests, Why: []string{err.Error()}}}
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
			askable := map[string]bool{}
			for _, t := range tests {
				askable[t.ID] = t.Status != model.StatusConflict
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
			asked := pick(func(string) bool { return true })
			switch {
			case resume:
				last := st.latest(nil)
				if last == nil || last.Finished {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
						What: "Nothing to resume", Why: []string{"The last run finished."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "start a new run:", Command: "countermark run"}}}}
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
						What: "No finished run to take failures from", Fixes: []ui.Fix{{Label: "Fix", Text: "run everything first:", Command: "countermark run"}}}}
				}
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

			agent, err := conn.Agent(ctx, tests)
			if err != nil {
				return &ExitError{Code: ExitUnreachable, ErrCode: "unreachable", Err: err, Problem: &ui.Problem{
					What: "Can't reach the agent", Why: []string{capital(err.Error()) + "."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "check every connection and permission:", Command: "countermark doctor"}}}}
			}
			info, err := agent.Describe(ctx)
			if err != nil {
				return &ExitError{Code: ExitUnreachable, ErrCode: "unreachable", Err: err, Problem: &ui.Problem{
					What: "Can't reach the agent", Why: []string{capital(err.Error()) + "."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "check every connection and permission:", Command: "countermark doctor"}}}}
			}
			if cfg.Agent.Name != "" && info.Name == "" {
				info.Name = cfg.Agent.Name
			}

			opts := run.Options{Concurrency: cfg.Run.Concurrency, Timeout: cfg.Run.Timeout.Duration, Retries: cfg.Run.Retries,
				Tolerance: cfg.Tolerance(), Explain: conn.Explain, MinInterval: conn.MinInterval}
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
	return cmd
}
