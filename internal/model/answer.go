// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package model

import (
	"encoding/json"
	"fmt"
	"strconv"

	"gopkg.in/yaml.v3"
)

// MarshalYAML writes a number as a plain scalar and a list as a sequence,
// so the test file reads `expected: 4812336.52` and `expected: 2699`. No tag:
// with !!float, a whole number came out as `!!float 2699`.
func (a Answer) MarshalYAML() (any, error) {
	switch {
	case a.Num != nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: FormatPlain(*a.Num)}, nil
	case len(a.List) > 0:
		return a.List, nil
	default:
		return nil, nil
	}
}

// UnmarshalYAML reads a number, a numeric string or a list of names.
func (a *Answer) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" || n.Value == "" {
			*a = Answer{}
			return nil
		}
		v, err := strconv.ParseFloat(n.Value, 64)
		if err != nil {
			return fmt.Errorf("line %d: expected must be a number or a list, got %q", n.Line, n.Value)
		}
		a.Num = &v
		return nil
	case yaml.SequenceNode:
		var list []string
		if err := n.Decode(&list); err != nil {
			return fmt.Errorf("line %d: expected list must hold plain values: %w", n.Line, err)
		}
		a.List = list
		return nil
	default:
		return fmt.Errorf("line %d: expected must be a number or a list", n.Line)
	}
}

// MarshalJSON writes a number or a list.
func (a Answer) MarshalJSON() ([]byte, error) {
	switch {
	case a.Num != nil:
		return json.Marshal(*a.Num)
	case len(a.List) > 0:
		return json.Marshal(a.List)
	default:
		return []byte("null"), nil
	}
}

// UnmarshalJSON reads a number or a list.
func (a *Answer) UnmarshalJSON(b []byte) error {
	*a = Answer{}
	if string(b) == "null" {
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err == nil {
		a.Num = &v
		return nil
	}
	return json.Unmarshal(b, &a.List)
}

// FormatPlain prints a number with no exponent and no trailing zeros.
func FormatPlain(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
