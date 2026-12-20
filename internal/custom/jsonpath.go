// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package custom holds what the agent kinds for your own agents share:
// JSONPath for finding the answer in a reply, body templates, and reading
// JSON, NDJSON and server-sent event replies.
package custom

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Path is a small JSONPath: $, .key, ['key'], [n] (negative counts from the
// end), [*] and .* for every item. It's enough to point at a field in an
// agent's reply.
type Path struct {
	src   string
	steps []step
}

type step struct {
	key   string
	index int
	kind  byte // 'k' key, 'i' index, '*' every item
}

// ParsePath reads a JSONPath like $.answer.text or $.choices[0].message.content.
func ParsePath(s string) (*Path, error) {
	s = strings.TrimSpace(s)
	p := &Path{src: s}
	if s == "" {
		return nil, fmt.Errorf("the path is empty")
	}
	if s[0] != '$' {
		return nil, fmt.Errorf("%q should start with $, like $.answer", s)
	}
	i := 1
	for i < len(s) {
		switch s[i] {
		case '.':
			i++
			if i < len(s) && s[i] == '*' {
				p.steps = append(p.steps, step{kind: '*'})
				i++
				continue
			}
			j := i
			for j < len(s) && s[j] != '.' && s[j] != '[' {
				j++
			}
			if j == i {
				return nil, fmt.Errorf("%q has an empty name at character %d", s, i+1)
			}
			p.steps = append(p.steps, step{kind: 'k', key: s[i:j]})
			i = j
		case '[':
			j := strings.IndexByte(s[i:], ']')
			if j < 0 {
				return nil, fmt.Errorf("%q has a [ with no ]", s)
			}
			in := strings.TrimSpace(s[i+1 : i+j])
			i += j + 1
			switch {
			case in == "*":
				p.steps = append(p.steps, step{kind: '*'})
			case len(in) >= 2 && (in[0] == '\'' || in[0] == '"') && in[len(in)-1] == in[0]:
				p.steps = append(p.steps, step{kind: 'k', key: in[1 : len(in)-1]})
			default:
				n, err := strconv.Atoi(in)
				if err != nil {
					return nil, fmt.Errorf("%q has [%s]: use a number, * or a quoted name", s, in)
				}
				p.steps = append(p.steps, step{kind: 'i', index: n})
			}
		default:
			return nil, fmt.Errorf("%q has %q at character %d where . or [ should be", s, s[i], i+1)
		}
	}
	return p, nil
}

// String is the path as written.
func (p *Path) String() string { return p.src }

// Find returns every value the path points at, in order.
func (p *Path) Find(v any) []any {
	cur := []any{v}
	for _, st := range p.steps {
		var next []any
		for _, c := range cur {
			switch st.kind {
			case 'k':
				if m, ok := c.(map[string]any); ok {
					if x, ok := m[st.key]; ok {
						next = append(next, x)
					}
				}
			case 'i':
				if a, ok := c.([]any); ok {
					n := st.index
					if n < 0 {
						n += len(a)
					}
					if n >= 0 && n < len(a) {
						next = append(next, a[n])
					}
				}
			case '*':
				switch t := c.(type) {
				case []any:
					next = append(next, t...)
				case map[string]any:
					for _, k := range sortedKeys(t) {
						next = append(next, t[k])
					}
				}
			}
		}
		cur = next
	}
	return cur
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
