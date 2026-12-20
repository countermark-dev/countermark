// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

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
	"regexp"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/custom"
	"github.com/countermark-dev/countermark/internal/netx"
	"github.com/countermark-dev/countermark/internal/run"
)

// Routes to an agent.
const (
	RoutePrompt      = "prompt"      // project Responses API with an agent reference
	RouteHosted      = "hosted"      // the hosted agent's own Responses endpoint
	RouteInvocations = "invocations" // the hosted agent's invocations endpoint
	RouteApplication = "application" // a published agent application
)

// Target says which agent a question goes to, and how.
type Target struct {
	Route       string
	Agent       string
	Version     string // prompt agents only: pins the version
	Application string
}

// responsesPath is where Responses requests for the target go, with its
// query string.
func (t Target) responsesPath() (string, url.Values) {
	switch t.Route {
	case RouteHosted:
		return "/agents/" + url.PathEscape(t.Agent) + "/endpoint/protocols/openai/responses", url.Values{"api-version": {APIVersion}}
	case RouteApplication:
		return "/applications/" + url.PathEscape(t.Application) + "/protocols/openai/responses", url.Values{"api-version": {AppAPIVersion}}
	}
	return "/openai/v1/responses", nil
}

// Response is a Responses API response.
type Response struct {
	ID                string            `json:"id"`
	Status            string            `json:"status"` // completed, failed, in_progress, cancelled, queued, incomplete
	OutputText        string            `json:"output_text"`
	Store             *bool             `json:"store"`
	Output            []json.RawMessage `json:"output"`
	Error             *ResponseError    `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

// ResponseError is the error of a failed response.
type ResponseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Item is one output item, read loosely: Foundry has many tool call types.
type Item struct {
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Role      string          `json:"role"`
	Status    string          `json:"status"`
	Arguments json.RawMessage `json:"arguments"`
	Output    json.RawMessage `json:"output"`
	Code      string          `json:"code"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	ServerLabel string `json:"server_label"`
}

// Items decodes the output items.
func (r *Response) Items() []Item {
	var out []Item
	for _, raw := range r.Output {
		var it Item
		if json.Unmarshal(raw, &it) == nil {
			out = append(out, it)
		}
	}
	return out
}

// Text is the answer as people would see it: output_text, or the text of
// the assistant's messages.
func (r *Response) Text() string {
	if strings.TrimSpace(r.OutputText) != "" {
		return r.OutputText
	}
	var parts []string
	for _, it := range r.Items() {
		if it.Type != "message" && it.Type != "output_message" {
			continue
		}
		for _, c := range it.Content {
			if c.Type == "output_text" || c.Type == "text" {
				parts = append(parts, c.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// ToolCall is a tool the agent called on its way to the answer.
type ToolCall struct {
	Type  string // function_call, mcp_call, code_interpreter_call, fabric_dataagent_preview_call, ...
	Name  string
	Query string // a SQL, DAX or KQL query in its arguments or code, if any
	// Dialect is set when the call type says what the query is written in:
	// python for code interpreter, which runs the Python it shows.
	Dialect string
}

// ToolCalls lists the tool calls, with any query they carry.
func (r *Response) ToolCalls() []ToolCall {
	var out []ToolCall
	for _, it := range r.Items() {
		if !strings.HasSuffix(it.Type, "_call") {
			continue
		}
		tc := ToolCall{Type: it.Type, Name: firstNonEmpty(it.Name, it.ServerLabel)}
		switch {
		case it.Code != "":
			tc.Query = it.Code
			if it.Type == "code_interpreter_call" {
				tc.Dialect = "python"
			}
		default:
			tc.Query = findQuery(it.Arguments)
		}
		out = append(out, tc)
	}
	return out
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// queryKeys are argument names that hold a query.
var queryKeys = []string{"sql", "query", "dax", "kql", "sql_query", "statement"}

// findQuery looks for a query in tool arguments: a JSON object (or a JSON
// string holding one) with a key like sql or query.
func findQuery(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	if s, ok := v.(string); ok {
		var inner any
		if json.Unmarshal([]byte(s), &inner) != nil {
			return ""
		}
		v = inner
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, k := range queryKeys {
		if s, ok := m[k].(string); ok && looksLikeQuery(s) {
			return s
		}
	}
	return ""
}

var queryStart = regexp.MustCompile(`(?is)^\s*(select|with|evaluate|define)\b`)

func looksLikeQuery(s string) bool { return queryStart.MatchString(s) || strings.Contains(s, "|") }

// Dialect guesses what a query is written in.
func Dialect(q string) string {
	t := strings.ToUpper(strings.TrimSpace(q))
	switch {
	case strings.HasPrefix(t, "EVALUATE"), strings.HasPrefix(t, "DEFINE"):
		return "dax"
	case strings.HasPrefix(t, "SELECT"), strings.HasPrefix(t, "WITH"):
		return "sql"
	case strings.Contains(q, "|"):
		return "kql"
	}
	return ""
}

// Ask sends one question through the Responses API and waits for the
// answer. Nothing carries over between questions: no conversation and no
// previous response is sent. Each request says store: false, so Foundry
// doesn't keep the answer in the project. If Foundry turns that down, the
// question is sent once more without it, and KeepsAnswers reports it.
func (c *Client) Ask(ctx context.Context, t Target, question string) (*Response, error) {
	body := map[string]any{"input": question}
	if t.Route == RoutePrompt {
		ref := map[string]any{"type": "agent_reference", "name": t.Agent}
		if t.Version != "" {
			ref["version"] = t.Version
		}
		body["agent_reference"] = ref
	}
	path, q := t.responsesPath()
	post := func() (*Response, error) {
		if c.kept.Load() {
			delete(body, "store")
		} else {
			body["store"] = false
		}
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		// With store: false and read-only tools, asking twice changes
		// nothing in the project.
		res, err := c.request(ctx, http.MethodPost, path, q, b, "application/json", c.AsksRepeatable.Load() && !c.kept.Load())
		if err != nil {
			return nil, err
		}
		return readResponse(res)
	}
	r, err := post()
	if err != nil && storeRefused(err) && !c.kept.Load() {
		c.kept.Store(true)
		r, err = post()
	}
	if err != nil {
		return nil, err
	}
	if r.Store != nil && *r.Store {
		c.kept.Store(true)
	}
	// The answer may not be ready yet (a background or queued response).
	wait := time.Second
	for r.Status == "queued" || r.Status == "in_progress" {
		if r.ID == "" {
			return nil, fmt.Errorf("the response is %s and has no ID to check on", r.Status)
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
		if wait < 8*time.Second {
			wait *= 2
		}
		res, err := c.request(ctx, http.MethodGet, path+"/"+url.PathEscape(r.ID), q, nil, "", true)
		if err != nil {
			return nil, err
		}
		if r, err = readResponse(res); err != nil {
			return nil, err
		}
	}
	switch r.Status {
	case "failed":
		e := &APIError{Status: http.StatusOK, Message: "the response failed"}
		if r.Error != nil {
			e.Code, e.Message = r.Error.Code, r.Error.Message
		}
		if e.Code == "rate_limit_exceeded" || e.Code == "server_error" {
			return nil, &run.RetryableError{Err: e, Status: http.StatusTooManyRequests}
		}
		return nil, e
	case "cancelled":
		return nil, errors.New("the response was cancelled")
	case "incomplete":
		if strings.TrimSpace(r.Text()) == "" {
			reason := "unknown"
			if r.IncompleteDetails != nil && r.IncompleteDetails.Reason != "" {
				reason = r.IncompleteDetails.Reason
			}
			return nil, fmt.Errorf("the response is incomplete (%s) and has no text", reason)
		}
	}
	return r, nil
}

// storeRefused reports whether Foundry turned down the store setting: a
// 400 that names it.
func storeRefused(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest {
		return false
	}
	return ae.Param == "store" || storeWord.MatchString(ae.Message)
}

var storeWord = regexp.MustCompile(`(?i)\bstore\b`)

// readResponse reads a response as JSON, or as a stream of Responses
// events, which end with response.completed (or failed or incomplete).
func readResponse(res *http.Response) (*Response, error) {
	defer res.Body.Close()
	events, err := readEvents(res, true)
	if err != nil {
		return nil, err
	}
	if len(events) == 1 && events[0].Name == "" {
		if m, ok := events[0].Data.(map[string]any); ok {
			if _, isEvent := m["sequence_number"]; !isEvent {
				return decode(m)
			}
		}
	}
	var deltas strings.Builder
	var last *Response
	for _, e := range events {
		m, ok := e.Data.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		if typ == "" {
			typ = e.Name
		}
		switch typ {
		case "response.output_text.delta":
			if d, ok := m["delta"].(string); ok {
				deltas.WriteString(d)
			}
		case "response.completed", "response.failed", "response.incomplete", "response.created", "response.in_progress", "response.queued":
			if rm, ok := m["response"].(map[string]any); ok {
				r, err := decode(rm)
				if err == nil {
					last = r
				}
			}
		case "error":
			msg, _ := m["message"].(string)
			code, _ := m["code"].(string)
			return nil, &APIError{Status: http.StatusOK, Code: code, Message: msg}
		}
	}
	if last == nil {
		if deltas.Len() == 0 {
			return nil, errors.New("the answer had no response in it")
		}
		return &Response{Status: "completed", OutputText: deltas.String()}, nil
	}
	if last.Text() == "" && deltas.Len() > 0 {
		last.OutputText = deltas.String()
	}
	return last, nil
}

func decode(m map[string]any) (*Response, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var r Response
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Invoke sends a body to a hosted agent's invocations endpoint. With no
// session ID, Foundry starts a new session, so nothing carries over.
func (c *Client) Invoke(ctx context.Context, agent string, body []byte, contentType string) ([]custom.Event, error) {
	// A hosted agent is your own code, so a question is sent again only if
	// it never reached Foundry.
	res, err := c.request(ctx, http.MethodPost, "/agents/"+url.PathEscape(agent)+"/endpoint/protocols/invocations",
		url.Values{"api-version": {APIVersion}}, body, contentType, false)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return readEvents(res, false)
}

// readEvents reads an answer, which request has read in full already. A web
// page there is a portal or sign-in page, not Foundry's API. strict says the
// answer must be JSON; a hosted agent's own answer may be plain text, so
// then only a whole page counts.
func readEvents(res *http.Response, strict bool) ([]custom.Event, error) {
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, fmt.Errorf("couldn't read Foundry's answer: %w", err)
	}
	ct := res.Header.Get("Content-Type")
	if (strict && netx.LooksHTML(ct, b)) || netx.IsPage(b) {
		return nil, netx.WebPageAnswer("Foundry", b, EndpointFix)
	}
	events, err := custom.Read(bytes.NewReader(b), ct)
	if err != nil {
		var nj *custom.NotJSON
		if errors.As(err, &nj) {
			return nil, netx.UnreadableAnswer("Foundry", b, err, EndpointFix)
		}
		return nil, fmt.Errorf("couldn't read Foundry's answer: %w", err)
	}
	return events, nil
}
