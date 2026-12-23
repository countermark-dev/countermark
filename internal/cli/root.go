// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/platform"
	"github.com/countermark-dev/countermark/internal/snowflake"
	"github.com/countermark-dev/countermark/internal/ui"
)

func (a *App) root() *cobra.Command {
	root := &cobra.Command{
		Use:           "countermark",
		Short:         "Tests for data agents",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ui.Help(a.Out, a.mode(), a.Build.Version)
			return nil
		},
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			a.ran = true
			if a.Debug != "" && a.Debug != "redacted" && a.Debug != "full" {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: "--debug=" + a.Debug + " isn't known", Why: []string{"--debug takes no value, or full."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "use --debug for a log without data values, or --debug=full for everything"}}}}
			}
			if cmd.Name() == "countermark" || cmd.Name() == "help" {
				return nil
			}
			a.event.Command = cmd.Name()
			if a.Build.Version != "" {
				snowflake.UserAgent = "countermark/" + a.Build.Version
				platform.UserAgent = snowflake.UserAgent
				platform.Version = a.Build.Version
			}
			platform.DebugLog, platform.DebugFull = nil, false
			switch a.Debug {
			case "":
			case "full":
				platform.DebugLog, platform.DebugFull = a.Err, true
				p := ui.Printer{W: a.Err, M: a.mode()}
				p.Line("%s This debug log has your company's data in it: questions, queries, results and answers. Share it only with people allowed to see that data.", p.M.Warn())
			default:
				platform.DebugLog = a.Err
			}
			platform.DeviceCode = a.DeviceCode
			platform.ConsentAsk = nil
			if asksForWrite(cmd.Name()) && a.canAsk() && !a.JSON {
				platform.ConsentAsk = a.askConsent
			}
			if a.Telemetry != nil {
				a.Telemetry.Terminal = a.inTerminal()
				f := cmd.Flags().Lookup("yes")
				a.Telemetry.Yes = f != nil && f.Value.String() == "true"
				if cmd.Name() != "telemetry" && !a.JSON && !a.Quiet {
					a.Telemetry.Notice(a.Err)
				}
			}
			return nil
		},
	}
	f := root.PersistentFlags()
	f.StringVar(&a.ConfigPath, "config", "", "use another config file")
	f.BoolVar(&a.JSON, "json", false, "machine-readable output")
	f.BoolVar(&a.NoColor, "no-color", false, "plain output (also NO_COLOR=1)")
	f.StringVar(&a.Debug, "debug", "", "full errors and HTTP logs, with data values hidden; --debug=full keeps them")
	f.Lookup("debug").NoOptDefVal = "redacted"
	f.BoolVar(&a.Quiet, "quiet", false, "only the result line")
	f.BoolVar(&a.DeviceCode, "device-code", false, "sign in to Microsoft with a code instead of the browser")
	document(f,
		flagDoc{Name: "config", When: "the file isn't countermark.yaml in this folder, or you keep one file per agent", Example: "countermark run --config staging.yaml"},
		flagDoc{Name: "json", When: "a script or CI step reads the result", Example: "countermark run --json"},
		flagDoc{Name: "no-color", When: "your terminal or log viewer shows odd characters", Example: "countermark run --no-color"},
		flagDoc{Name: "debug", When: "a command fails and its message doesn't say enough, or you're filing an issue", Example: "countermark doctor --debug"},
		flagDoc{Name: "quiet", When: "in scripts, when only the score matters", Example: "countermark run --quiet"},
		flagDoc{Name: "device-code", Platform: "Microsoft sign-in", When: "Fabric, Power BI or Foundry over SSH, in a container, or with no browser", Example: "countermark doctor --device-code"},
	)

	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd == root {
			ui.Help(a.Out, a.mode(), a.Build.Version)
			return
		}
		a.commandHelp(cmd)
	})
	root.CompletionOptions.DisableDefaultCmd = true

	root.AddCommand(a.demoCmd(), a.initCmd(), a.discoverCmd(), a.definitionsCmd(), a.doctorCmd(), a.genCmd(), a.verifyCmd(), a.runCmd(), a.reportCmd(), a.diffCmd(), a.ciCmd(),
		a.authCmd(), a.telemetryCmd(), a.selfUpdateCmd(), a.versionCmd())
	root.AddCommand(a.extra...)
	return root
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// asksForWrite says whether a command may ask for Fabric's write
// permissions: only the ones that find sources, and only in a terminal.
// run never asks.
func asksForWrite(cmd string) bool {
	switch cmd {
	case "init", "gen", "doctor":
		return true
	}
	return false
}

// askConsent shows why Microsoft's sign-in is about to ask for a write
// permission, and asks whether to go on.
func (a *App) askConsent(msg string) bool {
	p := a.printer()
	p.Blank()
	p.Line("%s %s", p.M.Warn(), msg)
	fmt.Fprint(a.Out, "Allow it? You'll sign in once more. [y/N] ")
	line, _ := bufio.NewReader(a.Stdin).ReadString('\n')
	v := strings.ToLower(strings.TrimSpace(line))
	return v == "y" || v == "yes"
}
