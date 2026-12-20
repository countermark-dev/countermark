// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// server answers with plain JSON, drops the session once, and checks headers.
func server(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var inits atomic.Int32
	var dropped atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m message
		_ = json.NewDecoder(r.Body).Decode(&m)
		if r.Header.Get("X-Test") != "yes" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if m.Method != "initialize" {
			sid := r.Header.Get("Mcp-Session-Id")
			if sid != fmt.Sprintf("s%d", inits.Load()) || r.Header.Get("MCP-Protocol-Version") != ProtocolVersion {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if m.Method == "tools/call" && !dropped.Load() {
				dropped.Store(true)
				w.WriteHeader(http.StatusNotFound) // the session ended
				return
			}
		}
		var result any
		switch m.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", fmt.Sprintf("s%d", inits.Add(1)))
			result = map[string]any{"protocolVersion": ProtocolVersion, "serverInfo": map[string]any{"name": "fake", "version": "1"}, "instructions": "be nice"}
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/list":
			var p struct {
				Cursor string `json:"cursor"`
			}
			b, _ := json.Marshal(m.Params)
			_ = json.Unmarshal(b, &p)
			if p.Cursor == "" {
				result = map[string]any{"tools": []any{map[string]any{"name": "a", "inputSchema": map[string]any{"properties": map[string]any{"z": map[string]any{}, "q": map[string]any{}}, "required": []string{"q"}}}}, "nextCursor": "2"}
			} else {
				result = map[string]any{"tools": []any{map[string]any{"name": "b"}}}
			}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "one"}, map[string]any{"type": "image", "data": "x"}, map[string]any{"type": "text", "text": "two"}}}
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"Method not found"}}`, m.ID)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv, &inits
}

func TestClient(t *testing.T) {
	srv, inits := server(t)
	c := &Client{URL: srv.URL, Header: func(context.Context) (http.Header, error) { return http.Header{"X-Test": {"yes"}}, nil }}
	ctx := context.Background()
	info, err := c.Initialize(ctx)
	if err != nil || info.Name != "fake" || info.Instructions != "be nice" {
		t.Fatalf("%+v %v", info, err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) != 2 || tools[1].Name != "b" {
		t.Fatalf("%+v %v", tools, err)
	}
	if p := tools[0].Properties(); strings.Join(p, ",") != "q,z" {
		t.Fatalf("properties %v", p)
	}
	// The first call finds the session gone, starts a new one and retries.
	r, err := c.CallTool(ctx, "a", map[string]any{"q": "hi"})
	if err != nil || r.Text() != "one\n\ntwo" || inits.Load() != 2 {
		t.Fatalf("%+v %v inits %d", r, err, inits.Load())
	}
	_, err = c.request(ctx, "nope", nil)
	var re *RPCError
	if !errors.As(err, &re) || re.Code != -32601 {
		t.Fatalf("got %v", err)
	}
	c.Close(ctx)
}

func TestHTTPError(t *testing.T) {
	srv, _ := server(t)
	c := &Client{URL: srv.URL}
	_, err := c.Initialize(context.Background())
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 401 {
		t.Fatalf("got %v", err)
	}
}

func TestReadStream(t *testing.T) {
	stream := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n" +
		": a comment\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":7,\n" +
		"data: \"result\":{\"ok\":true}}\n\n"
	raw, err := readStream(strings.NewReader(stream), "7")
	if err != nil || string(raw) != `{"ok":true}` {
		t.Fatalf("%s %v", raw, err)
	}
	if _, err := readStream(strings.NewReader("data: {\"jsonrpc\":\"2.0\",\"id\":8,\"result\":{}}\n\n"), "7"); err == nil {
		t.Fatal("a response to another request was taken")
	}
}
