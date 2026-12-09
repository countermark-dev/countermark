// Package httplog writes HTTP requests and answers for --debug, with secrets
// taken out: the Authorization and cookie headers, and JSON fields that hold
// tokens, secrets or passwords.
package httplog

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// MaxBody is how much of each body is written.
const MaxBody = 16 << 10

// Transport logs each round trip to W.
type Transport struct {
	W    io.Writer
	Base http.RoundTripper
	mu   sync.Mutex
}

// Client returns an HTTP client that logs to w.
func Client(w io.Writer, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &Transport{W: w}}
}

var secretField = regexp.MustCompile(`(?i)("(?:[a-z_]*token|[a-z_]*secret|password|client_assertion|refresh_token|access_token|id_token|device_code)"\s*:\s*)"(?:[^"\\]|\\.)*"`)

var secretForm = regexp.MustCompile(`(?i)((?:client_secret|password|refresh_token|access_token|client_assertion|device_code|code)=)[^&\s]*`)

// Redact removes secrets from a body.
func Redact(b string) string {
	b = secretField.ReplaceAllString(b, `$1"[redacted]"`)
	return secretForm.ReplaceAllString(b, `$1[redacted]`)
}

var hidden = map[string]bool{"Authorization": true, "Cookie": true, "Set-Cookie": true, "X-Api-Key": true, "Api-Key": true}

func (t *Transport) base() http.RoundTripper {
	if t.Base != nil {
		return t.Base
	}
	return http.DefaultTransport
}

// RoundTrip sends the request and logs both sides.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	var reqBody []byte
	if req.Body != nil {
		reqBody, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
	}
	start := time.Now()
	res, err := t.base().RoundTrip(req)
	var b strings.Builder
	fmt.Fprintf(&b, "--> %s %s\n", req.Method, req.URL.Redacted())
	writeHeaders(&b, req.Header)
	writeBody(&b, reqBody)
	if err != nil {
		fmt.Fprintf(&b, "<-- error after %s: %v\n", time.Since(start).Round(time.Millisecond), err)
		t.write(b.String())
		return nil, err
	}
	fmt.Fprintf(&b, "<-- %s in %s\n", res.Status, time.Since(start).Round(time.Millisecond))
	writeHeaders(&b, res.Header)
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		// Log events as they arrive, without holding the stream.
		t.write(b.String())
		res.Body = &streamLog{r: res.Body, t: t}
		return res, nil
	}
	body, rerr := io.ReadAll(res.Body)
	_ = res.Body.Close()
	res.Body = io.NopCloser(bytes.NewReader(body))
	if rerr != nil {
		return nil, rerr
	}
	writeBody(&b, body)
	t.write(b.String())
	return res, nil
}

func (t *Transport) write(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, _ = io.WriteString(t.W, s+"\n")
}

func writeHeaders(b *strings.Builder, h http.Header) {
	for k, v := range h {
		if hidden[http.CanonicalHeaderKey(k)] {
			fmt.Fprintf(b, "    %s: [redacted]\n", k)
			continue
		}
		fmt.Fprintf(b, "    %s: %s\n", k, strings.Join(v, ", "))
	}
}

func writeBody(b *strings.Builder, body []byte) {
	if len(body) == 0 {
		return
	}
	s := string(body)
	cut := ""
	if len(s) > MaxBody {
		s, cut = s[:MaxBody], fmt.Sprintf("\n    ... %d more bytes", len(body)-MaxBody)
	}
	fmt.Fprintf(b, "    %s%s\n", strings.ReplaceAll(Redact(s), "\n", "\n    "), cut)
}

type streamLog struct {
	r io.ReadCloser
	t *Transport
}

func (s *streamLog) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.t.write("<-- (stream) " + strings.TrimRight(Redact(string(p[:n])), "\n"))
	}
	return n, err
}

func (s *streamLog) Close() error { return s.r.Close() }
