// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/snowflake"
)

// A Snowflake Cortex Agent object:
//
//	agent:
//	  kind: cortex-agent
//	  name: SALES.PUBLIC.SALES_AGENT
//	  account: myorg-myaccount
//	  warehouse: COMPUTE_WH        # for right answers, and SQL the agent wrote but didn't run
//	  role: ANALYST
//	sources:
//	  - auto                       # the semantic views its Cortex Analyst tools use
//
// Sign-in, the warehouse and sources work as for Cortex Analyst (kind: cortex).
func init() {
	Register(config.KindCortexAgent, "Snowflake Cortex Agent", openCortexAgent)
}

// CortexAgentCostNote is what doctor and run say about Cortex Agents
// billing. The Snowflake docs (read 2026-12-10) say orchestration "is
// charged based on the tokens used", and that each tool adds its own cost.
const CortexAgentCostNote = "Each test is one Cortex Agent run. Snowflake bills the agent by the tokens it uses, and each tool on top: " +
	"Cortex Analyst by tokens, Cortex Search by index size and time, and warehouse time for the SQL it runs."

func openCortexAgent(ctx context.Context, cfg *config.Config) (*Conn, error) {
	name := firstSet(cfg.Agent.Name, cfg.Agent.String("agent"))
	if name == "" {
		return nil, &config.Error{What: "agent.name is missing", Fix: "set it to the agent object's full name, like SALES.PUBLIC.SALES_AGENT"}
	}
	ref, err := snowflake.ParseAgentRef(name)
	if err != nil {
		return nil, &config.Error{What: "agent.name " + err.Error(), Fix: "write the agent's full name, like SALES.PUBLIC.SALES_AGENT"}
	}
	var settings snowflake.Settings
	files, err := cortexSources(cfg, &settings, "a Cortex Agent")
	if err != nil {
		return nil, err
	}
	c, tokens, err := cortexClient(cfg)
	if err != nil {
		return nil, err
	}
	s := &snowflake.Session{C: c, S: settings}
	ag := &cortexAgentConn{s: s, ref: ref}
	return &Conn{
		Label:      "Snowflake Cortex Agent",
		Engine:     s.Engine(),
		ComputedBy: "Snowflake SQL on warehouse " + firstSet(c.Warehouse, "(the user's default)"),
		AskNote:    CortexAgentCostNote,
		LoadSources: func(ctx context.Context) ([]model.TruthSource, error) {
			if _, err := ag.describe(ctx); err != nil && settings.Auto {
				return nil, err
			}
			srcs, err := s.Build(ctx)
			if err != nil {
				var nt *snowflake.NothingToTest
				if errors.As(err, &nt) && len(files) > 0 {
					return files, nil
				}
				return nil, err
			}
			return append(srcs, files...), nil
		},
		Agent: func(ctx context.Context, _ []model.Test) (model.AgentClient, error) {
			info := model.AgentInfo{Kind: config.KindCortexAgent, Name: ref.String(), Platform: "Snowflake Cortex Agent", Location: c.Host}
			if _, err := ag.describe(ctx); err == nil {
				if srcs, err := s.Build(ctx); err == nil {
					for _, src := range srcs {
						if n, ok := src.(interface{ Name() string }); ok {
							info.Sources = append(info.Sources, n.Name())
						}
					}
				}
			}
			return &snowflake.CortexAgent{C: c, Ref: ref, Info: info}, nil
		},
		Explain: s.Explain,
		Doctor: func(ctx context.Context) []Check {
			return cortexDoctor(ctx, s, cfg.Auth.Method, tokens, func(ctx context.Context, role string, add func(Check)) bool {
				return ag.checks(ctx, role, add)
			})
		},
	}, nil
}

type cortexAgentConn struct {
	s   *snowflake.Session
	ref snowflake.AgentRef

	mu   sync.Mutex
	desc *snowflake.AgentDescription
	err  error
}

// describe reads the agent once. With auto on, its Cortex Analyst tools'
// semantic views become the sources.
func (a *cortexAgentConn) describe(ctx context.Context) (*snowflake.AgentDescription, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.desc != nil || a.err != nil {
		return a.desc, a.err
	}
	d, err := a.s.C.DescribeAgent(ctx, a.ref)
	if err != nil {
		if ctx.Err() == nil {
			a.err = err
		}
		return nil, err
	}
	a.desc = d
	// A run is safe to send again after a dropped connection only when
	// every tool is known and only reads.
	a.s.C.RunsRepeatable.Store(!d.SpecHidden && snowflake.RepeatableTools(d.Tools))
	if !a.s.S.Auto {
		return d, nil
	}
	if d.SpecHidden {
		a.err = &config.Error{What: "the agent's spec can't be read, so auto can't find its semantic views",
			Fix: "name them under sources:, like - semantic_view: SALES.PUBLIC.ORDERS_SV (a secure agent shows its spec only to its owner role)"}
		return nil, a.err
	}
	seen := map[string]bool{}
	var targets []snowflake.Target
	for _, t := range d.AnalystTargets() {
		k := strings.ToUpper(t.String())
		if !seen[k] {
			seen[k] = true
			targets = append(targets, t)
		}
	}
	if len(targets) > 0 {
		a.s.S.Target, a.s.S.MoreTargets = targets[0], targets[1:]
	}
	return d, nil
}

// checks is the agent part of doctor: roles, the agent and its tools.
func (a *cortexAgentConn) checks(ctx context.Context, role string, add func(Check)) bool {
	d, err := a.describe(ctx)
	var ce *config.Error
	switch {
	case errors.As(err, &ce):
		add(Check{Name: "Agent found", Warn: true, Detail: ce.What, Fix: ce.Fix})
	case err != nil && snowflake.Denied(err), err != nil && isNotFound(err):
		add(Check{Name: "Agent found", Code: "permission", Detail: ErrText(err),
			Why: "Countermark reads the agent to find its tools; the same grant lets you ask it.",
			Fix: "Ask an admin to run: GRANT USAGE ON AGENT " + a.ref.String() + " TO ROLE " + role})
		return false
	case err != nil:
		add(cortexAPICheck("Agent found", err, ""))
		return false
	}
	analyst := false
	if d != nil {
		var tools []string
		for _, t := range d.Tools {
			tools = append(tools, fmt.Sprintf("%s (%s)", t.Name, t.Type))
			if t.Type == "cortex_analyst_text_to_sql" {
				analyst = true
			}
		}
		detail := a.ref.String()
		switch {
		case d.SpecHidden:
			detail += ", its tools can't be read (a secure agent shows them only to its owner role)"
		case len(tools) == 0:
			detail += ", no tools"
		default:
			detail += ", tools: " + strings.Join(tools, ", ")
		}
		add(Check{Name: "Agent found", OK: true, Detail: detail, Note: CortexAgentCostNote})
		for _, t := range d.Tools {
			switch t.Type {
			case "cortex_analyst_text_to_sql":
				where := firstSet(t.SemanticView, t.SemanticModelFile)
				if t.Warehouse == "" {
					add(Check{Name: "Tool " + t.Name, Warn: true, Detail: where + ", no execution_environment warehouse",
						Why: "The docs don't say whether the agent runs Analyst's SQL without one. If it answers with SQL only, Countermark runs a single SELECT on your warehouse.",
						Fix: "Add a warehouse to the tool's execution_environment in the agent, or set agent.warehouse so Countermark can run the agent's SELECT."})
				} else {
					add(Check{Name: "Tool " + t.Name, OK: true, Detail: where + ", runs SQL on " + t.Warehouse})
				}
			case "cortex_search", "generic", "mcp", "web_search":
				add(Check{Name: "Tool " + t.Name, OK: true, Detail: t.Type + ": not checked; the agent's run warns if your role can't use it"})
			}
		}
	}
	q := "SELECT IS_DATABASE_ROLE_IN_SESSION('SNOWFLAKE.CORTEX_USER') AS a, IS_DATABASE_ROLE_IN_SESSION('SNOWFLAKE.CORTEX_AGENT_USER') AS b, " +
		"IS_DATABASE_ROLE_IN_SESSION('SNOWFLAKE.CORTEX_ANALYST_USER') AS c"
	t, err := a.s.C.Execute(ctx, q)
	has := func(i int) bool {
		return err == nil && len(t.Rows) == 1 && i < len(t.Rows[0]) && t.Rows[0][i].Text == "true"
	}
	switch {
	case err != nil:
		add(Check{Name: "Cortex Agents allowed", Warn: true, Detail: "can't check: " + ErrText(err)})
	case !has(0) && !has(1):
		add(Check{Name: "Cortex Agents allowed", Code: "permission", Detail: "the role has neither SNOWFLAKE.CORTEX_USER nor SNOWFLAKE.CORTEX_AGENT_USER",
			Why: "Cortex Agents answer only roles with one of them.", Fix: "Ask an admin to run: GRANT DATABASE ROLE SNOWFLAKE.CORTEX_AGENT_USER TO ROLE " + role})
	case analyst && !has(0) && !has(2):
		add(Check{Name: "Cortex Agents allowed", Code: "permission", Detail: "the role has SNOWFLAKE.CORTEX_AGENT_USER, which doesn't include Cortex Analyst",
			Why: "The agent has Cortex Analyst tools.", Fix: "Ask an admin to run: GRANT DATABASE ROLE SNOWFLAKE.CORTEX_ANALYST_USER TO ROLE " + role})
	default:
		add(Check{Name: "Cortex Agents allowed", OK: true, Detail: "the role has the Cortex database roles the agent needs"})
	}
	return true
}

func isNotFound(err error) bool {
	var ae *snowflake.APIError
	return errors.As(err, &ae) && ae.Status == 404
}
