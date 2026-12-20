// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// browser is a fake person at a browser: it opens the sign-in page and
// Entra sends the code back to the redirect address.
type browser struct {
	t      *testing.T
	mu     sync.Mutex
	opened []string
	finish bool
}

func (b *browser) open(u string) error {
	b.mu.Lock()
	b.opened = append(b.opened, u)
	b.mu.Unlock()
	if !b.finish {
		return nil
	}
	q, err := url.Parse(u)
	if err != nil {
		return err
	}
	v := q.Query()
	form := url.Values{"code": {"code-1"}, "state": {v.Get("state")}}
	go func() {
		resp, err := http.PostForm(v.Get("redirect_uri"), form)
		if err != nil {
			b.t.Errorf("redirect: %v", err)
			return
		}
		_ = resp.Body.Close()
	}()
	return nil
}

type prompts struct {
	mu sync.Mutex
	l  []string
}

func (p *prompts) add(m string) { p.mu.Lock(); p.l = append(p.l, m); p.mu.Unlock() }
func (p *prompts) all() string  { p.mu.Lock(); defer p.mu.Unlock(); return strings.Join(p.l, "\n") }

func userOpts(f *fakeEntra, b *browser, p *prompts) Options {
	return Options{Method: "user", TenantID: "tid1", Authority: f.srv.URL, HTTP: f.srv.Client(), Keyring: &memRing{},
		Prompt: p.add, OpenBrowser: b.open, NoBrowser: func() string { return "" }}
}

// TestBrowserSignIn: the default is the auth code flow with PKCE and a
// localhost redirect. No device code is asked for.
func TestBrowserSignIn(t *testing.T) {
	f := newFakeEntra(t)
	b := &browser{t: t, finish: true}
	p := &prompts{}
	c, err := New(userOpts(f, b, p))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := c.Token(context.Background(), ScopeFabric)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "at-https://api.fabric") || f.deviceN.Load() != 0 {
		t.Fatalf("token %q, device codes %d", tok, f.deviceN.Load())
	}
	if len(b.opened) != 1 {
		t.Fatalf("opened %d pages", len(b.opened))
	}
	q, _ := url.Parse(b.opened[0])
	v := q.Query()
	if v.Get("code_challenge_method") != "S256" || v.Get("code_challenge") == "" || v.Get("response_type") != "code" || v.Get("response_mode") != "form_post" {
		t.Fatalf("not PKCE: %s", b.opened[0])
	}
	if r := v.Get("redirect_uri"); !strings.HasPrefix(r, "http://localhost:") {
		t.Fatalf("redirect %q", r)
	}
	if ver, _ := f.verifier.Load().(string); ver == "" {
		t.Fatal("no code verifier sent with the code")
	}
	got := p.all()
	if !strings.Contains(got, "Finish within 10 minutes") || !strings.Contains(got, b.opened[0]) {
		t.Fatalf("prompt %q", got)
	}
}

// TestDeviceCodeWhenNoBrowser: in SSH, CI or a container, the device code
// is used, with one line saying why.
func TestDeviceCodeWhenNoBrowser(t *testing.T) {
	f := newFakeEntra(t)
	b := &browser{t: t}
	p := &prompts{}
	o := userOpts(f, b, p)
	o.NoBrowser = func() string { return "this is an SSH session" }
	c, _ := New(o)
	if _, err := c.Token(context.Background(), ScopeFabric); err != nil {
		t.Fatal(err)
	}
	got := p.all()
	if len(b.opened) != 0 || f.deviceN.Load() != 1 {
		t.Fatalf("opened %d, device codes %d", len(b.opened), f.deviceN.Load())
	}
	want := "Signing in with a device code, because this is an SSH session.\nTo sign in, open https://microsoft.com/devicelogin and enter the code ABCD1234. Finish within 10 minutes."
	if got != want {
		t.Fatalf("prompts:\n%s\nwant:\n%s", got, want)
	}
}

// TestDeviceCodeFlag: --device-code skips the browser without a note.
func TestDeviceCodeFlag(t *testing.T) {
	f := newFakeEntra(t)
	b := &browser{t: t, finish: true}
	p := &prompts{}
	o := userOpts(f, b, p)
	o.DeviceCode = true
	c, _ := New(o)
	if _, err := c.Token(context.Background(), ScopeFabric); err != nil {
		t.Fatal(err)
	}
	if len(b.opened) != 0 || f.deviceN.Load() != 1 || strings.Contains(p.all(), "because") {
		t.Fatalf("opened %d, device codes %d, prompts %q", len(b.opened), f.deviceN.Load(), p.all())
	}
}

// TestBrowserThatWontOpen falls back to a device code and says why.
func TestBrowserThatWontOpen(t *testing.T) {
	f := newFakeEntra(t)
	p := &prompts{}
	o := userOpts(f, &browser{t: t}, p)
	o.OpenBrowser = func(string) error { return errors.New("exec: \"xdg-open\": executable file not found in $PATH") }
	c, _ := New(o)
	if _, err := c.Token(context.Background(), ScopeFabric); err != nil {
		t.Fatal(err)
	}
	got := p.all()
	if !strings.HasPrefix(got, "Couldn't start the browser sign-in (exec: \"xdg-open\": executable file not found in $PATH), so signing in with a device code instead.\nTo sign in, open") {
		t.Fatalf("prompts %q", got)
	}
}

// TestSignInTimeouts: both paths say how long there was, in plain words.
func TestSignInTimeouts(t *testing.T) {
	for _, device := range []bool{false, true} {
		f := newFakeEntra(t)
		f.pending.Store(true)
		p := &prompts{}
		o := userOpts(f, &browser{t: t}, p)
		o.DeviceCode = device
		o.SignInTimeout = time.Second
		c, _ := New(o)
		_, err := c.Token(context.Background(), ScopeFabric)
		want := "Sign-in timed out after 1 second. Run the command again and finish signing in within 1 second."
		if err == nil || err.Error() != want {
			t.Fatalf("device %v: got %v", device, err)
		}
		if !strings.Contains(p.all(), "Finish within 1 second.") {
			t.Fatalf("device %v: time limit not shown up front: %q", device, p.all())
		}
	}
}

// TestTimeoutOnSharedEndpoint: a personal account sees Microsoft's refusal
// in the browser, not in the terminal, so the timeout says what to do.
func TestTimeoutOnSharedEndpoint(t *testing.T) {
	f := newFakeEntraIn(t, SharedTenant)
	f.pending.Store(true)
	p := &prompts{}
	o := userOpts(f, &browser{t: t}, p)
	o.TenantID, o.DeviceCode, o.SignInTimeout = "", true, time.Second
	c, _ := New(o)
	_, err := c.Token(context.Background(), ScopeFoundry)
	var te *TimeoutError
	if !errors.As(err, &te) || !te.Shared || !strings.Contains(err.Error(), TenantFix) {
		t.Fatalf("got %v", err)
	}
}

// TestCancelIsNotATimeout: Ctrl+C during sign-in isn't reported as a timeout.
func TestCancelSignInIsNotATimeout(t *testing.T) {
	f := newFakeEntra(t)
	o := userOpts(f, &browser{t: t}, &prompts{})
	c, _ := New(o)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	_, err := c.Token(ctx, ScopeFabric)
	var te *TimeoutError
	if err == nil || errors.As(err, &te) {
		t.Fatalf("got %v", err)
	}
}

func TestNoBrowser(t *testing.T) {
	none := func(string) bool { return false }
	for _, c := range []struct {
		env  map[string]string
		os   string
		want string
	}{
		{map[string]string{}, "windows", ""},
		{map[string]string{}, "darwin", ""},
		{map[string]string{"DISPLAY": ":0"}, "linux", ""},
		{map[string]string{"WSL_DISTRO_NAME": "Ubuntu"}, "linux", ""},
		{map[string]string{}, "linux", "there is no display"},
		{map[string]string{"GITHUB_ACTIONS": "true"}, "windows", "this looks like a CI job"},
		{map[string]string{"CI": "false"}, "windows", ""},
		{map[string]string{"SSH_CONNECTION": "1.2.3.4 22 5.6.7.8 22"}, "darwin", "this is an SSH session"},
		{map[string]string{"DISPLAY": ":0", "container": "podman"}, "linux", "this is a container"},
	} {
		got := noBrowser(func(k string) string { return c.env[k] }, none, c.os)
		if got != c.want {
			t.Errorf("%v on %s: got %q, want %q", c.env, c.os, got, c.want)
		}
	}
	if got := noBrowser(func(k string) string { return map[string]string{"DISPLAY": ":0"}[k] }, func(p string) bool { return p == "/.dockerenv" }, "linux"); got != "this is a container" {
		t.Errorf("docker: %q", got)
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{10 * time.Minute: "10 minutes", time.Minute: "1 minute", 30 * time.Second: "30 seconds", time.Second: "1 second"} {
		if got := Duration(d); got != want {
			t.Errorf("%v: %q", d, got)
		}
	}
}
