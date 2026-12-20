// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// TestReleaseBuildTelemetry: with a key set by ldflags, as a release build
// has, the notice shows once, events are sent, and DO_NOT_TRACK and
// `countermark telemetry off` stop them.
func TestReleaseBuildTelemetry(t *testing.T) {
	srv := &capture{}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	exe := build(t, "-s -w -X github.com/countermark-dev/countermark/internal/telemetry.Key=phc_test_key -X main.version=0.1.0-test")
	env := append(home(t), "COUNTERMARK_TELEMETRY_URL="+ts.URL)

	_, errOut := runCM(t, exe, env, "version")
	if !strings.Contains(errOut, notice) {
		t.Fatalf("no first-run notice:\n%s", errOut)
	}
	if sent := srv.all(); len(sent) != 1 || !strings.Contains(sent[0], `"phc_test_key"`) || !strings.Contains(sent[0], `"command":"version"`) {
		t.Fatalf("sent: %v", sent)
	}
	if _, errOut = runCM(t, exe, env, "version"); strings.Contains(errOut, notice) {
		t.Error("the notice showed twice")
	}
	if srv.count() != 2 {
		t.Fatalf("second command sent %d in all", srv.count())
	}

	// DO_NOT_TRACK stops sending, for this command only.
	runCM(t, exe, append(env, "DO_NOT_TRACK=1"), "version")
	if srv.count() != 2 {
		t.Fatal("DO_NOT_TRACK=1 sent anyway")
	}

	// telemetry off stops it for good.
	if out, errOut := runCM(t, exe, env, "telemetry", "off"); !strings.Contains(strings.ToLower(out+errOut), "off") {
		t.Fatalf("telemetry off said:\n%s%s", out, errOut)
	}
	runCM(t, exe, env, "version")
	runCM(t, exe, env, "--no-color", "demo", "--no-open")
	if srv.count() != 2 {
		t.Fatalf("sent %d after telemetry off", srv.count())
	}
	out, errOut := runCM(t, exe, env, "telemetry", "status")
	if !strings.Contains(out+errOut, "turned off with `countermark telemetry off`") {
		t.Fatalf("status after off:\n%s%s", out, errOut)
	}
}
