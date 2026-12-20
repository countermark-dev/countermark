// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package snowflake

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/countermark-dev/countermark/internal/engines/sfsql"
	"github.com/countermark-dev/countermark/internal/model"
)

// Cortex Agents, from the Snowflake docs (read 2026-12-10):
//
//   - Run an agent object: POST /api/v2/databases/{db}/schemas/{schema}/agents/{name}:run
//     with messages [{role: user, content: [{type: text, text}]}]. With
//     "stream": false and Accept: application/json, the body is the same
//     object as the final `response` event: role, content, warnings, metadata.
//   - content items: text {text}, thinking {thinking: {text}}, tool_use
//     {tool_use: {name, type, input}}, tool_result {tool_result: {name, type,
//     status, content: [{type: json, json: {sql, query_id, result_set}}]}}.
//     The docs' example runs the SQL itself (a system_execute_sql tool use
//     with a result_set), then answers in text.
//   - Describe: GET /api/v2/databases/{db}/schemas/{schema}/agents/{name}
//     returns agent_spec, a JSON string with tools and tool_resources.
//   - Without thread_id, a run doesn't carry an earlier conversation.
//   - Calling needs SNOWFLAKE.CORTEX_USER or SNOWFLAKE.CORTEX_AGENT_USER,
//     USAGE on the agent, and the privileges of each tool;
//     CORTEX_AGENT_USER doesn't include Cortex Analyst.
//   - 1,000 requests a minute per account by default; 429 above that.
//     Requests time out after 15 minutes.

// AgentRef names an agent object: DATABASE.SCHEMA.AGENT.
type AgentRef struct {
	Database, Schema, Name string
}

// ParseAgentRef reads DB.SCHEMA.AGENT, with "quoted" parts kept as written.
func ParseAgentRef(s string) (AgentRef, error) {
	parts := sfsql.SplitName(strings.TrimSpace(s))
	if len(parts) != 3 {
		return AgentRef{}, fmt.Errorf("%q isn't DATABASE.SCHEMA.AGENT", s)
	}
	r := AgentRef{}
	for i, p := range parts {
		u := sfsql.Unquote(p)
		if !strings.HasPrefix(p, `"`) {
			u = strings.ToUpper(u)
		}
		switch i {
		case 0:
			r.Database = u
		case 1:
			r.Schema = u
		case 2:
			r.Name = u
		}
	}
	return r, nil
}

func (r AgentRef) String() string { return r.Database + "." + r.Schema + "." + r.Name }

func (r AgentRef) path() string {
	return "/api/v2/databases/" + url.PathEscape(r.Database) + "/schemas/" + url.PathEscape(r.Schema) + "/agents/" + url.PathEscape(r.Name)
}

// AgentSpec is the part of an agent's specification Countermark reads.
type AgentSpec struct {
	Tools []struct {
		ToolSpec struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"tool_spec"`
	} `json:"tools"`
	ToolResources map[string]map[string]any `json:"tool_resources"`
}

// AgentTool is one of an agent's tools.
type AgentTool struct {
	Name, Type string
	// For cortex_analyst_text_to_sql: the semantic view or model file, and
	// the warehouse it runs SQL on, if set.
	SemanticView, SemanticModelFile, Warehouse string
}

// AnalystTargets are the semantic views and model files the agent's
// Cortex Analyst tools use.
func (d *AgentDescription) AnalystTargets() []Target {
	var out []Target
	for _, t := range d.Tools {
		switch {
		case t.SemanticView != "":
			out = append(out, Target{View: t.SemanticView})
		case t.SemanticModelFile != "":
			out = append(out, Target{File: t.SemanticModelFile})
		}
	}
	return out
}

// AgentDescription is what describing an agent returns.
type AgentDescription struct {
	Name  string
	Tools []AgentTool
	// SpecHidden is set when the spec isn't readable, as for a secure agent
	// whose owner role isn't active.
	SpecHidden bool
}

// DescribeAgent reads an agent object and its tools.
func (c *Client) DescribeAgent(ctx context.Context, ref AgentRef) (*AgentDescription, error) {
	var raw struct {
		Name      string `json:"name"`
		AgentSpec string `json:"agent_spec"`
	}
	if _, err := c.call(ctx, http.MethodGet, ref.path(), nil, nil, &raw); err != nil {
		return nil, err
	}
	d := &AgentDescription{Name: raw.Name}
	if strings.TrimSpace(raw.AgentSpec) == "" {
		d.SpecHidden = true
		return d, nil
	}
	var spec AgentSpec
	if err := json.Unmarshal([]byte(raw.AgentSpec), &spec); err != nil {
		return nil, fmt.Errorf("can't read the agent's spec: %w", err)
	}
	for _, t := range spec.Tools {
		at := AgentTool{Name: t.ToolSpec.Name, Type: t.ToolSpec.Type}
		res := spec.ToolResources[at.Name]
		str := func(k string) string { s, _ := res[k].(string); return s }
		at.SemanticView, at.SemanticModelFile = str("semantic_view"), str("semantic_model_file")
		if env, ok := res["execution_environment"].(map[string]any); ok {
			at.Warehouse, _ = env["warehouse"].(string)
		}
		d.Tools = append(d.Tools, at)
	}
	return d, nil
}

// readOnlyTools are the agent tool types that only read: Cortex Analyst
// runs the SELECT it writes, and Cortex Search searches. Custom ("generic")
// tools run stored procedures or functions, which may write, so they
// aren't here.
var readOnlyTools = map[string]bool{"cortex_analyst_text_to_sql": true, "cortex_search": true, "data_to_chart": true}

// RepeatableTools reports whether every tool only reads, so running the
// agent twice on the same question changes nothing. No tools counts.
func RepeatableTools(tools []AgentTool) bool {
	for _, t := range tools {
		if !readOnlyTools[t.Type] {
			return false
		}
	}
	return true
}

// AgentRun is one answer from an agent.
type AgentRun struct {
	Text string
	// SQL is the last query its tools wrote or ran.
	SQL string
	// Ran says the agent ran SQL itself (a tool result had a result set).
	Ran      bool
	Tools    []string // the tools it used, in order
	Warnings []string
}

type agentContent struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	ToolUse *struct {
		Name  string         `json:"name"`
		Type  string         `json:"type"`
		Input map[string]any `json:"input"`
	} `json:"tool_use"`
	ToolResult *struct {
		Name    string `json:"name"`
		Type    string `json:"type"`
		Status  string `json:"status"`
		Content []struct {
			Type string         `json:"type"`
			JSON map[string]any `json:"json"`
		} `json:"content"`
	} `json:"tool_result"`
}

// RunAgent asks an agent one question, with no thread, and waits for the
// whole answer.
func (c *Client) RunAgent(ctx context.Context, ref AgentRef, question string) (*AgentRun, error) {
	body := map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": question}}}},
		"stream":   false,
	}
	var raw struct {
		Content  []agentContent `json:"content"`
		Warnings []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"warnings"`
	}
	if _, err := c.call(ctx, http.MethodPost, ref.path()+":run", nil, body, &raw); err != nil {
		return nil, err
	}
	out := &AgentRun{}
	var texts []string
	for _, it := range raw.Content {
		switch it.Type {
		case "text":
			if strings.TrimSpace(it.Text) != "" {
				texts = append(texts, it.Text)
			}
		case "tool_use":
			if it.ToolUse == nil {
				continue
			}
			out.Tools = append(out.Tools, it.ToolUse.Name)
			if s, ok := it.ToolUse.Input["sql"].(string); ok && s != "" {
				out.SQL = s
			}
		case "tool_result":
			if it.ToolResult == nil {
				continue
			}
			for _, c := range it.ToolResult.Content {
				if s, ok := c.JSON["sql"].(string); ok && s != "" {
					out.SQL = s
				}
				if _, ok := c.JSON["result_set"]; ok {
					out.Ran = true
				}
			}
		}
	}
	out.Text = strings.Join(texts, "\n")
	for _, w := range raw.Warnings {
		out.Warnings = append(out.Warnings, w.Message)
	}
	return out, nil
}

// CortexAgent asks a Cortex Agent one question at a time. The score is
// taken from its final answer, as the person asking would see it. The SQL
// its tools wrote is kept to explain failures. Only when it wrote SQL and
// answered nothing is the SQL run, by the same rule as Cortex Analyst's.
type CortexAgent struct {
	C    *Client
	Ref  AgentRef
	Info model.AgentInfo
}

// Describe says what the agent is.
func (a *CortexAgent) Describe(context.Context) (*model.AgentInfo, error) { return &a.Info, nil }

// Ask asks one question with no thread.
func (a *CortexAgent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	run, err := a.C.RunAgent(ctx, a.Ref, question)
	if err != nil {
		return nil, err
	}
	r := &model.Reply{Text: run.Text, Query: run.SQL}
	if run.SQL != "" {
		r.Dialect = "snowflake-sql"
	}
	if strings.TrimSpace(run.Text) != "" {
		return r, nil
	}
	if run.SQL != "" && !run.Ran {
		r.Text = "The agent wrote SQL but gave no answer."
		return a.C.answerWithSQL(ctx, r, run.SQL)
	}
	r.Text = "The agent gave no answer."
	if len(run.Warnings) > 0 {
		r.Text += " Snowflake warned: " + strings.Join(run.Warnings, "; ")
	}
	return r, nil
}
