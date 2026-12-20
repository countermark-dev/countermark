// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package httpagent asks an agent you built over plain HTTP: it sends the
// question in a body template, and finds the answer (and, if you say where,
// the query the agent ran) in the reply with JSONPath. JSON, NDJSON,
// server-sent events and plain text replies are read to the end.
package httpagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/custom"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/netx"
)

// Agent is one HTTP agent.
type Agent struct {
	Name    string
	URL     string // may hold ${ENV}, and {{question}} for GET
	Method  string
	Headers map[string]any // values may hold ${ENV}
	Body    any            // a YAML map or list, or a string
	Answer  *custom.Path   // nil for a plain text reply
	Query   *custom.Path
	Dialect string
	Stream  string
	HTTP    *http.Client
	// UserAgent is sent unless Headers has one.
	UserAgent string
	// Sleep waits between retries. Nil means a real wait; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

func (a *Agent) wait(ctx context.Context, d time.Duration) error {
	if a.Sleep != nil {
		return a.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Describe says what the agent is. The URL is shown without its query
// string, which may hold a key.
func (a *Agent) Describe(ctx context.Context) (*model.AgentInfo, error) {
	name := a.Name
	if name == "" {
		name = "HTTP agent"
	}
	return &model.AgentInfo{Kind: config.KindHTTP, Name: name, Platform: "HTTP agent", Location: Where(a.URL)}, nil
}

// Where is a URL without its query string and user info.
func Where(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.RawQuery, u.User, u.Fragment = "", nil, ""
	return u.String()
}

// Ask sends one question. Each question is a request of its own.
//
// The agent is your own code, and a question may do anything there, so a
// request whose connection drops after it was sent isn't sent again. Only
// one that never reached the agent (a failed dial or TLS handshake) is.
func (a *Agent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	hc := a.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	var res *http.Response
	for attempt := 0; ; attempt++ {
		req, err := a.Request(ctx, question)
		if err != nil {
			return nil, err
		}
		res, err = hc.Do(req)
		if err == nil {
			break
		}
		if attempt >= netx.Retries || !netx.Retry(ctx, err, false) {
			if netx.CutOff(err) {
				return nil, netx.Plain("the agent", err)
			}
			if p := netx.Explain(err, netx.Target{URL: req.URL.String(), Setting: "agent.url"}); p != nil {
				if p.Kind == netx.Refused {
					p.Fix = "Start your agent, or check agent.url."
				}
				return nil, p
			}
			return nil, fmt.Errorf("the agent didn't answer: %w", err)
		}
		if err := a.wait(ctx, netx.Backoff(attempt)); err != nil {
			return nil, err
		}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, custom.StatusError(res, "the agent")
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, custom.MaxReply))
	if err != nil {
		if netx.CutOff(err) {
			return nil, netx.Plain("the agent", err)
		}
		return nil, fmt.Errorf("couldn't read the agent's reply: %w", err)
	}
	ct := res.Header.Get("Content-Type")
	// A web page where JSON was expected is often a sign-in page, or a
	// proxy. With no answer: set, a plain text reply is the answer, so only
	// a whole page counts.
	if (a.Answer != nil && netx.LooksHTML(ct, body)) || netx.IsPage(body) {
		return nil, netx.WebPageAnswer("the agent", body, "It may need a token in agent.headers, or agent.url may point at a website.")
	}
	events, err := custom.Read(bytes.NewReader(body), ct)
	if err != nil {
		var nj *custom.NotJSON
		if errors.As(err, &nj) {
			return nil, &netx.Problem{Kind: netx.Unreadable, What: "The agent's reply isn't valid JSON (it starts: " + netx.Start(body) + ").",
				Fix: "Check your agent returns a complete JSON body.", Err: err}
		}
		return nil, fmt.Errorf("couldn't read the agent's reply: %w", err)
	}
	r, err := custom.Reply(events, a.Answer, a.Query, a.Stream, a.Dialect)
	if err != nil {
		return nil, fmt.Errorf("%w. The reply starts: %s", err, custom.Snippet(events))
	}
	return r, nil
}

// Request builds the HTTP request for a question.
func (a *Agent) Request(ctx context.Context, question string) (*http.Request, error) {
	raw, err := config.Expand(a.URL)
	if err != nil {
		return nil, fmt.Errorf("agent.url: %w", err)
	}
	raw = strings.ReplaceAll(raw, custom.Placeholder, url.QueryEscape(question))
	method := strings.ToUpper(a.Method)
	if method == "" {
		method = http.MethodPost
	}
	var body []byte
	ct := ""
	if method != http.MethodGet && method != http.MethodHead {
		if body, ct, err = custom.Body(a.Body, question); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, raw, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("agent.url: %w", err)
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req.Header.Set("Accept", "application/json, text/event-stream, application/x-ndjson, text/plain;q=0.5")
	if a.UserAgent != "" {
		req.Header.Set("User-Agent", a.UserAgent)
	}
	h, err := custom.Headers(a.Headers)
	if err != nil {
		return nil, err
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}
	return req, nil
}
