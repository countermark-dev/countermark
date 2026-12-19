// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package custom

import (
	"strings"
	"testing"
)

func TestPath(t *testing.T) {
	doc := map[string]any{
		"answer":  map[string]any{"text": "42"},
		"choices": []any{map[string]any{"message": map[string]any{"content": "a"}}, map[string]any{"message": map[string]any{"content": "b"}}},
		"odd key": 1.5,
	}
	cases := map[string][]any{
		"$.answer.text":                 {"42"},
		"$['answer'][\"text\"]":         {"42"},
		"$.choices[0].message.content":  {"a"},
		"$.choices[-1].message.content": {"b"},
		"$.choices[*].message.content":  {"a", "b"},
		"$['odd key']":                  {1.5},
		"$.missing":                     nil,
		"$.choices[9]":                  nil,
	}
	for src, want := range cases {
		p, err := ParsePath(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		got := p.Find(doc)
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", src, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%s: got %v, want %v", src, got, want)
			}
		}
	}
	for _, bad := range []string{"", "answer", "$.", "$[x]", "$[0", "$a"} {
		if _, err := ParsePath(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestBody(t *testing.T) {
	t.Setenv("CM_TEST_USER", "ann")
	q := `What was "revenue" in 2024?`
	b, ct, err := Body(map[string]any{"question": "{{question}}", "user": "${CM_TEST_USER}", "opts": []any{"x", "Q: {{question}}"}, "n": 3}, q)
	if err != nil {
		t.Fatal(err)
	}
	if ct != "application/json" || !strings.Contains(string(b), `"question":"What was \"revenue\" in 2024?"`) || !strings.Contains(string(b), `"user":"ann"`) ||
		!strings.Contains(string(b), `"n":3`) {
		t.Errorf("map body: %s %s", ct, b)
	}
	b, ct, err = Body(`{"input": "{{question}}"}`, q)
	if err != nil || ct != "application/json" || string(b) != `{"input": "What was \"revenue\" in 2024?"}` {
		t.Errorf("JSON string body: %s %s %v", ct, b, err)
	}
	b, ct, err = Body("ask: {{question}}", "hi")
	if err != nil || !strings.HasPrefix(ct, "text/plain") || string(b) != "ask: hi" {
		t.Errorf("text body: %s %s %v", ct, b, err)
	}
	b, _, _ = Body(nil, "hi")
	if string(b) != `{"question":"hi"}` {
		t.Errorf("default body: %s", b)
	}
	if _, _, err := Body(map[string]any{"k": "${CM_TEST_NOT_SET_ANYWHERE}"}, "hi"); err == nil {
		t.Error("a missing variable should be an error")
	}
}

func TestRead(t *testing.T) {
	sse := "event: message\ndata: {\"delta\":\"Rev\"}\n\n: keep-alive\n\ndata: {\"delta\":\"enue was \"}\n\ndata: {\"delta\":\"12.\"}\ndata: \n\ndata: [DONE]\n\n"
	ev, err := Read(strings.NewReader(sse), "text/event-stream; charset=utf-8")
	if err != nil || len(ev) != 3 {
		t.Fatalf("sse: %v %v", ev, err)
	}
	if ev[0].Name != "message" || ev[1].Name != "" {
		t.Errorf("event names: %q %q", ev[0].Name, ev[1].Name)
	}
	if m, ok := ev[2].Data.(map[string]any); !ok || m["delta"] != "12." {
		t.Errorf("two data lines are one event: %#v", ev[2].Data)
	}
	ev, err = Read(strings.NewReader("{\"a\":1}\n{\"a\":2}\n"), "application/x-ndjson")
	if err != nil || len(ev) != 2 {
		t.Fatalf("ndjson: %v %v", ev, err)
	}
	ev, err = Read(strings.NewReader("{\"a\":1}\n{\"a\":2}\n"), "application/json")
	if err != nil || len(ev) != 2 {
		t.Fatalf("ndjson sent as json: %v %v", ev, err)
	}
	ev, err = Read(strings.NewReader("Revenue was 12."), "text/plain")
	if err != nil || len(ev) != 1 || ev[0].Data != "Revenue was 12." {
		t.Fatalf("text: %v %v", ev, err)
	}
	if _, err := Read(strings.NewReader("<html>"), "application/json"); err == nil {
		t.Error("bad JSON should be an error")
	}
}

func TestPick(t *testing.T) {
	p, _ := ParsePath("$.delta")
	evs := func(s ...string) []Event {
		var out []Event
		for _, x := range s {
			out = append(out, Event{Data: map[string]any{"delta": x}})
		}
		return out
	}
	cases := []struct {
		ev   []Event
		mode string
		want string
	}{
		{evs("Rev", "enue ", "12"), StreamAuto, "Revenue 12"},
		{evs("Rev", "enue ", "Revenue "), StreamAuto, "Revenue "},
		{evs("Rev", "Reven", "Revenue 12"), StreamAuto, "Revenue 12"},
		{evs("Rev", "Reven", "Revenue 12"), StreamJoin, "RevRevenRevenue 12"},
		{evs("a", "b"), StreamLast, "b"},
		{evs("only"), StreamAuto, "only"},
	}
	for _, c := range cases {
		v, ok := Pick(c.ev, p, c.mode)
		if !ok || v != c.want {
			t.Errorf("%v %s: got %v", c.ev, c.mode, v)
		}
	}
	if _, ok := Pick([]Event{{Data: map[string]any{"x": 1.0}}}, p, ""); ok {
		t.Error("nothing at the path should be not found")
	}
	v, ok := Pick([]Event{{Data: "plain"}, {Data: " text"}}, nil, "")
	if !ok || v != "plain text" {
		t.Errorf("text without a path: %v", v)
	}
}

func TestReply(t *testing.T) {
	a, _ := ParsePath("$.answer")
	q, _ := ParsePath("$.debug.sql")
	r, err := Reply([]Event{{Data: map[string]any{"answer": 1234.5, "debug": map[string]any{"sql": "SELECT 1"}}}}, a, q, "", "sql")
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "1234.5" || len(r.Numbers) != 1 || r.Numbers[0] != 1234.5 || r.Query != "SELECT 1" || r.Dialect != "sql" {
		t.Errorf("reply: %+v", r)
	}
	if _, err := Reply([]Event{{Data: map[string]any{"x": 1.0}}}, a, nil, "", ""); err == nil || !strings.Contains(err.Error(), "$.answer") {
		t.Errorf("missing answer: %v", err)
	}
	if _, err := Reply([]Event{{Data: map[string]any{"x": 1.0}}}, nil, nil, "", ""); err == nil || !strings.Contains(err.Error(), "answer:") {
		t.Errorf("JSON with no path: %v", err)
	}
}
