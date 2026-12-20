// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/ui"
)

// runWith runs the command line with extra commands, in plain mode.
func runWith(t *testing.T, debug bool, extra []*cobra.Command, args ...string) result {
	return runIn(t, nil, debug, extra, args...)
}

func runIn(t *testing.T, parent context.Context, debug bool, extra []*cobra.Command, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	plain := ui.Plain
	a := &App{Build: Build{Version: "test"}, Out: &out, Err: &errb, Mode: &plain, CacheDir: t.TempDir(),
		Getenv: func(string) string { return "" }, OpenBrowser: func(string) error { return nil }, extra: extra, parent: parent}
	if debug {
		args = append(args, "--debug")
	}
	return result{a.Run(args), out.String(), errb.String()}
}

// TestExitCodes checks each kind of failure gets its own exit code and an
// error that says what happened and what to do, with no stack trace unless
// --debug asks for one.
func TestExitCodes(t *testing.T) {
	cmd := func(name string, run func() error) *cobra.Command {
		return &cobra.Command{Use: name, RunE: func(*cobra.Command, []string) error { return run() }}
	}
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	// A cobra command keeps the flags of the first root it's added to, so
	// each run gets new ones.
	commands := func() []*cobra.Command {
		return []*cobra.Command{
			cmd("boom", func() error { panic("index out of range [3] with length 2") }),
			cmd("oops", func() error { return errors.New("a state Countermark never expects") }),
			cmd("nofile", func() error { _, err := os.ReadFile(missing); return err }),
		}
	}

	r := runWith(t, false, commands(), "boom")
	if r.code != ExitInternal || !strings.Contains(r.err, "Countermark hit a bug: index out of range") || !strings.Contains(r.err, IssueURL) ||
		!strings.Contains(r.err, "--debug") || strings.Contains(r.err, "goroutine") || strings.Contains(r.err, ".go:") {
		t.Errorf("panic: %d\n%s", r.code, r.err)
	}
	if r := runWith(t, true, commands(), "boom"); r.code != ExitInternal || !strings.Contains(r.err, "goroutine") {
		t.Errorf("panic with --debug shows no stack: %d\n%s", r.code, r.err)
	}
	if r := runWith(t, false, commands(), "oops"); r.code != ExitInternal || !strings.Contains(r.err, "hit a bug") {
		t.Errorf("internal error: %d\n%s", r.code, r.err)
	}
	if r := runWith(t, false, commands(), "nofile"); r.code != ExitConfig || !strings.Contains(r.err, "Couldn't read") || !strings.Contains(r.err, "missing.yaml") || !strings.Contains(r.err, "Fix") {
		t.Errorf("file error: %d\n%s", r.code, r.err)
	}
	for _, args := range [][]string{{"bogus"}, {"run", "--no-such-flag"}, {"version", "extra-arg"}} {
		if r := runWith(t, false, commands(), args...); r.code != ExitConfig || !strings.Contains(r.err, "countermark --help") {
			t.Errorf("%v: %d\n%s", args, r.code, r.err)
		}
	}
	// Ctrl+C in the middle of a command.
	ctx, cancel := context.WithCancel(context.Background())
	stop := &cobra.Command{Use: "slow", RunE: func(cmd *cobra.Command, _ []string) error {
		cancel()
		<-cmd.Context().Done()
		return errors.New("the query was cancelled")
	}}
	if r := runIn(t, ctx, false, []*cobra.Command{stop}, "slow"); r.code != ExitInterrupted || !strings.Contains(r.err, "Stopped") ||
		!strings.Contains(r.err, "half-written") || !strings.Contains(r.err, "countermark slow") {
		t.Errorf("Ctrl+C: %d\n%s", r.code, r.err)
	}

	codes := map[int]bool{}
	for _, c := range []int{ExitOK, ExitBelowGate, ExitConfig, ExitUnreachable, ExitInternal, ExitInterrupted} {
		if codes[c] {
			t.Errorf("exit code %d is used twice", c)
		}
		codes[c] = true
	}
	if ExitInterrupted != 130 {
		t.Errorf("an interrupt exits %d; shells expect 130 after Ctrl+C", ExitInterrupted)
	}
}
