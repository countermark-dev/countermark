// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package netx

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// Transport is an http.RoundTripper that sends a request again when its
// connection fails, following Retry. It's for clients whose HTTP calls
// are made by someone else's code, like the MCP SDK. It retries only
// failures before an answer starts; a connection that drops while the
// body is being read is left to the caller.
type Transport struct {
	Base http.RoundTripper
	// Repeatable says whether this request, with this body, can be sent
	// twice without changing anything. Nil means never: only requests that
	// never reached the server are sent again.
	Repeatable func(r *http.Request, body []byte) bool
	// Sleep waits between tries. Nil means a real wait.
	Sleep func(ctx context.Context, d time.Duration) error
}

func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	var body []byte
	if r.Body != nil && r.Body != http.NoBody {
		b, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		body = b
	}
	repeatable := t.Repeatable != nil && t.Repeatable(r, body)
	for attempt := 0; ; attempt++ {
		req := r.Clone(r.Context())
		if body != nil {
			req.Body = io.NopCloser(bytes.NewReader(body))
			req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		}
		res, err := base.RoundTrip(req)
		if err == nil || attempt >= Retries || !Retry(r.Context(), err, repeatable) {
			return res, err
		}
		if err := sleep(r.Context(), t.Sleep, Backoff(attempt)); err != nil {
			return nil, err
		}
	}
}

func sleep(ctx context.Context, f func(context.Context, time.Duration) error, d time.Duration) error {
	if f != nil {
		return f(ctx, d)
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RepeatableMCP says an MCP message can be sent twice without changing
// anything: every method but tools/call, which runs the server's own code.
// Batches count as repeatable only if every message in them is.
func RepeatableMCP(r *http.Request, body []byte) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodDelete {
		return true
	}
	type msg struct {
		Method string `json:"method"`
	}
	var one msg
	if json.Unmarshal(body, &one) == nil {
		return one.Method != "tools/call"
	}
	var many []msg
	if json.Unmarshal(body, &many) != nil {
		return false
	}
	for _, m := range many {
		if m.Method == "tools/call" {
			return false
		}
	}
	return true
}
