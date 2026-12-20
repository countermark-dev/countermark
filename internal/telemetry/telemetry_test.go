// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package telemetry

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fake struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	f.mu.Lock()
	f.bodies = append(f.bodies, m)
	f.mu.Unlock()
	w.Write([]byte(`{"status":"Ok"}`))
}

// client is a release build in a terminal that has shown its notice: the
// only case where anything is sent.
func client(t *testing.T, url string, env map[string]string) *Client {
	c := &Client{Version: "0.1.0", Dir: t.TempDir(), Endpoint: url, Key: "phc_test", Terminal: true,
		Getenv: func(k string) string { return env[k] }, HTTP: &http.Client{Timeout: Timeout}}
	if err := c.save(state{NoticeShown: true}); err != nil {
		t.Fatal(err)
	}
	return c
}

func every() Event {
	return Event{Command: "run", Platform: "fabric", Tests: 176, ScoreBand: "70-84", RunTime: 6 * time.Minute, ErrorCode: "auth"}
}

// TestOnlyAllowedFields is the promise on the usage data page.
func TestOnlyAllowedFields(t *testing.T) {
	f := &fake{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := client(t, srv.URL, nil)
	Wait(c.Send(every()))
	if len(f.bodies) != 1 {
		t.Fatalf("%d requests, want 1", len(f.bodies))
	}
	body := f.bodies[0]
	for k := range body {
		if k != "api_key" && k != "event" && k != "distinct_id" && k != "properties" {
			t.Errorf("top-level field %q is sent", k)
		}
	}
	allowed := map[string]bool{}
	for _, k := range AllowedFields {
		allowed[k] = true
	}
	props := body["properties"].(map[string]any)
	for k := range props {
		if !allowed[k] {
			t.Errorf("field %q is sent but not on the allowed list", k)
		}
	}
	if len(props) != len(AllowedFields) {
		t.Errorf("sent %d fields, want all %d for a full event", len(props), len(AllowedFields))
	}
	if props["run_seconds"] != float64(360) || props["score_band"] != "70-84" {
		t.Errorf("properties: %v", props)
	}
	if id, _ := props["install_id"].(string); len(id) != 32 || body["distinct_id"] != id {
		t.Errorf("install id %q", id)
	}
}

func TestInstallIDIsStable(t *testing.T) {
	c := client(t, "http://127.0.0.1:1", nil)
	a, b := c.installID(), c.installID()
	if a == "" || a != b {
		t.Errorf("install id %q then %q", a, b)
	}
}

func TestOff(t *testing.T) {
	f := &fake{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	for _, v := range []string{"1", "true"} {
		c := client(t, srv.URL, map[string]string{"DO_NOT_TRACK": v})
		Wait(c.Send(every()))
	}
	c := client(t, srv.URL, nil)
	if err := c.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	Wait(c.Send(every()))
	if on, why := c.Enabled(); on || !strings.Contains(why, "telemetry off") {
		t.Errorf("enabled %v: %s", on, why)
	}
	for _, ep := range []string{DefaultEndpoint, srv.URL} {
		nokey := client(t, ep, nil)
		nokey.Key = ""
		if on, _ := nokey.Enabled(); on {
			t.Errorf("a build with no key sends to %s", ep)
		}
		Wait(nokey.Send(every()))
	}
	if len(f.bodies) != 0 {
		t.Errorf("%d requests sent while off", len(f.bodies))
	}
	c.SetEnabled(true)
	if on, _ := c.Enabled(); !on {
		t.Error("telemetry on didn't turn it back on")
	}
	if on, _ := client(t, srv.URL, map[string]string{"DO_NOT_TRACK": "0"}).Enabled(); !on {
		t.Error("DO_NOT_TRACK=0 turned it off")
	}
}

func TestSlowServerDoesNotBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer srv.Close()
	c := client(t, srv.URL, nil)
	start := time.Now()
	done := c.Send(every())
	if time.Since(start) > 100*time.Millisecond {
		t.Error("Send blocked")
	}
	Wait(done)
	if d := time.Since(start); d > Timeout+time.Second {
		t.Errorf("waited %v", d)
	}
}

func TestNoticeOnce(t *testing.T) {
	c := client(t, "http://127.0.0.1:1", nil)
	c.save(state{})
	var a, b bytes.Buffer
	c.Notice(&a)
	c.Notice(&b)
	if !strings.Contains(a.String(), "telemetry off") || b.Len() != 0 {
		t.Errorf("first:\n%s\nsecond:\n%s", a.String(), b.String())
	}
	off := client(t, "http://127.0.0.1:1", map[string]string{"DO_NOT_TRACK": "1"})
	var o bytes.Buffer
	off.Notice(&o)
	if o.Len() != 0 {
		t.Error("notice printed while off")
	}
}

func TestStatusShowsPayload(t *testing.T) {
	c := client(t, "http://127.0.0.1:1", nil)
	var b bytes.Buffer
	c.Status(&b)
	for _, want := range []string{"Usage data is on", `"score_band": "70-84"`, `"command": "run"`, "telemetry off"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("status is missing %q:\n%s", want, b.String())
		}
	}
	if len(Fields(c.Payload(Event{Command: "version"}))) != 7 {
		t.Errorf("minimal event fields: %v", Fields(c.Payload(Event{Command: "version"})))
	}
}

func TestInternal(t *testing.T) {
	for env, want := range map[string]bool{"": false, "1": true, "yes": false} {
		p := client(t, "http://127.0.0.1:1", map[string]string{InternalEnv: env}).Payload(Event{Command: "run"})["properties"].(map[string]any)
		if p["internal"] != want {
			t.Errorf("%s=%q: internal=%v", InternalEnv, env, p["internal"])
		}
		if _, ok := p["ci"]; ok {
			t.Error("a ci field is sent; a CI run never sends anything")
		}
	}
}

// TestNothingSentWithoutATerminal is guarantee 8 in TRUST.md: usage data is
// only sent from a terminal, after its notice has been shown. In CI, from a
// pipe, with --yes, with DO_NOT_TRACK or after `countermark telemetry off`,
// nothing is sent, and the reason is given.
func TestNothingSentWithoutATerminal(t *testing.T) {
	f := &fake{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	type tc struct {
		name, why string
		set       func(*Client)
	}
	cases := []tc{
		{"no terminal", "isn't a terminal", func(c *Client) { c.Terminal = false }},
		{"--yes", "--yes", func(c *Client) { c.Yes = true }},
		{"notice not shown yet", "", func(c *Client) { c.save(state{}) }},
		{"DO_NOT_TRACK", "DO_NOT_TRACK", func(c *Client) { c.Getenv = func(k string) string { return map[string]string{"DO_NOT_TRACK": "1"}[k] } }},
		{"telemetry off", "telemetry off", func(c *Client) { c.SetEnabled(false) }},
	}
	for _, k := range CIVars {
		k := k
		cases = append(cases, tc{k, "CI run", func(c *Client) { c.Getenv = func(e string) string { return map[string]string{k: "true"}[e] } }})
	}
	for _, x := range cases {
		c := client(t, srv.URL, nil)
		x.set(c)
		Wait(c.Send(every()))
		on, why := c.Enabled()
		if x.why != "" && (on || !strings.Contains(why, x.why)) {
			t.Errorf("%s: enabled=%v, reason %q", x.name, on, why)
		}
		var notice bytes.Buffer
		if c.Notice(&notice); x.why != "" && notice.Len() > 0 {
			t.Errorf("%s: the notice was printed", x.name)
		}
	}
	if len(f.bodies) != 0 {
		t.Fatalf("%d requests sent", len(f.bodies))
	}
	Wait(client(t, srv.URL, nil).Send(every()))
	if len(f.bodies) != 1 {
		t.Fatalf("a terminal run after the notice sent %d requests, want 1", len(f.bodies))
	}
}
