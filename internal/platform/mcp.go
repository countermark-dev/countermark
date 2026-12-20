// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/mcpagent"
	"github.com/countermark-dev/countermark/internal/model"
)

// An agent that answers through an MCP tool:
//
//	agent:
//	  kind: mcp
//	  server: http://localhost:3333/mcp     # or command: ./my-agent --stdio
//	  tool: ask_data                        # optional when there is one tool
//	  argument: question                    # optional: the first required one
//	  arguments: { mode: brief }            # optional: sent with every call
//	  headers: { Authorization: "Bearer ${MCP_TOKEN}" }   # for server:
//	  env: { API_KEY: "${API_KEY}" }        # for command:
//	  answer: $.answer                      # optional: JSONPath into structured content
//	  query: $.sql                          # optional
//	  dialect: sql
func init() {
	Register(config.KindMCP, "MCP agent", openMCP)
}

// Version is sent to MCP servers. The CLI sets it.
var Version = "dev"

func mcpAgent(cfg *config.Config) (*mcpagent.Agent, error) {
	a := &mcpagent.Agent{Name: cfg.Agent.Name, Server: cfg.Agent.String("server"), Tool: cfg.Agent.String("tool"),
		Argument: cfg.Agent.String("argument"), Dialect: strings.ToLower(cfg.Agent.String("dialect")), Version: Version, Sleep: HTTPEnv.Sleep}
	switch v := cfg.Agent.Settings["command"].(type) {
	case nil:
	case string:
		words, err := mcpagent.SplitCommand(v)
		if err != nil {
			return nil, &config.Error{What: "agent.command: " + err.Error(), Fix: "close the quote, or write the command as a list: [./my-agent, --stdio]"}
		}
		a.Command = words
	case []any:
		for _, w := range v {
			a.Command = append(a.Command, fmt.Sprint(w))
		}
	default:
		return nil, &config.Error{What: "agent.command isn't text or a list", Fix: "write it like command: ./my-agent --stdio"}
	}
	switch {
	case a.Server != "" && len(a.Command) > 0:
		return nil, &config.Error{What: "agent has both server and command", Fix: "keep server: for an MCP server over HTTP, or command: for one Countermark starts"}
	case a.Server == "" && len(a.Command) == 0:
		return nil, &config.Error{What: "agent.server or agent.command is missing", Fix: "set server: http://localhost:3333/mcp, or command: ./my-agent --stdio"}
	case a.Server != "":
		if x, err := config.Expand(a.Server); err == nil {
			u, err := url.Parse(x)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, &config.Error{What: fmt.Sprintf("agent.server %q isn't an http or https address", a.Where()), Fix: "write it like http://localhost:3333/mcp"}
			}
		}
	}
	for _, k := range []string{"headers", "env", "arguments"} {
		v, ok := cfg.Agent.Settings[k]
		if !ok {
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, &config.Error{What: "agent." + k + " isn't a map", Fix: "write it like " + k + ": { name: value }"}
		}
		switch k {
		case "headers":
			a.Headers = m
		case "env":
			a.Env = m
		case "arguments":
			a.Arguments = m
		}
	}
	var err error
	if a.Answer, err = pathSetting(cfg, "answer"); err != nil {
		return nil, err
	}
	if a.Query, err = pathSetting(cfg, "query"); err != nil {
		return nil, err
	}
	return a, nil
}

func openMCP(ctx context.Context, cfg *config.Config) (*Conn, error) {
	a, err := mcpAgent(cfg)
	if err != nil {
		return nil, err
	}
	data, err := openData(ctx, cfg, "an MCP agent")
	if err != nil {
		return nil, err
	}
	a.HTTP = agentHTTP()
	if DebugLog != nil {
		a.Stderr = DebugLog
	}
	c := withData(data, "MCP agent",
		func(ctx context.Context, _ []model.Test) (model.AgentClient, error) {
			if _, _, err := a.ToolAndArgument(ctx); err != nil {
				return nil, err
			}
			return a, nil
		},
		func(ctx context.Context) []Check { return mcpDoctor(ctx, a) })
	dataClose := data.Close
	c.Close = func() error {
		err := a.Close()
		if dataClose != nil {
			err = errors.Join(err, dataClose())
		}
		return err
	}
	return c, nil
}

func mcpDoctor(ctx context.Context, a *mcpagent.Agent) []Check {
	var out []Check
	s, err := a.Connect(ctx)
	if err != nil {
		c := Check{Name: "MCP server answers", Code: "unreachable", Detail: ErrText(err)}
		if problemCheck(&c, err) {
			return append(out, c)
		}
		if a.Server != "" {
			c.Fix = "Check agent.server, and that the server is running. If it needs a token, set it in agent.headers."
		} else {
			c.Fix = "Check agent.command: run it yourself and see that it starts and waits for input."
		}
		return append(out, c)
	}
	d := "connected"
	if r := s.InitializeResult(); r != nil && r.ServerInfo != nil {
		d = strings.TrimSpace(r.ServerInfo.Name + " " + r.ServerInfo.Version)
		if r.ProtocolVersion != "" {
			d += ", MCP " + r.ProtocolVersion
		}
	}
	out = append(out, Check{Name: "MCP server answers", OK: true, Detail: d})
	tool, arg, err := a.ToolAndArgument(ctx)
	if err != nil {
		c := Check{Name: "Tool found", Code: "config", Detail: ErrText(err)}
		var ce *config.Error
		if errors.As(err, &ce) {
			c.Detail, c.Fix = ce.What, ce.Fix
		} else {
			c.Code = "unreachable"
		}
		return append(out, c)
	}
	out = append(out, Check{Name: "Tool found", OK: true, Detail: fmt.Sprintf("%s, question in %s", tool.Name, arg)})
	return append(out, askCheck(ctx, a, "Agent answers"))
}
