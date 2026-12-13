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
			if a.Debug != "" && a.Debug != "redacted" && a.Debug != "full" {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: "--debug=" + a.Debug + " isn't known",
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
			if asksForWrite(cmd.Name()) && a.mode().Animate && a.Stdin != nil && !a.JSON {
				platform.ConsentAsk = a.askConsent
			}
			if a.Telemetry != nil && cmd.Name() != "telemetry" && !a.JSON && !a.Quiet {
				a.Telemetry.Notice(a.Err)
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

	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd == root {
			ui.Help(a.Out, a.mode(), a.Build.Version)
			return
		}
		a.commandHelp(cmd)
	})
	root.CompletionOptions.DisableDefaultCmd = true

	root.AddCommand(a.demoCmd(), a.initCmd(), a.doctorCmd(), a.genCmd(), a.runCmd(), a.reportCmd(), a.diffCmd(),
		a.authCmd(), a.telemetryCmd(), a.selfUpdateCmd(), a.versionCmd())
	return root
}

// commandHelp prints one command's help in the house style.
func (a *App) commandHelp(cmd *cobra.Command) {
	p := a.printer()
	m := p.M
	p.Blank()
	p.Line("%s", m.Bold("countermark "+cmd.Name())+"  "+m.Grey(cmd.Short))
	if cmd.Long != "" {
		p.Blank()
		for _, l := range splitLines(cmd.Long) {
			p.Line("%s", l)
		}
	}
	p.Blank()
	p.Line("%s", m.Bold("Usage"))
	p.Line("  %s", cmd.UseLine())
	if cmd.HasAvailableLocalFlags() {
		p.Blank()
		p.Line("%s", m.Bold("Flags"))
		for _, l := range splitLines(cmd.LocalFlags().FlagUsagesWrapped(m.Width - 4)) {
			p.Line("%s", l)
		}
	}
	p.Blank()
	p.Line("%s", m.Grey("Global flags: --config --json --no-color --debug --quiet --device-code"))
	p.Blank()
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
