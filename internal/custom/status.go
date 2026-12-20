// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package custom

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/run"
)

// StatusError turns a failed HTTP answer into an error. 429, 408 and 5xx
// are worth retrying, after Retry-After when the server sends one.
func StatusError(res *http.Response, what string) error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	msg := strings.Join(strings.Fields(string(b)), " ")
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	text := fmt.Sprintf("%s answered HTTP %d", what, res.StatusCode)
	if msg != "" {
		text += ": " + msg
	}
	err := &HTTPError{Status: res.StatusCode, Text: text}
	switch {
	case res.StatusCode == http.StatusTooManyRequests, res.StatusCode == http.StatusRequestTimeout, res.StatusCode >= 500:
		return &run.RetryableError{Err: err, Status: res.StatusCode, RetryAfter: RetryAfter(res.Header)}
	case res.StatusCode == http.StatusUnauthorized, res.StatusCode == http.StatusForbidden:
		return &AuthError{Status: res.StatusCode, Err: err}
	}
	return err
}

// HTTPError is a failed answer from an agent you built. StatusError wraps
// it in a RetryableError or an AuthError when that applies.
type HTTPError struct {
	Status int
	Text   string
}

func (e *HTTPError) Error() string { return e.Text }

// AuthError is a 401 or 403.
type AuthError struct {
	Status int
	Err    error
}

func (e *AuthError) Error() string { return e.Err.Error() }
func (e *AuthError) Unwrap() error { return e.Err }

// RetryAfter reads a Retry-After header in seconds or as a date, capped at
// two minutes. Zero means none.
func RetryAfter(h http.Header) time.Duration {
	s := strings.TrimSpace(h.Get("Retry-After"))
	if s == "" {
		if ms, err := strconv.Atoi(h.Get("Retry-After-Ms")); err == nil && ms > 0 {
			return capWait(time.Duration(ms) * time.Millisecond)
		}
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return capWait(time.Duration(n) * time.Second)
	}
	if t, err := http.ParseTime(s); err == nil {
		if d := time.Until(t); d > 0 {
			return capWait(d)
		}
	}
	return 0
}

func capWait(d time.Duration) time.Duration {
	if d > 2*time.Minute {
		return 2 * time.Minute
	}
	return d
}
