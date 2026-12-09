package cli

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/platform"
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
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			if cmd.Name() == "countermark" || cmd.Name() == "help" {
				return
			}
			a.event.Command = cmd.Name()
			if a.Debug {
				platform.DebugLog = a.Err
			}
			platform.ConsentAsk = nil
			if a.mode().Animate && a.Stdin != nil && !a.JSON {
				platform.ConsentAsk = a.askConsent
			}
			if a.Telemetry != nil && cmd.Name() != "telemetry" && !a.JSON && !a.Quiet {
				a.Telemetry.Notice(a.Err)
			}
		},
	}
	f := root.PersistentFlags()
	f.StringVar(&a.ConfigPath, "config", "", "use another config file")
	f.BoolVar(&a.JSON, "json", false, "machine-readable output")
	f.BoolVar(&a.NoColor, "no-color", false, "plain output (also NO_COLOR=1)")
	f.BoolVar(&a.Debug, "debug", false, "full errors and HTTP logs")
	f.BoolVar(&a.Quiet, "quiet", false, "only the result line")

	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd == root {
			ui.Help(a.Out, a.mode(), a.Build.Version)
			return
		}
		a.commandHelp(cmd)
	})
	root.CompletionOptions.DisableDefaultCmd = true

	root.AddCommand(a.demoCmd(), a.initCmd(), a.doctorCmd(), a.genCmd(), a.runCmd(), a.reportCmd(), a.diffCmd(),
		a.telemetryCmd(), a.selfUpdateCmd(), a.versionCmd())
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
	p.Line("%s", m.Grey("Global flags: --config --json --no-color --debug --quiet"))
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

// askConsent shows why Microsoft's sign-in is about to ask for a write
// permission, and asks whether to go on.
func (a *App) askConsent(msg string) bool {
	p := a.printer()
	p.Blank()
	p.Line("%s %s", p.M.Warn(), msg)
	fmt.Fprint(a.Out, "Ask for it now? [y/N] ")
	line, _ := bufio.NewReader(a.Stdin).ReadString('\n')
	v := strings.ToLower(strings.TrimSpace(line))
	return v == "y" || v == "yes"
}
