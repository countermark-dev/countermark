// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package netx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// freeAddr is a local address nothing listens at.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func get(t *testing.T, c *http.Client, u string) error {
	t.Helper()
	if c == nil {
		c = &http.Client{}
	}
	res, err := c.Get(u)
	if err == nil {
		_ = res.Body.Close()
		t.Fatalf("%s answered %s", u, res.Status)
	}
	return err
}

func TestExplain(t *testing.T) {
	addr := freeAddr(t)
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	tlsSrv := httptest.NewUnstartedServer(http.NotFoundHandler())
	tlsSrv.Config.ErrorLog = log.New(io.Discard, "", 0)
	tlsSrv.StartTLS()
	defer tlsSrv.Close()
	plainHost := strings.TrimPrefix(plain.URL, "http://")

	cases := []struct {
		name       string
		url        string
		t          Target
		kind, what string
		fix        string
	}{
		{"refused", "http://" + addr + "/ask", Target{Setting: "agent.url"},
			Refused, "Nothing is listening at http://" + addr + ".", "Check agent.url and your network."},
		{"refused, fixed address", "http://" + addr + "/v1", Target{},
			Refused, "Can't reach " + addr + ".", "Check your network or proxy."},
		// A real lookup would need a network, so the error is made here.
		{"no such host", "http://no-such-host.invalid/ask", Target{Setting: "agent.url"},
			NoHost, "The host no-such-host.invalid doesn't exist.", "Check agent.url."},
		{"https to an http server", "https://" + plainHost + "/ask", Target{Setting: "agent.url"},
			PlainHTTP, plainHost + " answers over http, not https.", "Check agent.url."},
		{"untrusted certificate", tlsSrv.URL, Target{Setting: "agent.endpoint"},
			NotTrusted, "This machine doesn't trust the certificate from 127.0.0.1.", "ask IT for its root certificate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var err error
			if strings.Contains(c.url, ".invalid") {
				err = &url.Error{Op: "Get", URL: c.url, Err: &net.OpError{Op: "dial", Net: "tcp",
					Err: &net.DNSError{Err: "no such host", Name: "no-such-host.invalid", IsNotFound: true}}}
			} else {
				err = get(t, nil, c.url)
			}
			c.t.URL = c.url
			p := Explain(err, c.t)
			if p == nil {
				t.Fatalf("no problem for %v", err)
			}
			if p.Kind != c.kind || p.What != c.what || !strings.Contains(p.Fix, c.fix) {
				t.Fatalf("got %+v", p)
			}
			if !p.Network() {
				t.Error("not a network problem")
			}
			if !errors.Is(p, err) {
				t.Error("the raw error is lost")
			}
			// The raw error shows only with %+v, as --debug prints it.
			if s := fmt.Sprintf("%v", p); s != p.What+" "+p.Fix {
				t.Errorf("%%v: %s", s)
			}
			if s := fmt.Sprintf("%+v", p); !strings.Contains(s, err.Error()) {
				t.Errorf("%%+v: %s", s)
			}
		})
	}
}

func TestExplainTakesTheHostFromTheError(t *testing.T) {
	addr := freeAddr(t)
	err := get(t, nil, "http://"+addr+"/token")
	p := Explain(err, Target{})
	if p == nil || p.What != "Can't reach "+addr+"." {
		t.Fatalf("got %+v", p)
	}
}

func TestExplainLeavesOthersAlone(t *testing.T) {
	for _, err := range []error{
		nil,
		errors.New("something else"),
		context.Canceled,
		fmt.Errorf("asking: %w", context.Canceled),
		&CutOffError{To: "Foundry", Err: io.EOF},
		io.ErrUnexpectedEOF,
	} {
		if p := Explain(err, Target{Setting: "agent.url"}); p != nil {
			t.Errorf("%v: got %+v", err, p)
		}
		if got := Plainly(err, Target{}); !errors.Is(got, err) {
			t.Errorf("Plainly(%v) = %v", err, got)
		}
	}
	p := &Problem{Kind: Refused, What: "x."}
	if Explain(fmt.Errorf("wrapped: %w", p), Target{}) != p {
		t.Error("a problem isn't kept")
	}
}

func TestExplainTimeout(t *testing.T) {
	err := fmt.Errorf("asking: %w", context.DeadlineExceeded)
	p := Explain(err, Target{URL: "http://localhost:8000/ask", Setting: "agent.url"})
	if p == nil || p.Kind != TimedOut || p.What != "localhost:8000 didn't answer in time." {
		t.Fatalf("got %+v", p)
	}
	if !errors.Is(p, context.DeadlineExceeded) {
		t.Error("a timeout is no longer one")
	}
}

func TestLooksHTML(t *testing.T) {
	cases := []struct {
		ct, body   string
		html, page bool
	}{
		{"text/html; charset=utf-8", "hello", true, false},
		{"", "  <!DOCTYPE html><html>", true, true},
		{"application/json", "<HTML><body>", true, true},
		{"application/json", `{"answer": "<b>"}`, false, false},
		{"text/plain", "<b>bold</b>", true, false},
		{"", "", false, false},
	}
	for _, c := range cases {
		if got := LooksHTML(c.ct, []byte(c.body)); got != c.html {
			t.Errorf("LooksHTML(%q, %q) = %v", c.ct, c.body, got)
		}
		if got := IsPage([]byte(c.body)); got != c.page {
			t.Errorf("IsPage(%q) = %v", c.body, got)
		}
	}
}

func TestAnswerProblems(t *testing.T) {
	page := []byte("<!DOCTYPE html>\n<html><head><title>Sign in to your account</title></head><body>lots more here</body></html>")
	p := UnreadableAnswer("Foundry", page, errors.New("invalid character '<'"), "Check agent.endpoint.")
	if p.Kind != Unreadable || p.What != "Foundry's answer couldn't be read (it starts: <!DOCTYPE html> <html><head><title>Sign in to your account</...)." ||
		p.Error() != p.What+" Check agent.endpoint." {
		t.Fatalf("got %q", p.Error())
	}
	if p := UnreadableAnswer("Databricks", nil, io.EOF, "x"); p.What != "Databricks' answer was empty." {
		t.Fatalf("got %q", p.What)
	}
	if p := WebPageAnswer("the agent", page, "It may need a token."); p.Kind != WebPage || p.What != "The agent answered with a web page, not JSON." || p.Network() {
		t.Fatalf("got %+v", p)
	}
}

func TestTrustFixDependsOnTheOS(t *testing.T) {
	for goos, want := range map[string]string{
		"linux":   "set SSL_CERT_FILE to that certificate file.",
		"freebsd": "set SSL_CERT_FILE to that certificate file.",
		"windows": "import it into Trusted Root Certification Authorities.",
		"darwin":  "add it to the System keychain and trust it.",
	} {
		got := trustFixFor(goos)
		if !strings.Contains(got, "ask IT for its root certificate") || !strings.HasSuffix(got, want) {
			t.Errorf("%s: %q", goos, got)
		}
		if goos != "linux" && goos != "freebsd" && strings.Contains(got, "SSL_CERT_FILE") {
			t.Errorf("%s names SSL_CERT_FILE, which Go doesn't read there: %q", goos, got)
		}
	}
}
