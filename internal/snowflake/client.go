// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package snowflake talks to a Snowflake account: the SQL API, the Cortex
// Analyst REST API, and semantic views. Request and answer shapes follow
// the official docs at docs.snowflake.com (SQL API reference, Cortex
// Analyst REST API, semantic view YAML specification).
package snowflake

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/countermark-dev/countermark/internal/netx"
)

// Token types for the X-Snowflake-Authorization-Token-Type header.
const (
	TypeKeyPair = "KEYPAIR_JWT"
	TypePAT     = "PROGRAMMATIC_ACCESS_TOKEN"
	TypeOAuth   = "OAUTH"
)

// Tokens gives a bearer token and its type.
type Tokens interface {
	Token(ctx context.Context) (token, kind string, err error)
}

// UserAgent is sent with every request; the SQL API needs one.
var UserAgent = "countermark/dev"

// Client calls one account.
type Client struct {
	Host   string // https://myorg-myaccount.snowflakecomputing.com
	HTTP   *http.Client
	Tokens Tokens
	// Warehouse and Role are sent with each statement. Empty means the
	// user's defaults.
	Warehouse, Role string
	// Sleep waits; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// RunsRepeatable says an agent run can be sent twice without changing
	// anything, because every tool of the agent only reads
	// (RepeatableTools). Then a run whose connection drops is sent again.
	RunsRepeatable atomic.Bool
	// Retries is how many times a throttled or failed call is retried.
	Retries int
}

// NewClient returns a client for host.
func NewClient(host string, tokens Tokens) *Client {
	return &Client{Host: strings.TrimRight(host, "/"), Tokens: tokens, Retries: 6}
}

// APIError is an error answer from a REST endpoint: {"code": "390144",
// "message": "..."}.
type APIError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Message)
	if i := strings.Index(msg, "\n"); i > 0 {
		msg = msg[:i]
	}
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code != "" {
		return fmt.Sprintf("%s (%d, code %s)", msg, e.Status, e.Code)
	}
	return fmt.Sprintf("%s (%d)", msg, e.Status)
}

// AccountFix is the fix for an account that doesn't answer as Snowflake.
const AccountFix = "Check agent.account (like myorg-myaccount)."

// Denied reports whether err is a missing permission.
func Denied(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusForbidden {
		return true
	}
	var se *SQLError
	return errors.As(err, &se) && se.PermissionDenied()
}

// Unauthenticated reports whether the token was refused.
func Unauthenticated(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
}

// Throttled reports whether Snowflake said to slow down.
func Throttled(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 3 * time.Minute}
}

// newRequestID makes the UUID the SQL API uses to tell a retry from a new
// statement.
func newRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// jitter waits a random time up to d, as the SQL API docs advise for 429
// and 503 answers.
func jitter(d time.Duration) time.Duration {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(d/2)+1))
	if err != nil {
		return d
	}
	return d/2 + time.Duration(n.Int64())
}

// call sends one request and decodes the answer into out, returning the
// HTTP status. It retries 429, 500, 502, 503 and 504, waiting for
// Retry-After when it's given and backing off otherwise, up to a minute.
// A retried statement keeps its requestId and adds retry=true, so it isn't
// run twice.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, body, out any) (int, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, err
		}
	}
	// Every call reads or cancels, except an agent run (":run"): an agent's
	// custom tools can run stored procedures. That is sent again after a
	// dropped connection only when RunsRepeatable says the agent's tools
	// only read, or when it never reached Snowflake. See netx.
	repeatable := !strings.HasSuffix(path, ":run") || c.RunsRepeatable.Load()
	wait := time.Second
	for attempt := 0; ; attempt++ {
		u := c.Host + path
		if len(query) > 0 {
			u += "?" + query.Encode()
		}
		tok, kind, err := c.Tokens.Token(ctx)
		if err != nil {
			return 0, err
		}
		var rd io.Reader
		if payload != nil {
			rd = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if kind != "" {
			req.Header.Set("X-Snowflake-Authorization-Token-Type", kind)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", UserAgent)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.httpClient().Do(req)
		var b []byte
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(res.Body, 64<<20))
			_ = res.Body.Close()
		}
		if err != nil {
			if attempt < netx.Retries && netx.Retry(ctx, err, repeatable) {
				if err := c.sleep(ctx, netx.Backoff(attempt)); err != nil {
					return 0, err
				}
				continue
			}
			if netx.CutOff(err) {
				return 0, netx.Plain("Snowflake", err)
			}
			if p := netx.Explain(err, netx.Target{URL: c.Host, Setting: "agent.account"}); p != nil {
				if p.Kind == netx.NoHost {
					p.Fix = AccountFix
				}
				return 0, p
			}
			return 0, fmt.Errorf("can't reach %s: %w", c.Host, err)
		}
		if res.StatusCode/100 == 2 {
			if out != nil && len(b) > 0 {
				if err := json.Unmarshal(b, out); err != nil {
					return res.StatusCode, netx.UnreadableAnswer("Snowflake", b, fmt.Errorf("the answer from %s: %w", path, err), AccountFix)
				}
			}
			return res.StatusCode, nil
		}
		ae := &APIError{Status: res.StatusCode}
		var e struct {
			Code      string `json:"code"`
			ErrorCode string `json:"error_code"`
			Message   string `json:"message"`
		}
		if json.Unmarshal(b, &e) == nil {
			ae.Code, ae.Message = e.Code, e.Message
			if ae.Code == "" {
				ae.Code = e.ErrorCode
			}
		}
		if res.StatusCode == http.StatusUnprocessableEntity && out != nil {
			// A statement that ran and failed: the body says why.
			_ = json.Unmarshal(b, out)
			return res.StatusCode, nil
		}
		if s := res.Header.Get("Retry-After"); s != "" {
			if n, err := strconv.Atoi(s); err == nil {
				ae.RetryAfter = time.Duration(n) * time.Second
			}
		}
		switch res.StatusCode {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		default:
			return res.StatusCode, ae
		}
		if attempt >= c.Retries {
			return res.StatusCode, ae
		}
		d := ae.RetryAfter
		if d == 0 {
			d = jitter(wait)
			wait = min(wait*2, time.Minute)
		}
		if err := c.sleep(ctx, d); err != nil {
			return 0, err
		}
		if query.Has("requestId") && !query.Has("retry") {
			query.Set("retry", "true")
		}
	}
}
