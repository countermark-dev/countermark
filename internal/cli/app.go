// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package cli is the countermark command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/platform"
	"github.com/countermark-dev/countermark/internal/telemetry"
	"github.com/countermark-dev/countermark/internal/ui"
)

// Exit codes, as documented at countermark.sh/docs/exit-codes.
const (
	ExitOK          = 0   // ran fine, score at or above the gate
	ExitBelowGate   = 1   // score below the gate
	ExitConfig      = 2   // config, usage or permission problem
	ExitUnreachable = 3   // can't reach or sign in to the platform or agent, or rate limited past retries
	ExitInternal    = 4   // a bug in Countermark; please report it
	ExitInterrupted = 130 // stopped with Ctrl+C or a no; finished answers are saved
)

// IssueURL is where a bug in Countermark gets reported.
const IssueURL = "https://github.com/countermark-dev/countermark/issues/new?template=bug_report.yml"

// Build is set by the linker for release builds.
type Build struct {
	Version string
	Commit  string
	Date    string
}

// App holds what every command shares.
type App struct {
	Build  Build
	Out    io.Writer
	Err    io.Writer
	Stdout *os.File // for terminal detection; nil in tests
	Stdin  *os.File // for the init wizard; nil means no prompts
	// Interactive, when set, says whether Stdin is a terminal, for tests.
	Interactive *bool
	// extra are commands tests add, and parent a context they cancel.
	extra  []*cobra.Command
	parent context.Context
	// ran is set once a command starts, so an error before it is a usage
	// error and one after it isn't.
	ran    bool
	Getenv func(string) string
	Now    func() time.Time

	// Global flags.
	ConfigPath string
	JSON       bool
	NoColor    bool
	Debug      string // "", "redacted" or "full"
	Quiet      bool
	DeviceCode bool

	// Mode overrides terminal detection, for tests.
	Mode *ui.Mode
	// OpenBrowser opens a file in the browser; replaced in tests.
	OpenBrowser func(path string) error
	// CacheDir holds demo runs; empty means the user cache folder.
	CacheDir string
	// Telemetry is nil in tests.
	Telemetry *telemetry.Client

	event telemetry.Event
}

// ExitError carries an exit code and, usually, a three-line problem to print.
type ExitError struct {
	Code    int
	Problem *ui.Problem
	Err     error
	// ErrCode is the short code sent with usage data: "config", "auth", "unreachable".
	ErrCode string
}

func (e *ExitError) Error() string {
	if e.Problem != nil {
		return e.Problem.What
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("exit %d", e.Code)
}

func (e *ExitError) Unwrap() error { return e.Err }

// silent is an exit code with nothing more to print.
func silent(code int) error { return &ExitError{Code: code} }

func (a *App) mode() ui.Mode {
	if a.Mode != nil {
		m := *a.Mode
		if a.NoColor {
			m.Color = false
		}
		return m
	}
	return ui.Detect(a.Stdout, a.NoColor)
}

func (a *App) printer() ui.Printer { return ui.Printer{W: a.Out, M: a.mode()} }

// withProgress shows slow steps, like waiting for an agent's answer, on
// stderr while they run: a spinner with the seconds so far in a terminal,
// one line in plain mode and CI. --quiet shows nothing.
func (a *App) withProgress(ctx context.Context) context.Context {
	if a.Quiet {
		return ctx
	}
	m := a.mode()
	return platform.WithProgress(ctx, func(text string) func() {
		return ui.StartWaiting(a.Err, m, text).Stop
	})
}

// say prints a line unless --quiet or --json.
func (a *App) say(format string, args ...any) {
	if a.Quiet || a.JSON {
		return
	}
	p := a.printer()
	if !p.M.Animate {
		p.Raw(format, args...)
		return
	}
	p.Line(format, args...)
}

// Run runs the command line and returns the exit code.
func (a *App) Run(args []string) int {
	if a.Getenv == nil {
		a.Getenv = os.Getenv
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	if a.OpenBrowser == nil {
		a.OpenBrowser = openBrowser
	}
	parent := a.parent
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt)
	defer stop()

	start := time.Now()
	err := a.execute(ctx, args)

	code := ExitOK
	var ee *ExitError
	var pe *os.PathError
	switch {
	case err == nil:
	case ctx.Err() != nil && !(errors.As(err, &ee) && ee.Code == ExitInterrupted):
		// Ctrl+C, in a command with nothing of its own to say about it.
		code = ExitInterrupted
		a.event.ErrorCode = "interrupted"
		again := "countermark " + strings.Join(args, " ")
		a.printError(&ExitError{Code: ExitInterrupted, Problem: &ui.Problem{What: "Stopped", Warn: true,
			Why:   []string{"Nothing is half-written: Countermark writes each file whole or not at all."},
			Fixes: []ui.Fix{{Label: "Again", Text: "run it again when you're ready:", Command: strings.TrimSpace(again)}}}})
	case errors.As(err, &ee):
		code = ee.Code
		a.event.ErrorCode = ee.ErrCode
		a.printError(ee)
	case !a.ran:
		// Flag and argument errors from cobra, before the command ran.
		code = ExitConfig
		a.event.ErrorCode = "usage"
		a.printError(&ExitError{Code: ExitConfig, Problem: &ui.Problem{What: strings.TrimSuffix(err.Error(), "."),
			Fixes: []ui.Fix{{Label: "Help", Text: "see the commands and flags:", Command: "countermark --help"}}}})
	case errors.As(err, &pe):
		code = ExitConfig
		a.event.ErrorCode = "file"
		a.printError(&ExitError{Code: ExitConfig, Err: err, Problem: &ui.Problem{
			What: fmt.Sprintf("Couldn't %s %s", pathOp(pe.Op), pe.Path), Why: []string{sentence(pe.Err.Error())},
			Fixes: []ui.Fix{{Label: "Fix", Text: "check the folder exists and that you can read and write in it, then run the command again."}}}})
	default:
		code = ExitInternal
		a.event.ErrorCode = "internal"
		a.printError(internalProblem(err.Error(), ""))
	}

	if a.Telemetry != nil && a.event.Command != "" {
		a.event.RunTime = time.Since(start)
		telemetry.Wait(a.Telemetry.Send(a.event))
	}
	return code
}

// execute runs the command, and turns a panic into a bug report instead of
// a stack trace. The trace is shown only with --debug.
func (a *App) execute(ctx context.Context, args []string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			stack := ""
			if a.Debug != "" {
				stack = string(debug.Stack())
			}
			err = internalProblem(fmt.Sprint(r), stack)
		}
	}()
	root := a.root()
	root.SetArgs(args)
	root.SetOut(a.Out)
	root.SetErr(a.Err)
	return root.ExecuteContext(ctx)
}

// internalProblem is a bug in Countermark: what happened, that it isn't the
// user's doing, and where to report it.
func internalProblem(what, stack string) *ExitError {
	pr := &ui.Problem{What: "Countermark hit a bug: " + strings.TrimSuffix(what, "."),
		Why:   []string{"This isn't caused by your config or your agent. Anything already saved is safe."},
		Fixes: []ui.Fix{{Label: "Report it", Text: "with what you ran and the output of countermark version:", Command: IssueURL}}}
	if stack == "" {
		pr.Note = "Run the command again with --debug to see where it happened."
	} else {
		pr.Why = append(pr.Why, "Debug: "+stack)
	}
	return &ExitError{Code: ExitInternal, ErrCode: "internal", Problem: pr}
}

// pathOp is a file operation in words.
func pathOp(op string) string {
	switch op {
	case "open", "read", "stat", "lstat", "readdir":
		return "read"
	case "mkdir", "write", "rename", "chmod", "create", "remove":
		return "write"
	}
	return op
}

// canAsk reports whether Countermark may ask a question: output is a
// terminal it animates, and input is a terminal too. Tests pass a reader.
func (a *App) canAsk() bool {
	if a.Stdin == nil || !a.mode().Animate {
		return false
	}
	if a.Interactive != nil {
		return *a.Interactive
	}
	return term.IsTerminal(int(a.Stdin.Fd()))
}

// inTerminal says a person is at a terminal: stdin and stderr are both
// terminals. Usage data is only ever sent then, where its notice is seen.
func (a *App) inTerminal() bool {
	if a.Interactive != nil {
		return *a.Interactive
	}
	e, ok := a.Err.(*os.File)
	return ok && a.Stdin != nil && term.IsTerminal(int(a.Stdin.Fd())) && term.IsTerminal(int(e.Fd()))
}

func (a *App) printError(e *ExitError) {
	if e.Problem == nil && e.Err == nil {
		return
	}
	p := ui.Printer{W: a.Err, M: a.mode()}
	pr := e.Problem
	if pr == nil {
		pr = &ui.Problem{What: capital(e.Err.Error())}
	}
	if a.Debug != "" && e.Err != nil {
		pr.Why = append(pr.Why, "Debug: "+fmt.Sprintf("%+v", e.Err))
	}
	p.Blank()
	p.Problem(*pr)
	p.Blank()
}

func capital(s string) string {
	if s == "" {
		return s
	}
	// A setting name like auth.method or agent.url stays as it's written.
	if w, _, _ := strings.Cut(s, " "); strings.Contains(w, ".") && !strings.HasSuffix(w, ".") {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// loadConfig reads countermark.yaml (or --config) and turns errors into problems.
func (a *App) loadConfig() (*config.Config, error) {
	path := a.ConfigPath
	if path == "" {
		path = "countermark.yaml"
	}
	cfg, err := config.Load(path)
	if err == nil {
		return cfg, nil
	}
	var ce *config.Error
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, &ExitError{Code: ExitConfig, ErrCode: "config", Err: err, Problem: &ui.Problem{
			What:  "No " + path + " here",
			Why:   []string{"Countermark needs to know which agent to test."},
			Fixes: []ui.Fix{{Label: "Fix", Text: "connect your agent:", Command: "countermark init"}, {Label: "Or", Text: "try it on sample data:", Command: "countermark demo"}},
		}}
	case errors.As(err, &ce):
		where := path
		if ce.Line > 0 {
			where = fmt.Sprintf("%s line %d", path, ce.Line)
		}
		pr := &ui.Problem{What: "Problem in " + where, Why: []string{ce.What}}
		if ce.Fix != "" {
			pr.Fixes = []ui.Fix{{Label: "Fix", Text: ce.Fix}}
		}
		return nil, &ExitError{Code: ExitConfig, ErrCode: "config", Err: err, Problem: pr}
	}
	return nil, &ExitError{Code: ExitConfig, ErrCode: "config", Err: err}
}

// connect opens the platform in the config.
func (a *App) connect(ctx context.Context, cfg *config.Config) (*platform.Conn, error) {
	a.event.Platform = cfg.Agent.Kind
	if missing := cfg.MissingEnv(); len(missing) > 0 {
		what, it := "Environment variable "+missing[0]+" isn't set", "it"
		if len(missing) > 1 {
			what, it = "Environment variables "+strings.Join(missing, ", ")+" aren't set", "them"
		}
		return nil, &ExitError{Code: ExitConfig, ErrCode: "config", Err: errors.New(what), Problem: &ui.Problem{
			What:  what,
			Why:   []string{cfg.Path() + " uses " + refs(missing) + " to reach the agent. Nothing was asked."},
			Fixes: []ui.Fix{{Label: "Fix", Text: "set " + it + " in this shell, or in CI pass " + it + " in from a secret."}},
		}}
	}
	c, err := platform.Open(ctx, cfg)
	if err == nil {
		return c, nil
	}
	var ns *platform.NotSupported
	if errors.As(err, &ns) {
		return nil, &ExitError{Code: ExitConfig, ErrCode: "config", Err: err, Problem: &ui.Problem{
			What: fmt.Sprintf("This build can't connect to %q agents", ns.Kind),
			Why:  []string{"It supports: " + strings.Join(platform.Kinds(), ", ") + "."},
			Fixes: []ui.Fix{{Label: "Fix", Text: "update countermark:", Command: "countermark self-update"},
				{Label: "Or", Text: "check agent.kind in", Command: cfg.Path()}},
		}}
	}
	var ce *config.Error
	if errors.As(err, &ce) {
		pr := &ui.Problem{What: "Problem in " + cfg.Path(), Why: []string{ce.What + "."}}
		if ce.Fix != "" {
			pr.Fixes = []ui.Fix{{Label: "Fix", Text: ce.Fix}}
		}
		return nil, &ExitError{Code: ExitConfig, ErrCode: "config", Err: err, Problem: pr}
	}
	return nil, &ExitError{Code: ExitUnreachable, ErrCode: "unreachable", Err: err, Problem: &ui.Problem{
		What:  "Can't connect to the " + platform.Label(cfg.Agent.Kind),
		Why:   []string{capital(err.Error())},
		Fixes: []ui.Fix{{Label: "Fix", Text: "check every connection and permission:", Command: "countermark doctor"}},
	}}
}

// fileProblem turns a problem in a file the user wrote into exit code 2,
// with the file's own fix. It returns nil for any other error.
func fileProblem(err error) *ExitError {
	var fe *model.FileError
	if !errors.As(err, &fe) {
		return nil
	}
	return &ExitError{Code: ExitConfig, ErrCode: "file", Err: err, Problem: &ui.Problem{
		What:  "Problem in " + fe.Path,
		Why:   []string{sentence(fe.Problem)},
		Fixes: []ui.Fix{{Label: "Fix", Text: sentence(fe.Fix)}},
	}}
}

// refs writes names as ${A}, ${B}.
func refs(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = "${" + n + "}"
	}
	return strings.Join(out, ", ")
}

// sources finds the platform's sources, which may need the network.
func (a *App) sources(ctx context.Context, cfg *config.Config, conn *platform.Conn) ([]model.TruthSource, error) {
	all, err := conn.TruthSources(ctx)
	if err == nil {
		return all, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if fe := fileProblem(err); fe != nil {
		return nil, fe
	}
	return nil, &ExitError{Code: ExitUnreachable, ErrCode: "unreachable", Err: err, Problem: &ui.Problem{
		What:  "Can't read the sources of the " + platform.Label(cfg.Agent.Kind),
		Why:   []string{capital(err.Error())},
		Fixes: []ui.Fix{{Label: "Fix", Text: "check every connection and permission:", Command: "countermark doctor"}},
	}}
}

// sentence is s with a capital letter and one full stop at the end.
func sentence(s string) string {
	s = strings.TrimRight(strings.TrimSpace(s), ".")
	return capital(s) + "."
}
