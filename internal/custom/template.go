// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package custom

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/countermark-dev/countermark/internal/config"
)

// Placeholder is where the question goes in a body template.
const Placeholder = "{{question}}"

// Body fills a body template with the question. A map or list from YAML
// becomes JSON, with {{question}} replaced in every string. A string is sent
// as it is: if it looks like JSON, the question is escaped for a JSON string.
// No template sends {"question": "..."}. ${ENV} references are expanded.
func Body(tmpl any, question string) ([]byte, string, error) {
	if tmpl == nil {
		b, err := json.Marshal(map[string]string{"question": question})
		return b, "application/json", err
	}
	if s, ok := tmpl.(string); ok {
		t := strings.TrimSpace(s)
		x, err := config.Expand(s)
		if err != nil {
			return nil, "", fmt.Errorf("body: %w", err)
		}
		if strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
			q, _ := json.Marshal(question)
			x = strings.ReplaceAll(x, Placeholder, string(q[1:len(q)-1]))
			if !json.Valid([]byte(x)) {
				return nil, "", fmt.Errorf("body isn't valid JSON once the question is in it")
			}
			return []byte(x), "application/json", nil
		}
		return []byte(strings.ReplaceAll(x, Placeholder, question)), "text/plain; charset=utf-8", nil
	}
	v, err := fill(tmpl, question)
	if err != nil {
		return nil, "", fmt.Errorf("body: %w", err)
	}
	b, err := json.Marshal(v)
	return b, "application/json", err
}

// Fill replaces {{question}} in every string of a YAML value, and expands
// ${ENV}. Strings that are only {{question}} become the question.
func Fill(tmpl any, question string) (any, error) { return fill(tmpl, question) }

func fill(v any, q string) (any, error) {
	switch t := v.(type) {
	case string:
		x, err := config.Expand(t)
		if err != nil {
			return nil, err
		}
		return strings.ReplaceAll(x, Placeholder, q), nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			x, err := fill(vv, q)
			if err != nil {
				return nil, err
			}
			out[k] = x
		}
		return out, nil
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			x, err := fill(vv, q)
			if err != nil {
				return nil, err
			}
			out[fmt.Sprint(k)] = x
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			x, err := fill(vv, q)
			if err != nil {
				return nil, err
			}
			out[i] = x
		}
		return out, nil
	}
	return v, nil
}

// HasPlaceholder reports whether a template puts the question anywhere.
func HasPlaceholder(tmpl any) bool {
	if tmpl == nil {
		return true
	}
	b, _ := json.Marshal(tmpl)
	if s, ok := tmpl.(string); ok {
		b = []byte(s)
	}
	return strings.Contains(string(b), Placeholder)
}

// Headers expands ${ENV} in header values from YAML.
func Headers(m map[string]any) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range m {
		x, err := config.Expand(fmt.Sprint(v))
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", k, err)
		}
		out[k] = x
	}
	return out, nil
}
