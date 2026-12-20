// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package custom

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// Stream modes say how a streamed answer is put together.
const (
	StreamAuto = "auto" // join pieces, unless the last one already holds the whole answer
	StreamJoin = "join" // join every piece, for token deltas
	StreamLast = "last" // the last piece, for a final event with the whole answer
)

// Pick finds the value a path points at in a reply. In a stream, every
// event is searched and the pieces are put together by mode. With no path,
// a text reply is the answer.
func Pick(events []Event, p *Path, mode string) (any, bool) {
	if p == nil {
		var parts []string
		for _, e := range events {
			if s, ok := e.Data.(string); ok {
				parts = append(parts, s)
			}
		}
		if len(parts) == 0 {
			return nil, false
		}
		return strings.Join(parts, ""), true
	}
	var found []any
	for _, e := range events {
		m := p.Find(e.Data)
		switch len(m) {
		case 0:
		case 1:
			found = append(found, m[0])
		default:
			if len(events) == 1 {
				found = append(found, m)
			} else {
				found = append(found, m...)
			}
		}
	}
	switch len(found) {
	case 0:
		return nil, false
	case 1:
		return found[0], true
	}
	strs := make([]string, 0, len(found))
	for _, f := range found {
		s, ok := f.(string)
		if !ok {
			return found[len(found)-1], true
		}
		strs = append(strs, s)
	}
	last := strs[len(strs)-1]
	switch mode {
	case StreamLast:
		return last, true
	case StreamJoin:
		return strings.Join(strs, ""), true
	}
	// A final event that repeats the whole text, or snapshots that grow.
	if last == strings.Join(strs[:len(strs)-1], "") {
		return last, true
	}
	growing := true
	for i := 1; i < len(strs); i++ {
		if !strings.HasPrefix(strs[i], strs[i-1]) {
			growing = false
			break
		}
	}
	if growing && strs[0] != "" {
		return last, true
	}
	return strings.Join(strs, ""), true
}

// Text turns a found value into reply text. A number also gives Numbers,
// and a list of numbers gives all of them.
func Text(v any) (string, []float64) {
	switch t := v.(type) {
	case nil:
		return "", nil
	case string:
		return t, nil
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), []float64{t}
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return t.String(), nil
		}
		return t.String(), []float64{f}
	case bool:
		return strconv.FormatBool(t), nil
	case []any:
		var nums []float64
		var parts []string
		for _, x := range t {
			s, n := Text(x)
			parts = append(parts, s)
			nums = append(nums, n...)
		}
		if len(nums) != len(t) {
			nums = nil
		}
		return strings.Join(parts, "\n"), nums
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v), nil
	}
	return string(b), nil
}

// Reply builds a reply from the events, the answer path and an optional
// query path.
func Reply(events []Event, answer, query *Path, mode, dialect string) (*model.Reply, error) {
	v, ok := Pick(events, answer, mode)
	if !ok {
		if answer == nil {
			return nil, fmt.Errorf("the reply is JSON, so set answer: to the JSONPath of the answer text, like $.answer")
		}
		return nil, fmt.Errorf("the reply has nothing at %s", answer)
	}
	text, nums := Text(v)
	r := &model.Reply{Text: text, Numbers: nums}
	if query != nil {
		if q, ok := Pick(events, query, StreamJoin); ok {
			if r.Query, _ = Text(q); r.Query != "" {
				r.Dialect = dialect
			}
		}
	}
	return r, nil
}

// Snippet is the start of a reply for an error message.
func Snippet(events []Event) string {
	if len(events) == 0 {
		return "(empty)"
	}
	s, _ := Text(events[0].Data)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
