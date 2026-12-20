// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package foundry

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestResponseText(t *testing.T) {
	var r Response
	_ = json.Unmarshal([]byte(`{"status":"completed","output":[
		{"type":"mcp_call","server_label":"warehouse","name":"run","arguments":"{\"sql\":\"SELECT 1\"}","output":"1"},
		{"type":"code_interpreter_call","code":"print(a | b)"},
		{"type":"azure_ai_search_call","call_id":"c","arguments":"{\"query\":\"revenue in Canada\"}"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Revenue was 12."},{"type":"refusal","refusal":"no"}]},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"That's all."}]}
	]}`), &r)
	if got := r.Text(); got != "Revenue was 12.\nThat's all." {
		t.Errorf("text: %q", got)
	}
	tc := r.ToolCalls()
	if len(tc) != 3 || tc[0].Name != "run" || tc[0].Query != "SELECT 1" || tc[1].Query != "print(a | b)" || tc[1].Dialect != "python" || tc[2].Query != "" {
		t.Errorf("tool calls: %+v", tc)
	}
	r.OutputText = "From output_text."
	if r.Text() != "From output_text." {
		t.Errorf("output_text wins: %q", r.Text())
	}
}

func TestDialect(t *testing.T) {
	for q, want := range map[string]string{
		"SELECT 1":                      "sql",
		"  with x as (select 1) select": "sql",
		"EVALUATE ROW(\"a\", 1)":        "dax",
		"Sales | summarize sum(Amount)": "kql",
		"print(2)":                      "",
	} {
		if got := Dialect(q); got != want {
			t.Errorf("%q: %q, want %q", q, got, want)
		}
	}
}

func TestNormalizeEndpoint(t *testing.T) {
	if got, err := NormalizeEndpoint(" https://r.services.ai.azure.com/api/projects/p/ "); err != nil || got != "https://r.services.ai.azure.com/api/projects/p" {
		t.Errorf("%q %v", got, err)
	}
	for _, bad := range []string{"http://r/api/projects/p", "https://r.services.ai.azure.com", "not a url"} {
		if _, err := NormalizeEndpoint(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestStoreRefused(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&APIError{Status: 400, Param: "store"}, true},
		{&APIError{Status: 400, Message: "Unsupported parameter: 'store' isn't supported."}, true},
		{&APIError{Status: 400, Message: "Can't restore the session."}, false},
		{&APIError{Status: 404, Param: "store"}, false},
		{errors.New("store"), false},
	} {
		if got := storeRefused(c.err); got != c.want {
			t.Errorf("%v: got %v", c.err, got)
		}
	}
}
