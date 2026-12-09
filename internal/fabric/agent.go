package fabric

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/mcp"
	"github.com/countermark-dev/countermark/internal/model"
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
	m := &mcp.Client{URL: c.MCPURL(ws, agentID), HTTP: c.HTTP, Name: "countermark", Version: version,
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
		return nil, err
	}
	text := r.Text()
	if r.IsError {
		if text == "" {
			text = "the data agent returned an error with no text"
		}
		return nil, errors.New(text)
	}
	rep := &model.Reply{Text: text}
	rep.Query, rep.Dialect = QueryFromText(text)
	return rep, nil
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
