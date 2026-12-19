// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package snowflake

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// Target is what Cortex Analyst answers from: a semantic view, or a
// semantic model YAML file on a stage.
type Target struct {
	View string // DB.SCHEMA.VIEW
	File string // @DB.SCHEMA.STAGE/path/model.yaml
}

// ParseTarget reads agent.name: a stage path starts with @.
func ParseTarget(s string) Target {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "@") {
		return Target{File: s}
	}
	return Target{View: s}
}

func (t Target) String() string {
	if t.File != "" {
		return t.File
	}
	return t.View
}

// AnalystReply is what Cortex Analyst says to one question.
type AnalystReply struct {
	RequestID   string
	Text        string
	SQL         string
	Suggestions []string
	// VerifiedQuery names the verified query it used, if any.
	VerifiedQuery string
	Warnings      []string
}

type analystContent struct {
	Type        string   `json:"type"`
	Text        string   `json:"text"`
	Statement   string   `json:"statement"`
	Suggestions []string `json:"suggestions"`
	Confidence  *struct {
		VerifiedQueryUsed *struct {
			Name     string `json:"name"`
			Question string `json:"question"`
		} `json:"verified_query_used"`
	} `json:"confidence"`
}

// Ask sends one question, with no earlier turns, to Cortex Analyst. It
// doesn't stream: Countermark needs the whole answer before it can score
// it. Analyst writes SQL but doesn't run it.
func (c *Client) Ask(ctx context.Context, target Target, question string) (*AnalystReply, error) {
	body := map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": question}}}},
		"stream":   false,
	}
	switch {
	case target.View != "":
		body["semantic_view"] = target.View
	case target.File != "":
		body["semantic_model_file"] = target.File
	default:
		return nil, errors.New("no semantic view or model file to ask")
	}
	var r struct {
		RequestID string `json:"request_id"`
		Message   struct {
			Role    string           `json:"role"`
			Content []analystContent `json:"content"`
		} `json:"message"`
		Warnings []struct {
			Message string `json:"message"`
		} `json:"warnings"`
	}
	if _, err := c.call(ctx, http.MethodPost, "/api/v2/cortex/analyst/message", nil, body, &r); err != nil {
		return nil, err
	}
	out := &AnalystReply{RequestID: r.RequestID}
	var text []string
	for _, ct := range r.Message.Content {
		switch ct.Type {
		case "text":
			text = append(text, ct.Text)
		case "sql":
			out.SQL = ct.Statement
			if ct.Confidence != nil && ct.Confidence.VerifiedQueryUsed != nil {
				out.VerifiedQuery = ct.Confidence.VerifiedQueryUsed.Name
			}
		case "suggestion", "suggestions":
			out.Suggestions = append(out.Suggestions, ct.Suggestions...)
		}
	}
	out.Text = strings.TrimSpace(strings.Join(text, "\n\n"))
	for _, w := range r.Warnings {
		out.Warnings = append(out.Warnings, w.Message)
	}
	return out, nil
}
