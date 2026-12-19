// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package httplog writes HTTP requests and answers for --debug.
//
// By default the log is redacted: it keeps methods, URLs, status codes,
// timings and headers, and writes each body as its JSON shape, with every
// value replaced by its type and length. Query results, agent answers and
// questions never reach it. With Full set, bodies are written as they are,
// less secrets: the Authorization and cookie headers, and JSON fields that
// hold tokens, secrets or passwords are taken out either way.
package httplog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// MaxBody is how much of each body is written.
const MaxBody = 16 << 10

// Transport logs each round trip to W.
type Transport struct {
	W    io.Writer
	Base http.RoundTripper
	// Full writes bodies as they are, less secrets. Off, only their shape.
	Full bool
	mu   sync.Mutex
}

// Client returns an HTTP client that logs to w.
func Client(w io.Writer, timeout time.Duration, full bool) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &Transport{W: w, Full: full}}
}

var secretField = regexp.MustCompile(`(?i)("(?:[a-z_]*token|[a-z_]*secret|password|client_assertion|refresh_token|access_token|id_token|device_code)"\s*:\s*)"(?:[^"\\]|\\.)*"`)

// secretForm finds secrets in forms, query strings and connection strings.
// A value ends at &, ; or a quote, so the rest of a connection string stays.
var secretForm = regexp.MustCompile(`(?i)((?:client_secret|password|pwd|refresh_token|access_token|client_assertion|device_code|code|accountkey|sharedaccesskey|sig)=)[^&;\s"]*`)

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
	fmt.Fprintf(&b, "--> %s %s\n", req.Method, t.url(req.URL))
	writeHeaders(&b, req.Header)
	t.writeBody(&b, reqBody)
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
	t.writeBody(&b, body)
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

func (t *Transport) writeBody(b *strings.Builder, body []byte) {
	if len(body) == 0 {
		return
	}
	s := string(body)
	if !t.Full {
		s = Shape(body)
	}
	cut := ""
	if len(s) > MaxBody {
		s, cut = s[:MaxBody], fmt.Sprintf("\n    ... %d more bytes", len(s)-MaxBody)
	}
	if t.Full {
		s = Redact(s)
	}
	fmt.Fprintf(b, "    %s%s\n", strings.ReplaceAll(s, "\n", "\n    "), cut)
}

// safeParams are query parameters whose values are kept in a redacted log.
var safeParams = map[string]bool{"api-version": true, "type": true, "format": true, "$top": true, "top": true, "preview": true, "wait_timeout": true}

func (t *Transport) url(u *url.URL) string {
	if u.RawQuery == "" {
		return u.Redacted()
	}
	if t.Full {
		return Redact(u.Redacted())
	}
	c := *u
	q := c.Query()
	for k, vs := range q {
		if safeParams[strings.ToLower(k)] {
			continue
		}
		for i, v := range vs {
			vs[i] = fmt.Sprintf("<%d chars>", utf8.RuneCountInString(v))
		}
	}
	c.RawQuery = q.Encode()
	return c.Redacted()
}

// keep are JSON fields whose text values say what happened without saying
// anything about the data: error codes, protocol names, request IDs.
var keep = map[string]bool{"errorCode": true, "code": true, "status": true, "state": true, "jsonrpc": true, "method": true,
	"protocolVersion": true, "payloadType": true, "requestId": true, "object": true, "finish_reason": true, "role": true}

// Shape returns a body with its values replaced by their type and length:
// JSON keeps its keys and structure, a form keeps its keys, and anything
// else becomes its size.
func Shape(body []byte) string {
	var v any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&v); err == nil && !d.More() {
		var out bytes.Buffer
		e := json.NewEncoder(&out)
		e.SetEscapeHTML(false)
		_ = e.Encode(shape("", v))
		return strings.TrimSpace(out.String())
	}
	if f, err := url.ParseQuery(string(body)); err == nil && strings.Contains(string(body), "=") && !strings.ContainsAny(string(body), " \n{") {
		keys := make([]string, 0, len(f))
		for k := range f {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = fmt.Sprintf("%s=<%d chars>", k, utf8.RuneCountInString(f.Get(k)))
		}
		return strings.Join(parts, "&")
	}
	return fmt.Sprintf("<text, %d bytes>", len(body))
}

func shape(key string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = shape(k, x)
		}
		return out
	case []any:
		if len(t) == 0 {
			return t
		}
		out := []any{shape(key, t[0])}
		if len(t) > 1 {
			out = append(out, fmt.Sprintf("<%d more>", len(t)-1))
		}
		return out
	case string:
		if keep[key] && len(t) <= 64 {
			return t
		}
		return fmt.Sprintf("<string, %d chars>", utf8.RuneCountInString(t))
	case json.Number:
		return "<number>"
	case bool:
		return "<bool>"
	}
	return v
}

type streamLog struct {
	r    io.ReadCloser
	t    *Transport
	line []byte
}

func (s *streamLog) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		if s.t.Full {
			s.t.write("<-- (stream) " + strings.TrimRight(Redact(string(p[:n])), "\n"))
		} else {
			s.lines(p[:n])
		}
	}
	if err != nil && !s.t.Full && len(s.line) > 0 {
		s.event(s.line)
		s.line = nil
	}
	return n, err
}

// lines writes the shape of each complete event line.
func (s *streamLog) lines(p []byte) {
	s.line = append(s.line, p...)
	for {
		i := bytes.IndexByte(s.line, '\n')
		if i < 0 {
			return
		}
		s.event(bytes.TrimRight(s.line[:i], "\r"))
		s.line = s.line[i+1:]
	}
}

func (s *streamLog) event(l []byte) {
	field, value, _ := strings.Cut(string(l), ":")
	switch field {
	case "":
		return
	case "data":
		value = Shape([]byte(strings.TrimSpace(value)))
	case "event", "retry":
	default:
		value = fmt.Sprintf("<%d chars>", utf8.RuneCountInString(value))
	}
	s.t.write("<-- (stream) " + field + ": " + strings.TrimSpace(value))
}

func (s *streamLog) Close() error { return s.r.Close() }
