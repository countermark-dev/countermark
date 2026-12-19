// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package foundry asks Microsoft Foundry agents questions, through the
// Responses API on a project endpoint, a hosted agent's own endpoint, or a
// published agent application.
//
// From the Foundry docs on learn.microsoft.com (read 2026-12-10):
//
//   - Project endpoint: https://<resource>.services.ai.azure.com/api/projects/<project>.
//   - Prompt agents: POST {endpoint}/openai/v1/responses with
//     agent_reference {type: agent_reference, name, version}. No api-version.
//   - Hosted agents: {endpoint}/agents/{name}/endpoint/protocols/openai/responses
//     (Responses), or .../protocols/invocations (any JSON in and out),
//     both with api-version=v1 (a live hosted agent returns 400 without it).
//   - Agent applications: {endpoint}/applications/{app}/protocols/openai/responses
//     with api-version=2025-11-15-preview. Stateless: only POST /responses.
//   - Agents, versions and deployments: GET {endpoint}/agents/{name},
//     /agents/{name}/versions/{version}, /deployments/{name}. The REST
//     reference says the API version is v1.
//   - Sign-in: Microsoft Entra ID, scope https://ai.azure.com/.default. API keys
//     aren't supported for agent applications.
//   - Errors: {"error": {"code", "message"}}. 429 codes include
//     rate_limit_exceeded; the docs say to back off with jitter.
package foundry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/countermark-dev/countermark/internal/custom"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/run"

	"github.com/countermark-dev/countermark/internal/netx"
)

// API versions, from the docs read 2026-12-10.
const (
	// APIVersion is for agents, versions, deployments and invocations.
	APIVersion = "v1"
	// AppAPIVersion is what the agent application docs call with.
	AppAPIVersion = "2025-11-15-preview"
)

// Client talks to one Foundry project.
type Client struct {
	Endpoint  string // https://<resource>.services.ai.azure.com/api/projects/<project>
	Tokens    entra.Tokens
	HTTP      *http.Client
	UserAgent string
	// Sleep waits between polls and retries. Nil uses a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// AsksRepeatable says a question can be sent twice without changing
	// anything: a prompt agent whose tools only read (RepeatableTools).
	// Then a question whose connection drops is sent again, as long as
	// Foundry isn't keeping answers. Reads are always retried.
	AsksRepeatable atomic.Bool

	// kept is set once Foundry turns down store: false, or says it stored
	// an answer anyway.
	kept atomic.Bool
}

// KeepsAnswers reports whether Foundry kept any test answer in the
// project: it turned down store: false, or stored the answer anyway.
func (c *Client) KeepsAnswers() bool { return c.kept.Load() }

// NormalizeEndpoint trims a project endpoint and checks its shape.
func NormalizeEndpoint(s string) (string, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("%q isn't an https address", s)
	}
	if !strings.Contains(u.Path, "/api/projects/") {
		return "", fmt.Errorf("%q isn't a project endpoint: it should end in /api/projects/<project>", s)
	}
	return s, nil
}

// APIError is an error answer from Foundry.
type APIError struct {
	Status  int
	Code    string
	Message string
	Param   string
	Path    string
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("Foundry answered HTTP %d", e.Status)
	if e.Code != "" {
		msg += " (" + e.Code + ")"
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// IsStatus reports whether err is an API error with one of these statuses.
func IsStatus(err error, statuses ...int) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	for _, s := range statuses {
		if ae.Status == s {
			return true
		}
	}
	return false
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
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

// request sends one request, with a bearer token, and reads the whole
// answer. A dropped connection is retried when the request never reached
// Foundry, or when repeatable says sending it twice changes nothing (see
// netx). A non-2xx answer is an error: 429, 408 and 5xx are worth
// retrying, which the run does for questions.
func (c *Client) request(ctx context.Context, method, path string, query url.Values, body []byte, contentType string, repeatable bool) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		res, err := c.requestOnce(ctx, method, path, query, body, contentType)
		if err == nil || attempt >= netx.Retries || !netx.Retry(ctx, err, repeatable) {
			return res, netx.Plain("Foundry", err)
		}
		if err := c.sleep(ctx, netx.Backoff(attempt)); err != nil {
			return nil, err
		}
	}
}

// EndpointFix is the fix for an answer that isn't Foundry's.
const EndpointFix = "Check agent.endpoint is the project endpoint, not a portal page."

// explain says a request that got no answer in plain words, when it can:
// nothing listening, a host that doesn't exist, a certificate this machine
// doesn't trust. A dropped connection is left for netx.Plain.
func (c *Client) explain(err error) *netx.Problem {
	if p := netx.Explain(err, netx.Target{URL: c.Endpoint, Setting: "agent.endpoint"}); p != nil {
		switch p.Kind {
		case netx.Refused, netx.Unreached, netx.TimedOut:
			if u, _ := url.Parse(c.Endpoint); u != nil && u.Host != "" {
				p.What = "Can't reach " + u.Host + "."
			}
		}
		return p
	}
	return nil
}

func (c *Client) requestOnce(ctx context.Context, method, path string, query url.Values, body []byte, contentType string) (*http.Response, error) {
	tok, err := c.Tokens.Token(ctx, entra.ScopeFoundry)
	if err != nil {
		return nil, err
	}
	u := c.Endpoint + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json, text/event-stream")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	res, err := c.http().Do(req)
	if err != nil {
		if netx.CutOff(err) {
			return nil, err
		}
		if p := c.explain(err); p != nil {
			return nil, p
		}
		if netx.NotSent(err) {
			return nil, err
		}
		return nil, fmt.Errorf("the Foundry project didn't answer: %w", err)
	}
	if res.StatusCode >= 200 && res.StatusCode <= 299 {
		// Read it all here, so a connection that drops mid-answer is
		// retried like one that drops before it.
		b, err := io.ReadAll(io.LimitReader(res.Body, custom.MaxReply))
		_ = res.Body.Close()
		if err != nil {
			return nil, err
		}
		res.Body = io.NopCloser(bytes.NewReader(b))
		return res, nil
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	ae := &APIError{Status: res.StatusCode, Path: path}
	var e struct {
		Error struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
			Param   any    `json:"param"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && (e.Error.Message != "" || e.Error.Code != nil) {
		if e.Error.Code != nil {
			ae.Code = fmt.Sprint(e.Error.Code)
		}
		ae.Message = e.Error.Message
		if e.Error.Param != nil {
			ae.Param = fmt.Sprint(e.Error.Param)
		}
	} else {
		ae.Message = strings.Join(strings.Fields(string(b)), " ")
		if len(ae.Message) > 300 {
			ae.Message = ae.Message[:300] + "..."
		}
	}
	if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusRequestTimeout || res.StatusCode >= 500 {
		return nil, &run.RetryableError{Err: ae, Status: res.StatusCode, RetryAfter: custom.RetryAfter(res.Header)}
	}
	return nil, ae
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	res, err := c.request(ctx, http.MethodGet, path, url.Values{"api-version": {APIVersion}}, nil, "", true)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, custom.MaxReply))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return netx.UnreadableAnswer("Foundry", b, err, EndpointFix)
	}
	return nil
}

// readOnlyTools are the tool types that can't change anything outside the
// agent: they search, ground or run code in Foundry's sandbox. Function,
// OpenAPI, MCP, Azure Functions and agent-to-agent tools call systems
// Countermark can't see into, so they aren't here.
var readOnlyTools = map[string]bool{
	"code_interpreter": true, "file_search": true,
	"fabric_dataagent_preview": true, "fabric_iq_preview": true,
	"azure_ai_search": true, "bing_grounding": true, "bing_custom_search_preview": true,
	"web_search": true, "web_search_preview": true, "sharepoint_grounding_preview": true,
}

// RepeatableTools reports whether every tool type only reads, so asking
// the agent the same question twice changes nothing. No tools counts.
func RepeatableTools(types []string) bool {
	for _, t := range types {
		if !readOnlyTools[t] {
			return false
		}
	}
	return true
}

// Agent is what GET /agents/{name} returns.
type Agent struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Versions struct {
		Latest Version `json:"latest"`
	} `json:"versions"`
}

// Version is one agent version.
type Version struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Version     string     `json:"version"`
	Description string     `json:"description"`
	Status      string     `json:"status"`
	Definition  Definition `json:"definition"`
}

// Definition is the part of a version that says what kind of agent it is.
type Definition struct {
	Kind  string           `json:"kind"` // prompt, hosted, workflow, external, voice
	Model string           `json:"model"`
	Tools []map[string]any `json:"tools"`
}

// ToolTypes lists the agent's tool types, like fabric_dataagent_preview or mcp.
func (d Definition) ToolTypes() []string {
	var out []string
	for _, t := range d.Tools {
		if s, ok := t["type"].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// GetAgent reads an agent and its latest version.
func (c *Client) GetAgent(ctx context.Context, name string) (*Agent, error) {
	var a Agent
	if err := c.getJSON(ctx, "/agents/"+url.PathEscape(name), &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// GetVersion reads one version of an agent.
func (c *Client) GetVersion(ctx context.Context, name, version string) (*Version, error) {
	var v Version
	if err := c.getJSON(ctx, "/agents/"+url.PathEscape(name)+"/versions/"+url.PathEscape(version), &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// Deployment is a model deployment in the project.
type Deployment struct {
	Name           string `json:"name"`
	ModelName      string `json:"modelName"`
	ModelVersion   string `json:"modelVersion"`
	ModelPublisher string `json:"modelPublisher"`
	Sku            struct {
		Name     string `json:"name"`
		Capacity int    `json:"capacity"`
	} `json:"sku"`
}

// GetDeployment reads a model deployment.
func (c *Client) GetDeployment(ctx context.Context, name string) (*Deployment, error) {
	var d Deployment
	if err := c.getJSON(ctx, "/deployments/"+url.PathEscape(name), &d); err != nil {
		return nil, err
	}
	return &d, nil
}
