// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package mcp is a small Model Context Protocol client over the streamable
// HTTP transport: initialize, tools/list and tools/call. It is what
// Countermark needs to ask an agent questions, and no more.
//
// Transport, from the MCP specification (2025-06-18): every message is an
// HTTP POST of one JSON-RPC message. The client accepts both
// application/json and text/event-stream. The server may answer a request
// with one JSON body or with a server-sent event stream that carries the
// response (and maybe notifications before it). A notification is answered
// with 202 Accepted. If the server returns an Mcp-Session-Id header on
// initialize, every later request sends it back, along with the
// MCP-Protocol-Version header. A 404 for a request with a session ID means the
// session ended, and the client starts a new one.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/countermark-dev/countermark/internal/netx"
)

// ProtocolVersion is the MCP version this client speaks.
const ProtocolVersion = "2025-06-18"

// Client talks to one MCP server.
type Client struct {
	URL string
	// Header adds headers to each request, such as Authorization.
	Header func(ctx context.Context) (http.Header, error)
	HTTP   *http.Client
	// Name and Version identify the client in initialize.
	Name, Version string
	// To names the server in errors, like "Fabric". Empty means "the MCP
	// server".
	To string
	// RepeatableCalls says a tools/call can be sent twice without changing
	// anything, so it's retried when the connection drops after sending.
	// True only for servers whose tools only read, like a Fabric data
	// agent. Other methods are always repeatable.
	RepeatableCalls bool
	// Sleep waits between retries. Nil means a real wait; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error

	mu      sync.Mutex
	session string
	proto   string
	ready   bool
	server  ServerInfo
	nextID  atomic.Int64
}

// ServerInfo is what the server said about itself.
type ServerInfo struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	ProtocolVersion string `json:"-"`
	Instructions    string `json:"-"`
}

// Tool is one tool the server offers.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// Properties lists the tool's argument names, required ones first.
func (t Tool) Properties() []string {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	_ = json.Unmarshal(t.InputSchema, &s)
	var out []string
	seen := map[string]bool{}
	for _, r := range s.Required {
		if _, ok := s.Properties[r]; ok && !seen[r] {
			out = append(out, r)
			seen[r] = true
		}
	}
	var rest []string
	for k := range s.Properties {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sortStrings(rest)
	return append(out, rest...)
}

// Content is one block of a tool result.
type Content struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	MimeType string          `json:"mimeType,omitempty"`
	Resource json.RawMessage `json:"resource,omitempty"`
}

// CallResult is a tools/call result.
type CallResult struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// Text joins the text blocks.
func (r *CallResult) Text() string {
	var parts []string
	for _, c := range r.Content {
		if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
			parts = append(parts, strings.TrimSpace(c.Text))
		}
	}
	return strings.Join(parts, "\n\n")
}

// RPCError is a JSON-RPC error from the server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("the MCP server answered with error %d: %s", e.Code, e.Message)
}

// HTTPError is a non-2xx HTTP answer.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	b := strings.TrimSpace(e.Body)
	if len(b) > 300 {
		b = b[:300] + "..."
	}
	if b == "" {
		return fmt.Sprintf("the MCP server answered HTTP %d", e.Status)
	}
	return fmt.Sprintf("the MCP server answered HTTP %d: %s", e.Status, b)
}

var errSessionGone = errors.New("the MCP session ended")

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

// Initialize starts a session. Other calls start one when needed.
func (c *Client) Initialize(ctx context.Context) (*ServerInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.initLocked(ctx)
}

func (c *Client) initLocked(ctx context.Context) (*ServerInfo, error) {
	c.session, c.proto, c.ready = "", "", false
	name, version := c.Name, c.Version
	if name == "" {
		name = "countermark"
	}
	if version == "" {
		version = "dev"
	}
	params := map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": name, "version": version},
	}
	raw, hdr, err := c.send(ctx, "initialize", params, true)
	if err != nil {
		return nil, err
	}
	var r struct {
		ProtocolVersion string     `json:"protocolVersion"`
		ServerInfo      ServerInfo `json:"serverInfo"`
		Instructions    string     `json:"instructions"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("the MCP initialize answer can't be read: %w", err)
	}
	c.session = hdr.Get("Mcp-Session-Id")
	c.proto = r.ProtocolVersion
	r.ServerInfo.ProtocolVersion, r.ServerInfo.Instructions = r.ProtocolVersion, r.Instructions
	c.server = r.ServerInfo
	if _, _, err := c.send(ctx, "notifications/initialized", nil, false); err != nil {
		return nil, err
	}
	c.ready = true
	s := c.server
	return &s, nil
}

// request runs one method, starting or restarting the session as needed.
func (c *Client) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	if !c.ready {
		if _, err := c.initLocked(ctx); err != nil {
			c.mu.Unlock()
			return nil, err
		}
	}
	c.mu.Unlock()
	raw, _, err := c.send(ctx, method, params, true)
	if errors.Is(err, errSessionGone) {
		c.mu.Lock()
		_, ierr := c.initLocked(ctx)
		c.mu.Unlock()
		if ierr != nil {
			return nil, ierr
		}
		raw, _, err = c.send(ctx, method, params, true)
	}
	return raw, err
}

// ListTools lists every tool, following pages.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var out []Tool
	cursor := ""
	for {
		var params any
		if cursor != "" {
			params = map[string]string{"cursor": cursor}
		}
		raw, err := c.request(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var r struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("the tool list can't be read: %w", err)
		}
		out = append(out, r.Tools...)
		if r.NextCursor == "" || len(r.Tools) == 0 {
			return out, nil
		}
		cursor = r.NextCursor
	}
}

// CallTool calls one tool.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (*CallResult, error) {
	raw, err := c.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return nil, err
	}
	var r CallResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("the tool result can't be read: %w", err)
	}
	return &r, nil
}

// Close ends the session with DELETE, as the spec asks. Errors are ignored:
// servers may not allow it.
func (c *Client) Close(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.URL, nil)
	if err != nil {
		return
	}
	if err := c.headers(ctx, req); err != nil {
		return
	}
	if res, err := c.http().Do(req); err == nil {
		_ = res.Body.Close()
	}
	c.session, c.ready = "", false
}

func (c *Client) headers(ctx context.Context, req *http.Request) error {
	if c.Header != nil {
		h, err := c.Header(ctx)
		if err != nil {
			return err
		}
		for k, v := range h {
			req.Header[k] = v
		}
	}
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	if c.proto != "" {
		req.Header.Set("MCP-Protocol-Version", c.proto)
	}
	return nil
}

// send posts one message, and sends it again if the connection drops and
// that is safe (see netx). For a request it waits for the matching response.
func (c *Client) send(ctx context.Context, method string, params any, isRequest bool) (json.RawMessage, http.Header, error) {
	repeatable := method != "tools/call" || c.RepeatableCalls
	for attempt := 0; ; attempt++ {
		raw, hdr, err := c.sendOnce(ctx, method, params, isRequest)
		if err == nil || attempt >= netx.Retries || !netx.Retry(ctx, err, repeatable) {
			to := c.To
			if to == "" {
				to = "the MCP server"
			}
			return raw, hdr, netx.Plainly(netx.Plain(to, err), netx.Target{URL: c.URL})
		}
		if err := c.wait(ctx, netx.Backoff(attempt)); err != nil {
			return nil, nil, err
		}
	}
}

func (c *Client) wait(ctx context.Context, d time.Duration) error {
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

func (c *Client) sendOnce(ctx context.Context, method string, params any, isRequest bool) (json.RawMessage, http.Header, error) {
	m := message{JSONRPC: "2.0", Method: method, Params: params}
	var id string
	if isRequest {
		id = fmt.Sprint(c.nextID.Add(1))
		m.ID = json.RawMessage(id)
	}
	body, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if err := c.headers(ctx, req); err != nil {
		return nil, nil, err
	}
	hadSession := c.session != ""
	res, err := c.http().Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound && hadSession {
		return nil, nil, errSessionGone
	}
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return nil, nil, &HTTPError{Status: res.StatusCode, Body: string(b)}
	}
	if !isRequest {
		return nil, res.Header, nil
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if ct == "text/event-stream" {
		raw, err := readStream(res.Body, id)
		return raw, res.Header, err
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return nil, nil, err
	}
	raw, err := match(b, id)
	return raw, res.Header, err
}

// match finds the response with our id in one JSON message or a batch.
func match(b []byte, id string) (json.RawMessage, error) {
	b = bytes.TrimSpace(b)
	var msgs []message
	if len(b) > 0 && b[0] == '[' {
		if err := json.Unmarshal(b, &msgs); err != nil {
			return nil, fmt.Errorf("the MCP answer can't be read: %w", err)
		}
	} else {
		var m message
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, fmt.Errorf("the MCP answer can't be read: %w", err)
		}
		msgs = []message{m}
	}
	for _, m := range msgs {
		if string(bytes.TrimSpace(m.ID)) == id || strings.Trim(string(m.ID), `"`) == id {
			if m.Error != nil {
				return nil, m.Error
			}
			return m.Result, nil
		}
	}
	return nil, errors.New("the MCP answer has no response to the request")
}

// readStream reads server-sent events until the response with our id.
func readStream(r io.Reader, id string) (json.RawMessage, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 32<<20)
	var data []string
	flush := func() (json.RawMessage, bool, error) {
		if len(data) == 0 {
			return nil, false, nil
		}
		b := []byte(strings.Join(data, "\n"))
		data = nil
		var m message
		if json.Unmarshal(b, &m) != nil || len(m.ID) == 0 || m.Method != "" {
			return nil, false, nil // a notification or a request from the server
		}
		raw, err := match(b, id)
		if err != nil && err.Error() == "the MCP answer has no response to the request" {
			return nil, false, nil
		}
		return raw, true, err
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if raw, done, err := flush(); done {
				return raw, err
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if raw, done, err := flush(); done {
		return raw, err
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("the MCP event stream ended without a response")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
