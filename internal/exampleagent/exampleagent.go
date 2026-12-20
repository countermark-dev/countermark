// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package exampleagent is a tiny agent over the built-in sample data, served
// over HTTP and MCP. The programs in testdata/ run it, so the http and mcp
// agent kinds can be tried, and tested, without building an agent first.
//
// It knows the questions `engine: demo` writes, and gets some of them wrong
// the way real agents do (unless it's fixed), like the sample agent in
// `countermark demo`.
package exampleagent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/model"
)

// Agent answers questions about the sample data.
type Agent struct {
	a *demo.Agent
}

// New builds the agent. With fixed set, it makes no mistakes.
func New(ctx context.Context, fixed bool) (*Agent, error) {
	p, err := demo.Prepare(ctx, demo.Full, fixed, nil)
	if err != nil {
		return nil, err
	}
	return &Agent{a: p.Agent}, nil
}

// Ask answers one question.
func (a *Agent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	return a.a.Ask(ctx, question)
}

// Handler serves the agent over HTTP:
//
//	POST /ask     {"question": "..."}  ->  {"answer": {"text": "..."}, "debug": {"dax": "..."}}
//	POST /stream  {"question": "..."}  ->  server-sent events {"delta": "..."}, then {"done": true, "dax": "..."}
//
// Set token to require "Authorization: Bearer <token>".
func (a *Agent) Handler(token string) http.Handler {
	mux := http.NewServeMux()
	auth := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		if r.Method != http.MethodPost {
			http.Error(w, "use POST", http.StatusMethodNotAllowed)
			return "", false
		}
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, `{"error":"missing or wrong token"}`, http.StatusUnauthorized)
			return "", false
		}
		var in struct {
			Question string `json:"question"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Question) == "" {
			http.Error(w, `{"error":"send {\"question\": \"...\"}"}`, http.StatusBadRequest)
			return "", false
		}
		return in.Question, true
	}
	mux.HandleFunc("/ask", func(w http.ResponseWriter, r *http.Request) {
		q, ok := auth(w, r)
		if !ok {
			return
		}
		rep, err := a.Ask(r.Context(), q)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answer": map[string]any{"text": rep.Text},
			"debug":  map[string]any{"dax": rep.Query},
		})
	})
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		q, ok := auth(w, r)
		if !ok {
			return
		}
		rep, err := a.Ask(r.Context(), q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		send := func(v any) {
			b, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", b)
			if fl != nil {
				fl.Flush()
			}
		}
		for _, piece := range Pieces(rep.Text, 12) {
			send(map[string]string{"delta": piece})
		}
		send(map[string]any{"done": true, "dax": rep.Query})
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	return mux
}

// Pieces cuts text into pieces of about n bytes, as a streamed reply would.
func Pieces(s string, n int) []string {
	var out []string
	for len(s) > n {
		cut := n
		for cut < len(s) && s[cut]&0xC0 == 0x80 { // don't split a UTF-8 character
			cut++
		}
		out = append(out, s[:cut])
		s = s[cut:]
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

// AskInput is what the MCP tool takes.
type AskInput struct {
	Question string `json:"question" jsonschema:"the question, in plain words"`
}

// AskOutput is what the MCP tool returns, as structured content.
type AskOutput struct {
	Answer string `json:"answer" jsonschema:"the answer, in words"`
	DAX    string `json:"dax,omitempty" jsonschema:"the DAX query the answer came from"`
}

// MCPServer serves the agent as one MCP tool, ask_data, with one argument,
// question.
func (a *Agent) MCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "countermark-example-agent", Version: "0.1.0"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "ask_data", Description: "Answers a question about the Northwind sales data."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in AskInput) (*mcp.CallToolResult, AskOutput, error) {
			if strings.TrimSpace(in.Question) == "" {
				return nil, AskOutput{}, fmt.Errorf("the question is empty")
			}
			r, err := a.Ask(ctx, in.Question)
			if err != nil {
				return nil, AskOutput{}, err
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: r.Text}}}, AskOutput{Answer: r.Text, DAX: r.Query}, nil
		})
	return s
}
