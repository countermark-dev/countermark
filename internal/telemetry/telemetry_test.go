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

func client(t *testing.T, url string, env map[string]string) *Client {
	return &Client{Version: "0.1.0", Dir: t.TempDir(), Endpoint: url, Key: "phc_test",
		Getenv: func(k string) string { return env[k] }, HTTP: &http.Client{Timeout: Timeout}}
}

func every() Event {
	return Event{Command: "run", Platform: "fabric", Tests: 176, ScoreBand: "70-84", RunTime: 6 * time.Minute, ErrorCode: "auth"}
}

// TestOnlyAllowedFields is the promise on the usage data page.
func TestOnlyAllowedFields(t *testing.T) {
	f := &fake{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := client(t, srv.URL, map[string]string{"CI": "true"})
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
	if props["ci"] != true || props["run_seconds"] != float64(360) || props["score_band"] != "70-84" {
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
	if len(Fields(c.Payload(Event{Command: "version"}))) != 8 {
		t.Errorf("minimal event fields: %v", Fields(c.Payload(Event{Command: "version"})))
	}
}

func TestCIAndInternal(t *testing.T) {
	cases := []struct {
		env          map[string]string
		ci, internal bool
	}{
		{nil, false, false},
		{map[string]string{"GITHUB_ACTIONS": "true"}, true, false},
		{map[string]string{"TF_BUILD": "True"}, true, false},
		{map[string]string{"CI": "false"}, false, false},
		{map[string]string{"COUNTERMARK_INTERNAL": "1"}, false, true},
		{map[string]string{"COUNTERMARK_INTERNAL": "yes", "CI": "1"}, true, false},
	}
	for _, c := range cases {
		p := client(t, "http://127.0.0.1:1", c.env).Payload(Event{Command: "run"})["properties"].(map[string]any)
		if p["ci"] != c.ci || p["internal"] != c.internal {
			t.Errorf("%v: ci=%v internal=%v", c.env, p["ci"], p["internal"])
		}
	}
}
