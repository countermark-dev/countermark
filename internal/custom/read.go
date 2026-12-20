// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package custom

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"strings"
)

// Event is one part of a reply: the whole JSON body, one NDJSON line, or one
// server-sent event.
type Event struct {
	Name string // the SSE event name, if any
	Data any    // decoded JSON, or a string when it isn't JSON
}

// MaxReply is the most of a reply that's read.
const MaxReply = 16 << 20

// Read reads a reply by its content type: server-sent events, NDJSON, JSON or
// plain text. A stream is read to its end, so the full answer is there.
func Read(r io.Reader, contentType string) ([]Event, error) {
	mt, _, _ := mime.ParseMediaType(contentType)
	r = io.LimitReader(r, MaxReply)
	switch mt {
	case "text/event-stream":
		return readSSE(r)
	case "application/x-ndjson", "application/jsonl", "application/jsonlines", "application/json-seq":
		return readLines(r)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil
	}
	var v any
	if err := json.Unmarshal(b, &v); err == nil {
		return []Event{{Data: v}}, nil
	}
	if mt == "application/json" {
		// Some servers send NDJSON as application/json.
		if ev, err := readLines(bytes.NewReader(b)); err == nil && len(ev) > 1 {
			return ev, nil
		}
		return nil, &NotJSON{}
	}
	return []Event{{Data: string(b)}}, nil
}

// NotJSON is a reply that should be JSON and isn't, often because it was
// cut short.
type NotJSON struct {
	Line string // the line that isn't, for NDJSON
}

func (e *NotJSON) Error() string {
	if e.Line != "" {
		return fmt.Sprintf("a line of the reply isn't JSON: %.80s", e.Line)
	}
	return "the reply says it's JSON but isn't"
}

func readLines(r io.Reader) ([]Event, error) {
	var out []Event
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), MaxReply)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\x1e"))
		if line == "" {
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			return nil, &NotJSON{Line: line}
		}
		out = append(out, Event{Data: v})
	}
	return out, sc.Err()
}

func readSSE(r io.Reader) ([]Event, error) {
	var out []Event
	var name string
	var data []string
	flush := func() {
		if len(data) == 0 {
			name = ""
			return
		}
		s, n := strings.Join(data, "\n"), name
		data, name = nil, ""
		if strings.TrimSpace(s) == "[DONE]" {
			return
		}
		ev := Event{Name: n, Data: s}
		var v any
		if json.Unmarshal([]byte(s), &v) == nil {
			ev.Data = v
		}
		out = append(out, ev)
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), MaxReply)
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			// An event line with data pending (no blank line between) starts a new event.
			if len(data) > 0 {
				flush()
			}
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	flush()
	return out, sc.Err()
}
