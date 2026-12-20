// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/custom"
	"github.com/countermark-dev/countermark/internal/httpagent"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/model"
)

// An agent you built, asked over HTTP:
//
//	agent:
//	  kind: http
//	  url: http://localhost:8000/ask
//	  headers: { Authorization: "Bearer ${AGENT_TOKEN}" }
//	  body: { question: "{{question}}" }
//	  answer: $.answer.text          # JSONPath
//	  query: $.debug.sql             # optional: helps label failures
//	  dialect: sql                   # what query: holds
//	  stream: auto                   # auto, join or last, for streamed replies
//	  method: POST
func init() {
	Register(config.KindHTTP, "HTTP agent", openHTTP)
}

// HTTPEnv lets tests swap the HTTP client, and the wait between retries of
// a dropped connection, for HTTP and MCP agents.
var HTTPEnv = struct {
	HTTP  *http.Client
	Sleep func(ctx context.Context, d time.Duration) error
}{}

// UserAgent is sent to agents you built. The CLI sets the version.
var UserAgent = "countermark"

// DoctorQuestion is what doctor asks an agent it can only check by asking.
const DoctorQuestion = "What data can you answer questions about?"

func httpAgent(cfg *config.Config) (*httpagent.Agent, error) {
	a := &httpagent.Agent{Name: cfg.Agent.Name, URL: cfg.Agent.String("url"), Method: strings.ToUpper(cfg.Agent.String("method")),
		Body: cfg.Agent.Settings["body"], Dialect: strings.ToLower(cfg.Agent.String("dialect")), UserAgent: UserAgent, Sleep: HTTPEnv.Sleep}
	if a.URL == "" {
		return nil, &config.Error{What: "agent.url is missing", Fix: "set it to the address your agent takes questions at, like http://localhost:8000/ask"}
	}
	if x, err := config.Expand(a.URL); err == nil {
		u, err := url.Parse(x)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, &config.Error{What: fmt.Sprintf("agent.url %q isn't an http or https address", httpagent.Where(x)), Fix: "write it like http://localhost:8000/ask"}
		}
	}
	switch a.Method {
	case "", http.MethodPost, http.MethodPut, http.MethodPatch:
		if !custom.HasPlaceholder(a.Body) {
			return nil, &config.Error{What: "agent.body doesn't put the question anywhere", Fix: `put {{question}} where the question goes, like body: { question: "{{question}}" }`}
		}
	case http.MethodGet:
		if !strings.Contains(a.URL, custom.Placeholder) {
			return nil, &config.Error{What: "agent.method is GET, and agent.url doesn't put the question anywhere", Fix: "put {{question}} in the URL, like http://localhost:8000/ask?q={{question}}"}
		}
	default:
		return nil, &config.Error{What: fmt.Sprintf("agent.method %s isn't supported", a.Method), Fix: "use POST (the default), PUT, PATCH or GET"}
	}
	if v, ok := cfg.Agent.Settings["headers"]; ok {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, &config.Error{What: "agent.headers isn't a map", Fix: `write it like headers: { Authorization: "Bearer ${AGENT_TOKEN}" }`}
		}
		a.Headers = m
	}
	var err error
	if a.Answer, err = pathSetting(cfg, "answer"); err != nil {
		return nil, err
	}
	if a.Query, err = pathSetting(cfg, "query"); err != nil {
		return nil, err
	}
	if a.Stream, err = streamSetting(cfg); err != nil {
		return nil, err
	}
	return a, nil
}

func pathSetting(cfg *config.Config, key string) (*custom.Path, error) {
	s := cfg.Agent.String(key)
	if s == "" {
		return nil, nil
	}
	p, err := custom.ParsePath(s)
	if err != nil {
		return nil, &config.Error{What: "agent." + key + ": " + err.Error(), Fix: "write a JSONPath like $.answer.text or $.choices[0].message.content"}
	}
	return p, nil
}

func streamSetting(cfg *config.Config) (string, error) {
	switch s := strings.ToLower(cfg.Agent.String("stream")); s {
	case "", custom.StreamAuto:
		return custom.StreamAuto, nil
	case custom.StreamJoin, custom.StreamLast:
		return s, nil
	default:
		return "", &config.Error{What: fmt.Sprintf("agent.stream is %q", s), Fix: "use auto, join (each event has a piece of the answer) or last (the last event has all of it)"}
	}
}

// agentHTTP is the HTTP client for agents you built.
func agentHTTP() *http.Client {
	if HTTPEnv.HTTP != nil {
		return HTTPEnv.HTTP
	}
	if DebugLog != nil {
		return httplog.Client(DebugLog, 10*time.Minute, DebugFull)
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func openHTTP(ctx context.Context, cfg *config.Config) (*Conn, error) {
	a, err := httpAgent(cfg)
	if err != nil {
		return nil, err
	}
	data, err := openData(ctx, cfg, "an HTTP agent")
	if err != nil {
		return nil, err
	}
	a.HTTP = agentHTTP()
	return withData(data, "HTTP agent",
		func(ctx context.Context, _ []model.Test) (model.AgentClient, error) { return a, nil },
		func(ctx context.Context) []Check { return []Check{askCheck(ctx, a, "Agent answers")} }), nil
}

// askCheck asks one question to see that the agent answers, and that the
// answer is where the config says.
func askCheck(ctx context.Context, a model.AgentClient, name string) Check {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	done := slow(ctx, AskingNote)
	r, err := a.Ask(ctx, DoctorQuestion)
	done()
	if err != nil {
		c := Check{Name: name, Detail: ErrText(err), Code: "unreachable"}
		var ae *custom.AuthError
		var ce *config.Error
		var he *custom.HTTPError
		switch {
		case errors.As(err, &ae):
			c.Code, c.Fix = "auth", "Check the headers in agent.headers, and that the environment variables they use are set."
		case errors.As(err, &ce):
			c.Code = "config"
		case problemCheck(&c, err):
		case errors.As(err, &he) && he.Status == http.StatusNotFound:
			c.Code, c.Fix = "config", "Check the path in agent.url."
		case errors.As(err, &he) && he.Status == http.StatusMethodNotAllowed:
			c.Code, c.Fix = "config", "Check agent.method, and the path in agent.url."
		case errors.As(err, &he) && he.Status >= 500:
			c.Fix = "Your agent failed. Check its logs."
		case strings.Contains(err.Error(), "has nothing at"), strings.Contains(err.Error(), "set answer:"):
			c.Code, c.Fix = "config", "Point agent.answer at the answer text in the reply shown."
		}
		return c
	}
	d := strings.Join(strings.Fields(r.Text), " ")
	if len(d) > 80 {
		d = d[:80] + "..."
	}
	return Check{Name: name, OK: true, Detail: fmt.Sprintf("asked %q, got %q", DoctorQuestion, d)}
}
