// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package foundrytest is a fake Microsoft Foundry project, built from the
// shapes in the Foundry REST reference (read 2026-12-10), for tests.
package foundrytest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/countermark-dev/countermark/internal/netx/netxtest"
)

// Names the fake knows.
const (
	Token       = "foundry-test-token"
	Project     = "/api/projects/sales"
	Agent       = "SalesAgent"
	HostedAgent = "SalesHosted"
	// WorkflowAgent is a workflow agent, a kind Foundry retired.
	WorkflowAgent = "SalesWorkflow"
	Application   = "sales-app"
	Deployment    = "gpt-main"
)

// Reply is what the fake agent says to a question.
type Reply struct {
	Text  string
	Tools []map[string]any // extra output items, like tool calls
	// Status is the final status; empty is completed.
	Status string
}

// Server is the fake.
type Server struct {
	*httptest.Server
	URL string // the project endpoint

	mu sync.Mutex
	// Asked has each question, in order, with the route it came by.
	Asked []Asked
	// Answer says what the agent says. Nil echoes the question.
	Answer func(q string) Reply
	// Throttle answers this many requests with 429 and Retry-After: 3 first.
	Throttle int
	// Background makes responses start queued, and finish on the first poll.
	Background bool
	// Stream answers Responses requests with server-sent events.
	Stream bool
	// Deny answers every agent request with 403.
	Deny bool
	// DenyRead answers GET /agents with 403, but still answers questions.
	DenyRead bool
	// RejectStore answers requests that set store with 400, as a route
	// that doesn't take it might.
	RejectStore bool
	// StoreRefused counts requests turned down for setting store.
	StoreRefused int
	// IgnoreStore stores answers even when asked not to, and says so.
	IgnoreStore bool
	// NoDeployment makes the model deployment missing.
	NoDeployment bool
	// Drops drops connections on purpose, with no answer.
	Drops netxtest.Plan
	// PromptTools are the prompt agent's tool types. Nil means a Fabric data
	// agent and code interpreter.
	PromptTools []string
	polls       map[string]Reply
}

// Asked is one question the fake got.
type Asked struct {
	Route    string // prompt, hosted, invocations, application
	Question string
	Version  string
	Body     map[string]any
}

// New starts the fake.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{polls: map[string]Reply{}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	s.URL = s.Server.URL + Project
	return s
}

func writeErrParam(w http.ResponseWriter, status int, code, msg, param string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": msg, "type": "invalid_request_error", "param": param}})
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": msg, "type": "invalid_request_error", "param": nil}})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if s.Drops.Take(w, r) {
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+Token {
		writeErr(w, http.StatusUnauthorized, "PermissionDenied", "the token is missing or wrong")
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, Project)
	if !ok {
		writeErr(w, http.StatusNotFound, "NotFound", "no such project")
		return
	}
	s.mu.Lock()
	if s.Throttle > 0 {
		s.Throttle--
		s.mu.Unlock()
		w.Header().Set("Retry-After", "3")
		writeErr(w, http.StatusTooManyRequests, "rate_limit_exceeded", "too many requests")
		return
	}
	deny, denyRead := s.Deny, s.DenyRead
	s.mu.Unlock()
	if deny {
		writeErr(w, http.StatusForbidden, "PermissionDenied", "the principal lacks the required data action")
		return
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/agents/") && !strings.Contains(path, "/endpoint/"):
		if denyRead {
			writeErr(w, http.StatusForbidden, "PermissionDenied", "the principal lacks the required data action")
			return
		}
		s.getAgent(w, r, strings.TrimPrefix(path, "/agents/"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/deployments/"):
		if r.URL.Query().Get("api-version") != "v1" {
			writeErr(w, http.StatusBadRequest, "BadRequest", "api-version is required")
			return
		}
		s.mu.Lock()
		missing := s.NoDeployment
		s.mu.Unlock()
		name := strings.TrimPrefix(path, "/deployments/")
		if missing || name != Deployment {
			writeErr(w, http.StatusNotFound, "DeploymentNotFound", "no deployment "+name)
			return
		}
		writeJSON(w, map[string]any{"type": "ModelDeployment", "name": name, "modelName": "chat-model", "modelVersion": "2026-01-01", "modelPublisher": "OpenAI",
			"capabilities": map[string]string{"chat_completion": "true"}, "sku": map[string]any{"name": "GlobalStandard", "capacity": 100, "family": "", "size": "", "tier": ""}})
	case r.Method == http.MethodPost && path == "/openai/v1/responses":
		s.respond(w, r, "prompt", path)
	case r.Method == http.MethodPost && path == "/agents/"+HostedAgent+"/endpoint/protocols/openai/responses":
		if r.URL.Query().Get("api-version") != "v1" {
			writeErr(w, http.StatusBadRequest, "BadRequest", "Missing required query parameter: api-version")
			return
		}
		s.respond(w, r, "hosted", path)
	case r.Method == http.MethodPost && path == "/applications/"+Application+"/protocols/openai/responses":
		if r.URL.Query().Get("api-version") != "2025-11-15-preview" {
			writeErr(w, http.StatusBadRequest, "BadRequest", "api-version is required")
			return
		}
		s.respond(w, r, "application", path)
	case r.Method == http.MethodPost && path == "/agents/"+HostedAgent+"/endpoint/protocols/invocations":
		s.invoke(w, r)
	case r.Method == http.MethodGet && strings.Contains(path, "/responses/"):
		s.poll(w, strings.TrimPrefix(path[strings.LastIndex(path, "/"):], "/"))
	default:
		writeErr(w, http.StatusNotFound, "NotFound", r.Method+" "+path)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func version(name, kind, model string, tools []string) map[string]any {
	def := map[string]any{"kind": kind}
	if kind == "prompt" {
		def["model"] = model
		def["instructions"] = "Answer questions about sales."
		if tools == nil {
			tools = []string{"fabric_dataagent_preview", "code_interpreter"}
		}
		var ts []any
		for _, t := range tools {
			ts = append(ts, map[string]any{"type": t})
		}
		def["tools"] = ts
	}
	return map[string]any{"object": "agent.version", "id": name + ":3", "name": name, "version": "3", "status": "active", "definition": def}
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request, rest string) {
	if r.URL.Query().Get("api-version") != "v1" {
		writeErr(w, http.StatusBadRequest, "BadRequest", "api-version is required")
		return
	}
	name, ver, hasVer := strings.Cut(rest, "/versions/")
	var v map[string]any
	switch name {
	case Agent:
		s.mu.Lock()
		tools := s.PromptTools
		s.mu.Unlock()
		v = version(Agent, "prompt", Deployment, tools)
	case HostedAgent:
		v = version(HostedAgent, "hosted", "", nil)
	case WorkflowAgent:
		v = version(WorkflowAgent, "workflow", "", nil)
	default:
		writeErr(w, http.StatusNotFound, "NotFound", "no agent "+name)
		return
	}
	if hasVer {
		if ver != "3" && ver != "2" {
			writeErr(w, http.StatusNotFound, "NotFound", "no version "+ver)
			return
		}
		v["version"] = ver
		writeJSON(w, v)
		return
	}
	writeJSON(w, map[string]any{"object": "agent", "id": name, "name": name, "state": "enabled", "versions": map[string]any{"latest": v}})
}

func (s *Server) answer(q string) Reply {
	s.mu.Lock()
	f := s.Answer
	s.mu.Unlock()
	if f == nil {
		return Reply{Text: "You asked: " + q}
	}
	return f(q)
}

func response(id string, rep Reply) map[string]any {
	status := rep.Status
	if status == "" {
		status = "completed"
	}
	var out []any
	out = append(out, toAny(rep.Tools)...)
	if rep.Text != "" {
		out = append(out, map[string]any{"type": "message", "id": "msg_" + id, "role": "assistant", "status": "completed",
			"content": []any{map[string]any{"type": "output_text", "text": rep.Text, "annotations": []any{}}}})
	}
	m := map[string]any{"id": id, "object": "response", "status": status, "output": out, "created_at": 1765300000}
	if status == "failed" {
		m["error"] = map[string]any{"code": "server_error", "message": "the model failed"}
	}
	if status == "incomplete" {
		m["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
	}
	return m
}

func toAny(m []map[string]any) []any {
	out := make([]any, len(m))
	for i, v := range m {
		out[i] = v
	}
	return out
}

func (s *Server) respond(w http.ResponseWriter, r *http.Request, route, path string) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "body isn't JSON")
		return
	}
	for _, k := range []string{"conversation", "previous_response_id"} {
		if _, ok := body[k]; ok {
			writeErr(w, http.StatusBadRequest, "invalid_request", k+" isn't expected in a test")
			return
		}
	}
	s.mu.Lock()
	rejectStore, ignoreStore := s.RejectStore, s.IgnoreStore
	s.mu.Unlock()
	if _, ok := body["store"]; ok && rejectStore {
		s.mu.Lock()
		s.StoreRefused++
		s.mu.Unlock()
		writeErrParam(w, http.StatusBadRequest, "invalid_request_error", "Unsupported parameter: 'store' isn't supported on this endpoint.", "store")
		return
	}
	// Responses are stored unless the request says store: false.
	stored := body["store"] != false || ignoreStore
	q, _ := body["input"].(string)
	a := Asked{Route: route, Question: q, Body: body}
	if route == "prompt" {
		ref, _ := body["agent_reference"].(map[string]any)
		if ref["type"] != "agent_reference" || ref["name"] != Agent {
			writeErr(w, http.StatusNotFound, "NotFound", fmt.Sprintf("no agent %v", ref["name"]))
			return
		}
		a.Version, _ = ref["version"].(string)
	}
	s.mu.Lock()
	s.Asked = append(s.Asked, a)
	id := fmt.Sprintf("resp_%d", len(s.Asked))
	bg, stream := s.Background, s.Stream
	s.mu.Unlock()
	rep := s.answer(q)
	if bg {
		s.mu.Lock()
		s.polls[id] = rep
		s.mu.Unlock()
		writeJSON(w, map[string]any{"id": id, "object": "response", "status": "queued", "output": []any{}})
		return
	}
	full := response(id, rep)
	full["store"] = stored
	if !stream {
		writeJSON(w, full)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	n := 0
	send := func(v map[string]any) {
		n++
		v["sequence_number"] = n
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", v["type"], b)
	}
	send(map[string]any{"type": "response.created", "response": map[string]any{"id": id, "status": "in_progress", "output": []any{}}})
	for _, p := range pieces(rep.Text) {
		send(map[string]any{"type": "response.output_text.delta", "item_id": "msg_" + id, "output_index": 0, "content_index": 0, "delta": p})
	}
	send(map[string]any{"type": "response.completed", "response": full})
}

func pieces(s string) []string {
	var out []string
	for len(s) > 7 {
		out = append(out, s[:7])
		s = s[7:]
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

func (s *Server) poll(w http.ResponseWriter, id string) {
	s.mu.Lock()
	rep, ok := s.polls[id]
	s.mu.Unlock()
	if !ok {
		writeErr(w, http.StatusNotFound, "NotFound", "no response "+id)
		return
	}
	writeJSON(w, response(id, rep))
}

func (s *Server) invoke(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("api-version") != "v1" {
		writeErr(w, http.StatusBadRequest, "BadRequest", "api-version is required")
		return
	}
	if r.URL.Query().Get("agent_session_id") != "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "a session isn't expected in a test")
		return
	}
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	if err := json.Unmarshal(b, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "body isn't JSON")
		return
	}
	q, _ := body["message"].(string)
	s.mu.Lock()
	s.Asked = append(s.Asked, Asked{Route: "invocations", Question: q, Body: body})
	n := len(s.Asked)
	s.mu.Unlock()
	rep := s.answer(q)
	w.Header().Set("x-agent-invocation-id", fmt.Sprintf("inv_%d", n))
	w.Header().Set("x-agent-session-id", fmt.Sprintf("ses_%d", n))
	writeJSON(w, map[string]any{"reply": map[string]any{"text": rep.Text}, "trace": map[string]any{"sql": "SELECT 1"}})
}
