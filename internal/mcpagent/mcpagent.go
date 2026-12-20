// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package mcpagent asks an agent that answers through an MCP tool. It uses
// the official Go MCP SDK, over the streamable HTTP transport (a server URL)
// or stdio (a command Countermark starts). Each question is one tools/call
// on one session, so questions don't share a conversation unless the server
// keeps one itself.
package mcpagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/custom"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/netx"
)

// Agent is one MCP agent.
type Agent struct {
	Name     string
	Server   string         // streamable HTTP URL, or
	Command  []string       // a command to start, talking stdio
	Env      map[string]any // extra environment for the command; ${ENV} is expanded
	Headers  map[string]any // for HTTP; ${ENV} is expanded
	Tool     string         // empty means the only tool
	Argument string         // empty means the tool's first required argument
	// Arguments are sent with every call, next to the question.
	Arguments map[string]any
	Answer    *custom.Path // into structured content, or JSON text; nil means the text
	Query     *custom.Path
	Dialect   string
	HTTP      *http.Client
	// Stderr gets the command's error output. Its end is kept for errors.
	Stderr  io.Writer
	Version string
	// Sleep waits between retries of a dropped connection. Nil means a real
	// wait; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error

	mu      sync.Mutex
	seen    seen
	session *mcp.ClientSession
	tool    *mcp.Tool
	arg     string
	errTail *tail
}

// Describe says what the agent is.
func (a *Agent) Describe(ctx context.Context) (*model.AgentInfo, error) {
	name := a.Name
	if name == "" && a.session != nil {
		if r := a.session.InitializeResult(); r != nil && r.ServerInfo != nil {
			name = r.ServerInfo.Name
		}
	}
	if name == "" {
		name = "MCP agent"
	}
	return &model.AgentInfo{Kind: config.KindMCP, Name: name, Platform: "MCP agent", Location: a.Where()}, nil
}

// Where is the server URL without its query string, or the command's name.
func (a *Agent) Where() string {
	if a.Server != "" {
		x, _ := config.Expand(a.Server)
		return where(x)
	}
	if len(a.Command) > 0 {
		return a.Command[0]
	}
	return ""
}

// Connect starts the session, if it isn't started.
func (a *Agent) Connect(ctx context.Context) (*mcp.ClientSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.session != nil {
		return a.session, nil
	}
	var t mcp.Transport
	switch {
	case a.Server != "":
		u, err := config.Expand(a.Server)
		if err != nil {
			return nil, fmt.Errorf("agent.server: %w", err)
		}
		h, err := custom.Headers(a.Headers)
		if err != nil {
			return nil, err
		}
		hc := a.HTTP
		if hc == nil {
			hc = http.DefaultClient
		}
		c := *hc
		// tools/call runs your server's code, so it's sent again only if it
		// never reached the server. Everything else is retried after a drop.
		c.Transport = headerTransport{h: h, seen: &a.seen, base: &netx.Transport{Base: hc.Transport, Repeatable: netx.RepeatableMCP, Sleep: a.Sleep}}
		t = &mcp.StreamableClientTransport{Endpoint: u, HTTPClient: &c, DisableStandaloneSSE: true}
	case len(a.Command) > 0:
		args := make([]string, len(a.Command))
		for i, s := range a.Command {
			x, err := config.Expand(s)
			if err != nil {
				return nil, fmt.Errorf("agent.command: %w", err)
			}
			args[i] = x
		}
		cmd := exec.Command(args[0], args[1:]...)
		if len(a.Env) > 0 {
			env, err := custom.Headers(a.Env)
			if err != nil {
				return nil, fmt.Errorf("agent.env: %w", err)
			}
			cmd.Env = cmd.Environ()
			for _, k := range sortedKeys(env) {
				cmd.Env = append(cmd.Env, k+"="+env[k])
			}
		}
		a.errTail = &tail{max: 2048}
		var w io.Writer = a.errTail
		if a.Stderr != nil {
			w = io.MultiWriter(a.errTail, a.Stderr)
		}
		cmd.Stderr = w
		t = &mcp.CommandTransport{Command: cmd}
	default:
		return nil, errors.New("set agent.server or agent.command")
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "countermark", Version: a.Version}, nil)
	s, err := client.Connect(ctx, t, nil)
	if err != nil {
		if p := a.problem(err); p != nil {
			return nil, p
		}
		return nil, a.explain(fmt.Errorf("couldn't start an MCP session: %w", err))
	}
	a.session = s
	return s, nil
}

// problem says in plain words why a session didn't start, or returns nil
// when it can't tell. The SDK's errors don't carry the HTTP status, so it
// is taken from the last answer the transport saw.
func (a *Agent) problem(err error) *netx.Problem {
	if len(a.Command) > 0 {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			fix := "Check the name and that it's on PATH, or give its full path."
			if strings.ContainsAny(a.Command[0], `/\`) {
				fix = "Check the path."
			} else if runtime.GOOS == "windows" {
				fix = "Check the name and that it's on PATH, or give its full path, like C:\\tools\\my-agent.exe."
			}
			return &netx.Problem{Kind: netx.NoCommand, What: fmt.Sprintf("agent.command %s doesn't exist.", a.Command[0]), Fix: fix, Err: err}
		}
		return nil
	}
	where := a.Where()
	if p := netx.Explain(err, netx.Target{URL: where, Setting: "agent.server"}); p != nil {
		if p.Kind == netx.Refused {
			p.Fix = "Start the MCP server, or check agent.server."
		}
		return p
	}
	endpoint := "agent.server should be the MCP endpoint, often ending in /mcp."
	status, ct := a.seen.get()
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &netx.Problem{Kind: netx.Denied, What: fmt.Sprintf("The MCP server refused the request (HTTP %d).", status),
			Fix: "Set its token in agent.headers.", Err: err}
	case status == http.StatusNotFound:
		return &netx.Problem{Kind: netx.NotFound, What: "There's no MCP server at " + where + " (HTTP 404).", Fix: endpoint, Err: err}
	case status >= 500:
		return &netx.Problem{Kind: netx.Failing, What: fmt.Sprintf("The MCP server failed (HTTP %d).", status), Fix: "Check its logs.", Err: err}
	}
	msg := err.Error()
	mt, _, _ := mime.ParseMediaType(ct)
	if (status >= 200 && status < 300 && mt != "" && mt != "application/json" && mt != "text/event-stream") ||
		strings.Contains(msg, "failed to decode") || strings.Contains(msg, "unsupported content type") {
		return &netx.Problem{Kind: netx.NotService, What: where + " isn't an MCP server.", Fix: endpoint, Err: err}
	}
	return nil
}

// explain adds the end of the command's error output.
func (a *Agent) explain(err error) error {
	if a.errTail != nil {
		if s := strings.TrimSpace(a.errTail.String()); s != "" {
			return fmt.Errorf("%w. The command said: %s", err, s)
		}
	}
	return err
}

// Tools lists the server's tools.
func (a *Agent) Tools(ctx context.Context) ([]*mcp.Tool, error) {
	s, err := a.Connect(ctx)
	if err != nil {
		return nil, err
	}
	var out []*mcp.Tool
	for t, err := range s.Tools(ctx, nil) {
		if err != nil {
			return nil, a.explain(err)
		}
		out = append(out, t)
	}
	return out, nil
}

// ToolAndArgument finds the tool and the argument that takes the question.
func (a *Agent) ToolAndArgument(ctx context.Context) (*mcp.Tool, string, error) {
	a.mu.Lock()
	if a.tool != nil {
		defer a.mu.Unlock()
		return a.tool, a.arg, nil
	}
	a.mu.Unlock()
	tools, err := a.Tools(ctx)
	if err != nil {
		return nil, "", err
	}
	var names []string
	var tool *mcp.Tool
	for _, t := range tools {
		names = append(names, t.Name)
		if t.Name == a.Tool {
			tool = t
		}
	}
	switch {
	case tool != nil:
	case a.Tool != "":
		return nil, "", &config.Error{What: fmt.Sprintf("the server has no tool %q. It has: %s", a.Tool, listOrNone(names)), Fix: "set agent.tool to one of them"}
	case len(tools) == 1:
		tool = tools[0]
	default:
		return nil, "", &config.Error{What: fmt.Sprintf("the server has %d tools: %s", len(tools), listOrNone(names)), Fix: "set agent.tool to the one that answers questions"}
	}
	props, required := schemaArgs(tool.InputSchema)
	arg := a.Argument
	switch {
	case arg != "":
		if len(props) > 0 && !contains(props, arg) {
			return nil, "", &config.Error{What: fmt.Sprintf("tool %s has no argument %q. It has: %s", tool.Name, arg, strings.Join(props, ", ")), Fix: "set agent.argument to the one that takes the question"}
		}
	case len(required) > 0:
		arg = required[0]
	case len(props) == 1:
		arg = props[0]
	default:
		return nil, "", &config.Error{What: fmt.Sprintf("can't tell which argument of tool %s takes the question. It has: %s", tool.Name, listOrNone(props)), Fix: "set agent.argument"}
	}
	a.mu.Lock()
	a.tool, a.arg = tool, arg
	a.mu.Unlock()
	return tool, arg, nil
}

// Ask calls the tool with the question.
func (a *Agent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	tool, arg, err := a.ToolAndArgument(ctx)
	if err != nil {
		return nil, err
	}
	args := map[string]any{}
	for k, v := range a.Arguments {
		x, err := custom.Fill(v, question)
		if err != nil {
			return nil, fmt.Errorf("agent.arguments.%s: %w", k, err)
		}
		args[k] = x
	}
	args[arg] = question
	res, err := a.session.CallTool(ctx, &mcp.CallToolParams{Name: tool.Name, Arguments: args})
	if err != nil {
		if netx.CutOff(err) {
			return nil, netx.Plain("the MCP server", err)
		}
		return nil, a.explain(fmt.Errorf("tool %s: %w", tool.Name, err))
	}
	text := resultText(res)
	if res.IsError {
		return nil, fmt.Errorf("tool %s said it failed: %s", tool.Name, oneLine(text, 300))
	}
	events := resultEvents(res, text)
	if a.Answer == nil {
		r := &model.Reply{Text: text}
		if a.Query != nil {
			if q, ok := custom.Pick(events, a.Query, custom.StreamJoin); ok {
				if r.Query, _ = custom.Text(q); r.Query != "" {
					r.Dialect = a.Dialect
				}
			}
		}
		return r, nil
	}
	r, err := custom.Reply(events, a.Answer, a.Query, custom.StreamLast, a.Dialect)
	if err != nil {
		return nil, fmt.Errorf("%w. The tool returned: %s", err, custom.Snippet(events))
	}
	return r, nil
}

// Close ends the session, and stops the command.
func (a *Agent) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.session == nil {
		return nil
	}
	err := a.session.Close()
	a.session = nil
	return err
}

// resultText joins the text parts of a result.
func resultText(r *mcp.CallToolResult) string {
	var parts []string
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// resultEvents is what answer: and query: look in: the structured content
// when there is some, or else the text read as JSON.
func resultEvents(r *mcp.CallToolResult, text string) []custom.Event {
	if r.StructuredContent != nil {
		b, err := json.Marshal(r.StructuredContent)
		if err == nil {
			var v any
			if json.Unmarshal(b, &v) == nil {
				return []custom.Event{{Data: v}}
			}
		}
	}
	var v any
	if json.Unmarshal([]byte(text), &v) == nil {
		return []custom.Event{{Data: v}}
	}
	return []custom.Event{{Data: text}}
}

// schemaArgs reads the argument names from a tool's input schema.
func schemaArgs(schema any) (props, required []string) {
	b, err := json.Marshal(schema)
	if err != nil {
		return nil, nil
	}
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(b, &s) != nil {
		return nil, nil
	}
	for k := range s.Properties {
		props = append(props, k)
	}
	sort.Strings(props)
	for _, r := range s.Required {
		if _, ok := s.Properties[r]; ok {
			required = append(required, r)
		}
	}
	return props, required
}

type headerTransport struct {
	h    map[string]string
	seen *seen
	base http.RoundTripper
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(t.h) > 0 {
		r = r.Clone(r.Context())
		for k, v := range t.h {
			r.Header.Set(k, v)
		}
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	res, err := base.RoundTrip(r)
	if err == nil && t.seen != nil && r.Method == http.MethodPost {
		t.seen.set(res.StatusCode, res.Header.Get("Content-Type"))
	}
	return res, err
}

// seen keeps the status and content type of the last answer to a POST, to
// explain a session that didn't start.
type seen struct {
	mu     sync.Mutex
	status int
	ct     string
}

func (s *seen) set(status int, ct string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.ct = status, ct
}

func (s *seen) get() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, s.ct
}

// tail keeps the last bytes written to it.
type tail struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return oneLine(string(t.b), 400)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = "..." + s[len(s)-n:]
	}
	return s
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func listOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func where(raw string) string {
	i := strings.IndexAny(raw, "?#")
	if i >= 0 {
		raw = raw[:i]
	}
	if j := strings.Index(raw, "@"); j >= 0 {
		if k := strings.Index(raw, "://"); k >= 0 && k < j {
			raw = raw[:k+3] + raw[j+1:]
		}
	}
	return raw
}

// SplitCommand splits a command line into words, with "double" and
// 'single' quotes for words with spaces.
func SplitCommand(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	in, quote := false, rune(0)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 {
		return nil, errors.New("a quote isn't closed")
	}
	if in {
		out = append(out, cur.String())
	}
	return out, nil
}
