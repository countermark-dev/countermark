// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/run"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/trust"
)

// DemoReport is where the demo writes its report.
const DemoReport = "countermark-demo-report.html"

// demoLatency makes the sample agent answer at a believable pace in a terminal.
const demoLatency = 750 * time.Millisecond

func (a *App) demoCmd() *cobra.Command {
	var full, fix, noOpen bool
	var out string
	cmd := &cobra.Command{
		Use:   "demo",
		Short: "Full run on built-in sample data",
		Long:  "Runs everything on a built-in sales model and a sample agent built to make\ncommon mistakes. No accounts, no setup.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			size := demo.Quick
			if full {
				size = demo.Full
			}
			a.event.Platform = "demo"
			a.say("%s", "Using the built-in sample: a sales model and a sample agent")
			p, err := demo.Prepare(ctx, size, fix, nil)
			if err != nil {
				return err
			}
			a.say("%s Wrote %d tests from %d sources", a.mode().Ok(), len(p.Asked), sourceCount(p.Tests))

			latency := time.Duration(0)
			if a.mode().Animate {
				latency = demoLatency
			}
			p.Agent.Latency = latency
			info, _ := p.Agent.Describe(ctx)
			st := store{dir: a.demoRunsDir(size)}
			id := st.newID(a.Now())
			_, err = a.ask(ctx, askJob{
				Agent: p.Agent, Info: info, Tests: p.Tests, Asked: p.Asked,
				Opts:     run.Options{Concurrency: 4, Explain: demo.Explainer()},
				Headline: demo.Headline, Tolerance: score.DefaultTolerance.String(), Currency: "$", Sample: true,
				Store: st, Report: out, Open: !noOpen, ID: id, StartedAt: demo.Clock,
				ResumeHint: "countermark demo",
				Provenance: &model.Provenance{Version: a.Build.Version, Data: trust.Fingerprint(ctx, demo.NewEngine(), p.Tests)},
			})
			if err != nil {
				return err
			}
			if !fix && !a.Quiet && !a.JSON && a.mode().Animate {
				pr := a.printer()
				pr.Line("%s", pr.M.Grey("Try `countermark demo --fix` to run it again with the sample agent fixed."))
				pr.Blank()
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&full, "full", false, "the bigger sample: 176 tests from 4 sources")
	cmd.Flags().BoolVar(&fix, "fix", false, "run it again with the sample agent's mistakes fixed")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "don't open the report in a browser")
	cmd.Flags().StringVar(&out, "out", DemoReport, "where to write the report")
	document(cmd.Flags(),
		flagDoc{Name: "full", When: "you want to see every kind of test and a report like a real one", Example: "countermark demo --full"},
		flagDoc{Name: "fix", When: "after the first demo, to see a better score and what changed", Example: "countermark demo --fix"},
		flagDoc{Name: "no-open", When: "over SSH, in CI or anywhere without a browser", Example: "countermark demo --no-open"},
		flagDoc{Name: "out", When: "you want the report somewhere else", Example: "countermark demo --out reports/demo.html"},
	)
	return withExamples(cmd,
		Example{"Try Countermark on sample data, with no account", "countermark demo"},
		Example{"See the bigger sample: 176 tests from 4 sources", "countermark demo --full"},
		Example{"Run it again with the sample agent's mistakes fixed", "countermark demo --fix"},
		Example{"Run it without opening a browser, for CI or SSH", "countermark demo --no-open"},
	)
}

// demoRunsDir keeps demo runs out of the project, in the user cache folder.
func (a *App) demoRunsDir(s demo.Size) string {
	base := a.CacheDir
	if base == "" {
		var err error
		if base, err = os.UserCacheDir(); err != nil {
			base = os.TempDir()
		}
	}
	return filepath.Join(base, "countermark", "demo", s.Name)
}

func sourceCount(tests []model.Test) int {
	seen := map[string]bool{}
	for _, t := range tests {
		kind, _, _ := strings.Cut(t.Source, ":")
		seen[kind] = true
	}
	return len(seen)
}
