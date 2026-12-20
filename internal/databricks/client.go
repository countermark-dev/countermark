// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package databricks talks to a Databricks workspace: the Genie Conversation
// API, the SQL Statement Execution API, SQL warehouses, and Unity Catalog
// metric views. Request and answer shapes follow the official REST
// reference at docs.databricks.com/api.
package databricks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/netx"
)

// Tokens gives a bearer token for the workspace.
type Tokens interface {
	Token(ctx context.Context) (string, error)
}

// Client calls one workspace.
type Client struct {
	Host   string // https://adb-1234567890123456.7.azuredatabricks.net
	HTTP   *http.Client
	Tokens Tokens
	// Sleep waits; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// Retries is how many times a throttled or unavailable call is retried.
	Retries int

	mu        sync.Mutex
	undeleted []undeleted
}

// NewClient returns a client for host, which may be given without https://.
func NewClient(host string, tokens Tokens) *Client {
	return &Client{Host: NormalizeHost(host), Tokens: tokens, Retries: 6}
}

// NormalizeHost adds https:// and drops a trailing slash or path.
func NormalizeHost(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if !strings.Contains(h, "://") {
		h = "https://" + h
	}
	u, err := url.Parse(h)
	if err != nil || u.Host == "" {
		return strings.TrimRight(h, "/")
	}
	return u.Scheme + "://" + u.Host
}

// APIError is an error answer from the REST API:
// {"error_code": "PERMISSION_DENIED", "message": "..."}.
type APIError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code != "" {
		return fmt.Sprintf("%s (%d %s)", msg, e.Status, e.Code)
	}
	return fmt.Sprintf("%s (%d)", msg, e.Status)
}

// WorkspaceFix is the fix for an answer that isn't from a workspace.
const WorkspaceFix = "Check agent.workspace is your workspace URL, like https://adb-123.7.azuredatabricks.net"

// Denied reports whether err is a missing permission.
func Denied(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Code == "PERMISSION_DENIED")
}

// NotFound reports whether err is a missing object.
func NotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Status == http.StatusNotFound || ae.Code == "RESOURCE_DOES_NOT_EXIST" || ae.Code == "NOT_FOUND")
}

// Unauthenticated reports whether the token was refused.
func Unauthenticated(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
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
	return &http.Client{Timeout: 2 * time.Minute}
}

// call sends one request and decodes the answer into out. It retries 429
// and 503 answers, waiting for Retry-After when it's given and backing off
// otherwise, up to a minute.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	u := c.Host + path
	if strings.HasPrefix(path, "http") {
		u = path
	}
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	// Every call reads or tidies up (cancel, delete) except starting a Genie
	// conversation, which adds one to the space. If that drops after it
	// was sent, it may already exist, so it's sent again only if it never
	// reached Databricks. See netx.
	repeatable := !(method == http.MethodPost && strings.HasSuffix(path, "/start-conversation"))
	wait := time.Second
	for attempt := 0; ; attempt++ {
		tok, err := c.Tokens.Token(ctx)
		if err != nil {
			return err
		}
		var rd io.Reader
		if payload != nil {
			rd = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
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
					return err
				}
				continue
			}
			if netx.CutOff(err) {
				return netx.Plain("Databricks", err)
			}
			if p := netx.Explain(err, netx.Target{URL: c.Host, Setting: "agent.workspace"}); p != nil {
				return p
			}
			return fmt.Errorf("can't reach %s: %w", c.Host, err)
		}
		if res.StatusCode/100 == 2 {
			if out == nil || len(b) == 0 {
				return nil
			}
			if err := json.Unmarshal(b, out); err != nil {
				return netx.UnreadableAnswer("Databricks", b, fmt.Errorf("the answer from %s: %w", path, err), WorkspaceFix)
			}
			return nil
		}
		ae := &APIError{Status: res.StatusCode}
		var e struct {
			ErrorCode string `json:"error_code"`
			Message   string `json:"message"`
		}
		if json.Unmarshal(b, &e) == nil {
			ae.Code, ae.Message = e.ErrorCode, e.Message
		}
		if s := res.Header.Get("Retry-After"); s != "" {
			if n, err := strconv.Atoi(s); err == nil {
				ae.RetryAfter = time.Duration(n) * time.Second
			}
		}
		retry := res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusServiceUnavailable ||
			ae.Code == "TEMPORARILY_UNAVAILABLE" || ae.Code == "REQUEST_LIMIT_EXCEEDED"
		if !retry || attempt >= c.Retries {
			return ae
		}
		d := ae.RetryAfter
		if d == 0 {
			d = wait
			wait = min(wait*2, time.Minute)
		}
		if err := c.sleep(ctx, d); err != nil {
			return err
		}
	}
}
