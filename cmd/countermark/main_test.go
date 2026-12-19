// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package main

import (
	"github.com/countermark-dev/countermark/internal/telemetry"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// These tests build the real binary, the way a source build and a release
// build are made, and check what it sends.

type capture struct {
	mu     sync.Mutex
	bodies []string
}

func (c *capture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.bodies = append(c.bodies, string(b))
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (c *capture) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.bodies...)
}

func (c *capture) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.bodies)
}

func build(t *testing.T, ldflags string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the binary")
	}
	exe := filepath.Join(t.TempDir(), "countermark")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	args := []string{"build", "-trimpath", "-o", exe}
	if ldflags != "" {
		args = append(args, "-ldflags", ldflags)
	}
	cmd := exec.Command("go", append(args, ".")...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return exe
}

// home is a fresh user config folder, so the first-run notice shows.
func home(t *testing.T) []string {
	d := t.TempDir()
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "HOME", "APPDATA", "XDG_CONFIG_HOME", "USERPROFILE", "DO_NOT_TRACK", "CI":
			continue
		}
		env = append(env, kv)
	}
	return append(env, "HOME="+d, "USERPROFILE="+d, "APPDATA="+d, "XDG_CONFIG_HOME="+d)
}

func runCM(t *testing.T, exe string, env []string, args ...string) (stdout, stderr string) {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	cmd.Dir = t.TempDir()
	var o, e strings.Builder
	cmd.Stdout, cmd.Stderr = &o, &e
	if err := cmd.Run(); err != nil {
		t.Fatalf("countermark %s: %v\n%s%s", strings.Join(args, " "), err, o.String(), e.String())
	}
	return o.String(), e.String()
}

const notice = "Countermark sends anonymous usage counts"

// TestSourceBuildSendsNothing: a build with no key (a source build, or a
// GoReleaser snapshot) never sends, even pointed at a server.
func TestSourceBuildSendsNothing(t *testing.T) {
	srv := &capture{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	exe := build(t, "-s -w")
	env := append(home(t), "COUNTERMARK_TELEMETRY_URL="+ts.URL)
	out, errOut := runCM(t, exe, env, "telemetry", "status")
	if !strings.Contains(out+errOut, "this build has no usage data key") || !strings.Contains(out+errOut, "(none in this build)") {
		t.Fatalf("status:\n%s%s", out, errOut)
	}
	_, errOut = runCM(t, exe, env, "--no-color", "demo", "--no-open")
	if strings.Contains(errOut, notice) {
		t.Error("a build with no key showed the usage data notice")
	}
	runCM(t, exe, env, "version")
	if n := srv.count(); n != 0 {
		t.Fatalf("a build with no key sent %d requests", n)
	}
}

// TestReleaseBuildSendsNothingWithoutATerminal is guarantee 8 in TRUST.md,
// on a real release build with a usage data key: run from a pipe, as in CI
// or a script, it shows no notice and sends nothing, with or without --yes,
// and a CI variable does the same. `telemetry status` says why it's off.
// Sending from a terminal is tested in internal/cli (TestUsageDataOnlyFromATerminal).
func TestReleaseBuildSendsNothingWithoutATerminal(t *testing.T) {
	srv := &capture{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	exe := build(t, "-s -w -X github.com/countermark-dev/countermark/internal/telemetry.Key=phc_test_key -X main.version=0.1.0-test")
	var env []string
	for _, kv := range home(t) {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(telemetry.CIVars, strings.ToUpper(k)) {
			env = append(env, kv)
		}
	}
	env = append(env, "COUNTERMARK_TELEMETRY_URL="+ts.URL)

	for _, args := range [][]string{{"version"}, {"version"}, {"--no-color", "demo", "--no-open"}, {"init", "--yes", "--agent", "demo"}} {
		if _, errOut := runCM(t, exe, env, args...); strings.Contains(errOut, notice) {
			t.Errorf("countermark %s showed the usage data notice from a pipe", strings.Join(args, " "))
		}
	}
	out, errOut := runCM(t, exe, env, "telemetry", "status")
	if !strings.Contains(out+errOut, "Usage data is off: this isn't a terminal") {
		t.Errorf("status from a pipe:\n%s%s", out, errOut)
	}
	out, errOut = runCM(t, exe, append(env, "GITHUB_ACTIONS=true"), "telemetry", "status")
	if !strings.Contains(out+errOut, "Usage data is off: this is a CI run") {
		t.Errorf("status in CI:\n%s%s", out, errOut)
	}
	runCM(t, exe, append(env, "CI=true"), "--no-color", "demo", "--no-open")
	if n := srv.count(); n != 0 {
		t.Fatalf("sent %d requests without a terminal", n)
	}
}
