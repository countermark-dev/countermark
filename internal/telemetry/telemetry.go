// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package telemetry is the only code in Countermark that sends usage data.
//
// What it sends is listed at https://countermark.sh/docs/usage-data and in
// AllowedFields below: a random install ID, the CLI version, OS and CPU, the
// command name, the platform kind, the number of tests, the score band, the run
// time, an error code, and whether COUNTERMARK_INTERNAL marks it as the
// Countermark team's own run. Never names, questions, answers, queries,
// numbers, file paths or credentials.
//
// It is only ever sent from a terminal, where the notice can be seen, and
// only after the notice has been shown once. It is off when DO_NOT_TRACK is
// set, after `countermark telemetry off`, in CI, without a terminal, and
// with --yes.
// Sending never blocks a command for more than 2 seconds and never fails one.
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Key is the PostHog project key, set at build time with
// -ldflags "-X github.com/countermark-dev/countermark/internal/telemetry.Key=...".
// When it is empty, nothing is sent.
var Key = ""

// DefaultEndpoint is PostHog's capture API (US cloud).
const DefaultEndpoint = "https://us.i.posthog.com/i/v0/e/"

// EndpointEnv overrides the endpoint, for tests and for a local fake
// server. It changes nothing in a build with no key.
const EndpointEnv = "COUNTERMARK_TELEMETRY_URL"

// Timeout is the most a send may take.
const Timeout = 2 * time.Second

// AllowedFields is every property that may ever be sent. A test checks this.
var AllowedFields = []string{
	"install_id", "version", "os", "arch", "command", "platform",
	"tests", "score_band", "run_seconds", "error_code", "internal",
	// Tells PostHog not to build a person profile from this event.
	"$process_person_profile",
}

// Event is what a command reports. Every field is optional.
type Event struct {
	Command   string        // "run", "gen", "demo"
	Platform  string        // agent kind: fabric, genie, cortex, http, mcp, demo
	Tests     int           // number of tests
	ScoreBand string        // from score.Band, never the exact score
	RunTime   time.Duration // how long the command took
	ErrorCode string        // a short code like "auth" or "unreachable", never a message
}

// Client sends events.
type Client struct {
	Version  string
	Dir      string // where state.json lives
	Endpoint string
	Key      string
	Getenv   func(string) string
	HTTP     *http.Client
	// Terminal says this run is in a terminal: stdin and stderr are both
	// terminals, so a person can see the notice. Without it nothing is sent.
	Terminal bool
	// Yes says the command was given --yes, which means nobody is
	// watching. Nothing is sent.
	Yes bool
}

// state is kept in the user config dir.
type state struct {
	InstallID   string `json:"install_id"`
	Disabled    bool   `json:"disabled,omitempty"`
	NoticeShown bool   `json:"notice_shown,omitempty"`
}

// New makes a client with the defaults.
func New(version string) *Client {
	dir := ""
	if d, err := os.UserConfigDir(); err == nil {
		dir = filepath.Join(d, "countermark")
	}
	c := &Client{Version: version, Dir: dir, Endpoint: DefaultEndpoint, Key: Key, Getenv: os.Getenv, HTTP: &http.Client{Timeout: Timeout}}
	if e := os.Getenv(EndpointEnv); e != "" {
		c.Endpoint = e
	}
	return c
}

func (c *Client) path() string { return filepath.Join(c.Dir, "telemetry.json") }

func (c *Client) load() state {
	var s state
	if c.Dir == "" {
		return s
	}
	if b, err := os.ReadFile(c.path()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func (c *Client) save(s state) error {
	if c.Dir == "" {
		return errors.New("no user config folder")
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	return os.WriteFile(c.path(), append(b, '\n'), 0o600)
}

// installID returns the random install ID, making one the first time.
func (c *Client) installID() string {
	s := c.load()
	if s.InstallID == "" {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return ""
		}
		s.InstallID = hex.EncodeToString(b)
		if c.save(s) != nil {
			return ""
		}
	}
	return s.InstallID
}

func truthy(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v != "" && v != "0" && v != "false" && v != "no"
}

// Enabled says whether events are sent, and why not.
func (c *Client) Enabled() (bool, string) {
	if truthy(c.Getenv("DO_NOT_TRACK")) {
		return false, "DO_NOT_TRACK is set"
	}
	if c.load().Disabled {
		return false, "turned off with `countermark telemetry off`"
	}
	// Source and snapshot builds have no key, and never send, wherever the
	// endpoint points.
	if c.Key == "" {
		return false, "this build has no usage data key"
	}
	if c.inCI() {
		return false, "this is a CI run"
	}
	if !c.Terminal {
		return false, "this isn't a terminal, so nobody could see the notice"
	}
	if c.Yes {
		return false, "--yes was given, so nobody is watching"
	}
	return true, ""
}

// SetEnabled turns sending on or off for this install.
func (c *Client) SetEnabled(on bool) error {
	s := c.load()
	s.Disabled = !on
	return c.save(s)
}

// Notice prints the first-run notice once per install. It says nothing when sending is off.
func (c *Client) Notice(w io.Writer) {
	if on, _ := c.Enabled(); !on {
		return
	}
	s := c.load()
	if s.NoticeShown {
		return
	}
	s.NoticeShown = true
	if c.save(s) != nil {
		return
	}
	fmt.Fprintln(w, "  Countermark sends anonymous usage counts: command, version, OS, number of tests and score band.")
	fmt.Fprintln(w, "  Never names, questions, answers or queries. See countermark.sh/docs/usage-data.")
	fmt.Fprintln(w, "  Turn it off with: countermark telemetry off  (or DO_NOT_TRACK=1)")
	fmt.Fprintln(w)
}

// InternalEnv set to 1 marks events as the Countermark team's own: our CI,
// release checks and demos. The analytics leave them out.
const InternalEnv = "COUNTERMARK_INTERNAL"

// CIVars are set by CI services. Any of them set means a CI run.
var CIVars = []string{"CI", "GITHUB_ACTIONS", "TF_BUILD", "GITLAB_CI", "BUILDKITE", "CIRCLECI", "JENKINS_URL", "TEAMCITY_VERSION", "BITBUCKET_BUILD_NUMBER", "CODEBUILD_BUILD_ID"}

func (c *Client) inCI() bool {
	for _, k := range CIVars {
		if truthy(c.Getenv(k)) {
			return true
		}
	}
	return false
}

// Payload is the exact body sent for an event.
func (c *Client) Payload(e Event) map[string]any {
	id := c.installID()
	props := map[string]any{
		"install_id":              id,
		"version":                 c.Version,
		"os":                      runtime.GOOS,
		"arch":                    runtime.GOARCH,
		"command":                 e.Command,
		"internal":                c.Getenv(InternalEnv) == "1",
		"$process_person_profile": false,
	}
	if e.Platform != "" {
		props["platform"] = e.Platform
	}
	if e.Tests > 0 {
		props["tests"] = e.Tests
	}
	if e.ScoreBand != "" {
		props["score_band"] = e.ScoreBand
	}
	if e.RunTime > 0 {
		props["run_seconds"] = int(e.RunTime.Round(time.Second).Seconds())
	}
	if e.ErrorCode != "" {
		props["error_code"] = e.ErrorCode
	}
	return map[string]any{
		"api_key":     c.Key,
		"event":       "command",
		"distinct_id": id,
		"properties":  props,
	}
}

// Send posts an event in the background. Wait on the returned channel, for
// at most Timeout, before the program exits. Errors are dropped.
func (c *Client) Send(e Event) <-chan struct{} {
	done := make(chan struct{})
	if on, _ := c.Enabled(); !on || !c.load().NoticeShown {
		// Off, or the notice hasn't been shown yet (a first run with
		// --json or --quiet): nothing is sent.
		close(done)
		return done
	}
	body, err := json.Marshal(c.Payload(e))
	if err != nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "countermark/"+c.Version)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
	}()
	return done
}

// Wait waits for a send to finish, up to Timeout.
func Wait(done <-chan struct{}) {
	select {
	case <-done:
	case <-time.After(Timeout):
	}
}

// Status prints whether sending is on and the exact payload of an example event.
func (c *Client) Status(w io.Writer) {
	on, why := c.Enabled()
	if on {
		fmt.Fprintf(w, "  Usage data is on. It goes to %s.\n", c.Endpoint)
	} else {
		fmt.Fprintf(w, "  Usage data is off: %s.\n", why)
	}
	fmt.Fprintln(w, "  This is exactly what a `countermark run` sends:")
	fmt.Fprintln(w)
	p := c.Payload(Event{Command: "run", Platform: "fabric", Tests: 176, ScoreBand: "70-84", RunTime: 372 * time.Second})
	if p["api_key"] == "" {
		p["api_key"] = "(none in this build)"
	}
	b, _ := json.MarshalIndent(p, "  ", "  ")
	fmt.Fprintf(w, "  %s\n", b)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  Turn it off with: countermark telemetry off  (or DO_NOT_TRACK=1)")
}

// Fields lists the property names in a payload, sorted.
func Fields(p map[string]any) []string {
	props, _ := p["properties"].(map[string]any)
	var out []string
	for k := range props {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
