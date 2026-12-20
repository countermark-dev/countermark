// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/mcp"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/run"
)

// A published Fabric data agent is reached over MCP (Fabric docs, "Use a
// Fabric data agent as an MCP server"):
//
//	{fabric}/v1/mcp/workspaces/{workspaceId}/dataagents/{dataAgentId}/agent
//
// with a bearer token for https://api.fabric.microsoft.com/.default. The
// agent offers a single tool. The docs don't name the tool or its argument,
// so the client takes the only tool and its first argument, as Microsoft's
// own sample does. The older Assistants-style API is retired.
//
// The docs don't say the reply carries the query the agent ran. When the
// text holds a fenced SQL, DAX or KQL block, it is used for failure causes;
// otherwise the cause stays unknown.

// MCPURL is the MCP endpoint of a data agent.
func (c *Client) MCPURL(ws, agentID string) string {
	return c.FabricURL + "/v1/mcp/workspaces/" + url.PathEscape(ws) + "/dataagents/" + url.PathEscape(agentID) + "/agent"
}

// Agent is a client for one published data agent.
type Agent struct {
	Client *Client
	MCP    *mcp.Client
	Info   model.AgentInfo

	mu   sync.Mutex
	tool string
	arg  string
}

// NewAgent connects to a data agent's MCP endpoint.
func NewAgent(c *Client, ws, agentID string, info model.AgentInfo, version string) *Agent {
	// A Fabric data agent only reads, so a question is safe to send again
	// after a dropped connection.
	m := &mcp.Client{URL: c.MCPURL(ws, agentID), HTTP: c.HTTP, Name: "countermark", Version: version,
		To: "Fabric", RepeatableCalls: true, Sleep: c.Sleep,
		Header: func(ctx context.Context) (http.Header, error) {
			tok, err := c.Tokens.Token(ctx, entra.ScopeFabric)
			if err != nil {
				return nil, err
			}
			return http.Header{"Authorization": {"Bearer " + tok}}, nil
		}}
	return &Agent{Client: c, MCP: m, Info: info}
}

// Describe returns what the definition said about the agent.
func (a *Agent) Describe(ctx context.Context) (*model.AgentInfo, error) {
	i := a.Info
	return &i, nil
}

// Tool finds the agent's tool and argument once.
func (a *Agent) Tool(ctx context.Context) (string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tool != "" {
		return a.tool, a.arg, nil
	}
	tools, err := a.MCP.ListTools(ctx)
	if err != nil {
		return "", "", err
	}
	if len(tools) == 0 {
		return "", "", errors.New("the data agent offers no tool. Publish the agent in Fabric and try again")
	}
	t := tools[0]
	props := t.Properties()
	if len(props) == 0 {
		return "", "", fmt.Errorf("the data agent's tool %q takes no question", t.Name)
	}
	a.tool, a.arg = t.Name, props[0]
	return a.tool, a.arg, nil
}

// Ask sends one question in a new call. Data agent MCP calls carry no
// conversation, so each test stands alone.
func (a *Agent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	tool, arg, err := a.Tool(ctx)
	if err != nil {
		return nil, err
	}
	r, err := a.MCP.CallTool(ctx, tool, map[string]any{arg: question})
	if err != nil {
		return nil, retryable(err)
	}
	text := r.Text()
	if r.IsError {
		if text == "" {
			text = "the data agent returned an error with no text"
		}
		return nil, errors.New(text)
	}
	rep := &model.Reply{Text: text}
	// The docs don't say where the agent's query is. Look in structured
	// content and run steps first, then in resource blocks, then in the text.
	rep.Query, rep.Dialect = QueryFromJSON(r.StructuredContent)
	for _, c := range r.Content {
		if rep.Query == "" && len(c.Resource) > 0 {
			rep.Query, rep.Dialect = QueryFromJSON(c.Resource)
		}
	}
	if rep.Query == "" {
		rep.Query, rep.Dialect = QueryFromText(text)
	}
	return rep, nil
}

// retryable marks an HTTP answer worth asking again, 429, 408 or a 5xx, so
// run retries it like any other agent's. A live Fabric data agent answered
// one question of 20 with HTTP 500 "The server was unable to complete your
// request due to an internal error"; without this the question was given up
// at once.
func retryable(err error) error {
	var he *mcp.HTTPError
	if errors.As(err, &he) && (he.Status == http.StatusTooManyRequests || he.Status == http.StatusRequestTimeout || he.Status >= 500) {
		return &run.RetryableError{Err: err, Status: he.Status}
	}
	return err
}

// queryKeys are field names that hold a query in agent run steps.
var queryKeys = map[string]string{"query": "", "sql": "tsql", "sql_query": "tsql", "sqlquery": "tsql", "generated_sql": "tsql",
	"generatedsql": "tsql", "dax": "dax", "dax_query": "dax", "daxquery": "dax", "generated_dax": "dax", "kql": "kql",
	"kql_query": "kql", "generated_query": "", "generatedquery": "", "code": ""}

// QueryFromJSON finds the last query-looking string in structured content,
// such as {"steps":[{"tool":"sql","query":"SELECT ..."}]}. The last one is
// what the agent ran for its final answer.
func QueryFromJSON(raw json.RawMessage) (string, string) {
	if len(raw) == 0 {
		return "", ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return "", ""
	}
	var q, d string
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				val := t[k]
				if str, ok := val.(string); ok {
					if dia, ok := queryKeys[strings.ToLower(k)]; ok && looksLikeQuery(str) {
						q, d = strings.TrimSpace(str), dia
						if d == "" {
							_, d = QueryFromText("```\n" + str + "\n```")
						}
					}
					continue
				}
				walk(val)
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(v)
	return q, d
}

func looksLikeQuery(s string) bool {
	u := strings.ToUpper(strings.TrimSpace(s))
	for _, p := range []string{"SELECT", "WITH", "EVALUATE", "DEFINE"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return strings.Contains(s, "|") && (strings.Contains(s, "where") || strings.Contains(s, "summarize") || strings.Contains(s, "count"))
}

var fence = regexp.MustCompile("(?s)```\\s*([A-Za-z-]*)\\s*\\n(.*?)```")

// QueryFromText finds a fenced query in a reply.
func QueryFromText(text string) (string, string) {
	for _, m := range fence.FindAllStringSubmatch(text, -1) {
		lang := strings.ToLower(m[1])
		body := strings.TrimSpace(m[2])
		up := strings.ToUpper(body)
		switch {
		case lang == "dax" || strings.HasPrefix(up, "EVALUATE") || strings.HasPrefix(up, "DEFINE"):
			return body, "dax"
		case lang == "sql" || lang == "tsql" || lang == "t-sql" || strings.HasPrefix(up, "SELECT") || strings.HasPrefix(up, "WITH"):
			return body, "tsql"
		case lang == "kql" || lang == "kusto":
			return body, "kql"
		}
	}
	return "", ""
}
