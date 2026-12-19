// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package netx

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/url"
	"runtime"
	"strings"
	"syscall"
	"unicode"
)

// Kinds of Problem.
const (
	Refused    = "refused"     // nothing is listening at the address
	NoHost     = "no-host"     // the host name doesn't exist
	NoLookup   = "no-lookup"   // the host name couldn't be looked up
	Unreached  = "unreached"   // the address can't be reached
	TimedOut   = "timed-out"   // no answer in time
	ProxyDown  = "proxy"       // the proxy can't be reached
	NotTrusted = "not-trusted" // the certificate isn't trusted here
	BadCert    = "bad-cert"    // the certificate has expired, isn't valid, or is for another host
	PlainHTTP  = "plain-http"  // an https address answered over http
	Denied     = "denied"      // the server refused the request (401, 403)
	NotFound   = "not-found"   // nothing at that path (404)
	Failing    = "failing"     // the server failed (5xx)
	NotService = "not-service" // the address answers, but isn't the service
	WebPage    = "web-page"    // the answer is a web page, not JSON
	Unreadable = "unreadable"  // the answer can't be read
	NoCommand  = "no-command"  // the command to start doesn't exist
)

// Problem is a failed request said in plain words: what went wrong, and
// what to do about it. The raw error is kept for --debug, which prints
// errors with %+v.
type Problem struct {
	Kind string
	What string // "Nothing is listening at http://127.0.0.1:8000."
	Fix  string // "Start your agent, or check agent.url."
	Err  error
}

func (e *Problem) Error() string {
	if e.Fix == "" {
		return e.What
	}
	return e.What + " " + e.Fix
}

func (e *Problem) Unwrap() error { return e.Err }

// Format prints the raw error too with %+v.
func (e *Problem) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('+') && e.Err != nil {
		fmt.Fprintf(f, "%s (%+v)", e.Error(), e.Err)
		return
	}
	_, _ = io.WriteString(f, e.Error())
}

// Network reports whether the request never got an answer: the problem is
// the address, the network or a certificate, not what came back.
func (e *Problem) Network() bool {
	switch e.Kind {
	case Refused, NoHost, NoLookup, Unreached, TimedOut, ProxyDown, NotTrusted, BadCert, PlainHTTP:
		return true
	}
	return false
}

// Target is where a request went, for plain error messages.
type Target struct {
	// URL is the address asked. Empty takes it from the error.
	URL string
	// Setting is the config key that holds the address, like agent.url.
	// Empty means a fixed address, like api.fabric.microsoft.com: then
	// the fix is to check the network.
	Setting string
}

func (t Target) check() string {
	if t.Setting == "" {
		return "Check your network or proxy."
	}
	return "Check " + t.Setting + "."
}

func (t Target) checkAndNetwork() string {
	if t.Setting == "" {
		return "Check your network or proxy."
	}
	return "Check " + t.Setting + " and your network."
}

// Explain says in plain words why a request failed before it got an
// answer: nothing listening, a host that doesn't exist, a certificate this
// machine doesn't trust, and so on. It returns nil for any other error,
// for a dropped connection (see CutOffError), and for a cancelled request.
func Explain(err error, t Target) *Problem {
	if err == nil || errors.Is(err, context.Canceled) {
		return nil
	}
	var p *Problem
	if errors.As(err, &p) {
		return p
	}
	var ce *CutOffError
	if errors.As(err, &ce) {
		return nil
	}
	u := parse(t.URL, err)
	host, origin := u.Host, u.Scheme+"://"+u.Host
	if host == "" {
		host, origin = "the server", "the address"
	}
	name := u.Hostname()
	if name == "" {
		name = host
	}
	msg := err.Error()
	out := func(kind, what, fix string) *Problem { return &Problem{Kind: kind, What: what, Fix: fix, Err: err} }

	var ua x509.UnknownAuthorityError
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	var op *net.OpError
	var dns *net.DNSError
	switch {
	case errors.As(err, &ua), strings.Contains(msg, "certificate signed by unknown authority"):
		return out(NotTrusted, "This machine doesn't trust the certificate from "+name+".", trustFix())
	case errors.As(err, &he):
		return out(BadCert, "The certificate from "+name+" is for a different name.", t.check())
	case errors.As(err, &ci) && ci.Reason == x509.Expired:
		return out(BadCert, "The certificate from "+name+" has expired, or this machine's clock is wrong.", "Check the date and time on this machine.")
	case errors.As(err, &ci):
		return out(BadCert, "The certificate from "+name+" isn't valid.", t.check())
	case strings.Contains(msg, "server gave HTTP response to HTTPS client"):
		return out(PlainHTTP, host+" answers over http, not https.", t.check())
	case errors.As(err, &op) && op.Op == "proxyconnect":
		proxy := "the proxy"
		if op.Addr != nil {
			proxy += " at " + op.Addr.String()
		}
		return out(ProxyDown, "Can't reach "+proxy+".", "Check HTTPS_PROXY and HTTP_PROXY, or ask IT for the proxy address.")
	case errors.As(err, &dns) && dns.IsNotFound, strings.Contains(msg, "no such host"):
		if dns != nil && dns.Name != "" {
			name = dns.Name
		}
		if t.Setting == "" {
			return out(NoHost, "Can't reach "+name+".", t.check())
		}
		return out(NoHost, "The host "+name+" doesn't exist.", t.check())
	case dns != nil:
		return out(NoLookup, "Can't look up "+name+".", "Check your network or proxy.")
	case refused(err, msg):
		if t.Setting == "" {
			return out(Refused, "Can't reach "+host+".", t.check())
		}
		return out(Refused, "Nothing is listening at "+origin+".", t.checkAndNetwork())
	case timedOut(err):
		if t.Setting == "" {
			return out(TimedOut, "Can't reach "+host+": it didn't answer in time.", t.check())
		}
		return out(TimedOut, host+" didn't answer in time.", t.checkAndNetwork())
	case op != nil && op.Op == "dial":
		return out(Unreached, "Can't reach "+host+".", t.checkAndNetwork())
	}
	return nil
}

// Plainly is Explain, returning err as it is when Explain has nothing to say.
func Plainly(err error, t Target) error {
	if p := Explain(err, t); p != nil {
		return p
	}
	return err
}

func trustFix() string { return trustFixFor(runtime.GOOS) }

// trustFixFor says how to trust a proxy's root certificate on one operating
// system. Go reads SSL_CERT_FILE only on Linux and the other Unix systems;
// Windows and macOS use the system's own certificate store.
func trustFixFor(goos string) string {
	switch goos {
	case "windows":
		return trustAsk + "import it into Trusted Root Certification Authorities."
	case "darwin":
		return trustAsk + "add it to the System keychain and trust it."
	}
	return trustAsk + "set SSL_CERT_FILE to that certificate file."
}

const trustAsk = "On a company network a proxy may be checking traffic: ask IT for its root certificate, then "

// parse finds the address asked: raw if it parses, or else the URL in the
// error.
func parse(raw string, err error) *url.URL {
	if u, e := url.Parse(raw); e == nil && u.Host != "" {
		return u
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if u, e := url.Parse(ue.URL); e == nil && u.Host != "" {
			return u
		}
	}
	return &url.URL{}
}

func refused(err error, msg string) bool {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	// WSAECONNREFUSED on Windows: "No connection could be made because the
	// target machine actively refused it."
	var errno syscall.Errno
	if runtime.GOOS == "windows" && errors.As(err, &errno) && errno == 10061 {
		return true
	}
	return strings.Contains(msg, "connection refused") || strings.Contains(msg, "actively refused")
}

func timedOut(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// LooksHTML reports whether an answer is a web page: its content type says
// so, or its body starts with <.
func LooksHTML(contentType string, body []byte) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	if mt == "text/html" || mt == "application/xhtml+xml" {
		return true
	}
	s := strings.TrimLeftFunc(string(body[:min(len(body), 512)]), unicode.IsSpace)
	return strings.HasPrefix(s, "<")
}

// IsPage reports whether a body is surely a whole web page: it starts with
// <!DOCTYPE html> or <html.
func IsPage(body []byte) bool {
	s := strings.ToLower(strings.TrimLeftFunc(string(body[:min(len(body), 512)]), unicode.IsSpace))
	return strings.HasPrefix(s, "<!doctype html") || strings.HasPrefix(s, "<html")
}

// Start is the start of a body on one line, for an error message.
func Start(body []byte) string {
	s := strings.Join(strings.Fields(string(body[:min(len(body), 400)])), " ")
	if len(s) > 60 {
		s = s[:60] + "..."
	}
	return s
}

// UnreadableAnswer is an answer that couldn't be read, naming who sent it, with
// how it starts and the fix.
func UnreadableAnswer(to string, body []byte, err error, fix string) *Problem {
	what := possessive(to) + " answer couldn't be read"
	if len(strings.TrimSpace(string(body))) == 0 {
		what = possessive(to) + " answer was empty"
	} else {
		what += " (it starts: " + Start(body) + ")"
	}
	return &Problem{Kind: Unreadable, What: what + ".", Fix: fix, Err: err}
}

// WebPageAnswer is a web page where JSON was expected.
func WebPageAnswer(to string, body []byte, fix string) *Problem {
	return &Problem{Kind: WebPage, What: capital(to) + " answered with a web page, not JSON.", Fix: fix,
		Err: fmt.Errorf("the answer starts: %s", Start(body))}
}

func possessive(to string) string {
	to = capital(to)
	if strings.HasSuffix(to, "s") {
		return to + "'"
	}
	return to + "'s"
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
