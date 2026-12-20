// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/countermark-dev/countermark/internal/telemetry"
	"github.com/countermark-dev/countermark/internal/ui"
)

// TestUsageDataOnlyFromATerminal is guarantee 8 in TRUST.md, through the
// command line: in a terminal, the first command shows the notice and is the
// first to send. Without a terminal, with --yes, with --json before the notice
// has been seen, with DO_NOT_TRACK=1, in CI, or after `countermark telemetry
// off`, nothing is sent.
func TestUsageDataOnlyFromATerminal(t *testing.T) {
	t.Chdir(t.TempDir())
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		sent.Add(1)
	}))
	defer srv.Close()

	newClient := func(env map[string]string) *telemetry.Client {
		return &telemetry.Client{Version: "0.1.0-test", Dir: t.TempDir(), Endpoint: srv.URL, Key: "phc_test",
			Getenv: func(k string) string { return env[k] }, HTTP: srv.Client()}
	}
	run := func(c *telemetry.Client, terminal bool, args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		plain := ui.Plain
		a := &App{Build: Build{Version: "0.1.0-test"}, Out: &out, Err: &errb, Mode: &plain, CacheDir: t.TempDir(),
			Getenv: func(string) string { return "" }, OpenBrowser: func(string) error { return nil },
			Telemetry: c, Interactive: &terminal}
		a.Run(args)
		return errb.String()
	}
	const notice = "Countermark sends anonymous usage counts"
	expect := func(what string, want int32) {
		t.Helper()
		if got := sent.Load(); got != want {
			t.Fatalf("%s: %d requests in all, want %d", what, got, want)
		}
	}

	// Without a terminal: no notice, nothing sent.
	c := newClient(nil)
	if errOut := run(c, false, "version"); strings.Contains(errOut, notice) {
		t.Error("the notice was shown without a terminal")
	}
	expect("no terminal", 0)

	// --json in a terminal, before the notice has ever been seen: nothing.
	run(c, true, "version", "--json")
	expect("--json before the notice", 0)

	// --yes in a terminal: nobody is watching, so nothing.
	run(c, true, "init", "--yes", "--agent", "demo")
	expect("--yes", 0)

	// In a terminal: the notice, then the first event.
	if errOut := run(c, true, "version"); !strings.Contains(errOut, notice) {
		t.Fatalf("no notice in a terminal:\n%s", errOut)
	}
	expect("a terminal", 1)

	// The same install, later run from a pipe: nothing.
	run(c, false, "version")
	expect("a pipe after the notice", 1)

	// DO_NOT_TRACK and CI variables, in a terminal.
	for _, env := range []map[string]string{{"DO_NOT_TRACK": "1"}, {"CI": "true"}, {"GITHUB_ACTIONS": "true"}} {
		run(newClient(env), true, "version")
		run(newClient(env), true, "version")
	}
	expect("DO_NOT_TRACK or CI", 1)

	// countermark telemetry off, in a terminal, stops it for good.
	run(c, true, "telemetry", "off")
	run(c, true, "version")
	run(c, true, "demo", "--no-open")
	expect("after telemetry off", 1)
}
