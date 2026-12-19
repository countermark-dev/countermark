// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package netx sorts out failed HTTP requests: which ones are worth
// sending again, and which of those are safe to send again.
//
// A request that failed before it reached the server (a TLS handshake
// timeout, or a failed dial) can always be sent again. A request whose
// connection was cut off after it was sent (a reset, or an EOF) may have
// been carried out, so it is sent again only when doing it twice can't
// change anything: a read, or a question to an agent whose tools only
// read. Callers say which with the repeatable flag.
package netx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Retries is how many times a request is sent again after its connection
// fails. With Backoff that is about 7 seconds of waiting in all.
const Retries = 3

// NotSent reports whether the request failed before it could reach the
// server: a failed dial or a TLS handshake that timed out.
func NotSent(err error) bool {
	if err == nil {
		return false
	}
	if strings.Contains(err.Error(), "TLS handshake timeout") {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// CutOff reports whether the connection was dropped: reset or aborted by
// the other end, or closed before the answer was complete.
func CutOff(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	// WSAECONNABORTED and WSAECONNRESET on Windows: "An existing connection
	// was forcibly closed by the remote host."
	var errno syscall.Errno
	if runtime.GOOS == "windows" && errors.As(err, &errno) && (errno == 10053 || errno == 10054) {
		return true
	}
	return strings.Contains(err.Error(), "TLS handshake timeout")
}

// Retry reports whether a request that failed with err should be sent
// again. repeatable says whether doing the request twice is harmless.
// A cancelled or timed-out context is never retried.
func Retry(ctx context.Context, err error, repeatable bool) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if NotSent(err) {
		return true
	}
	return repeatable && CutOff(err)
}

// Backoff is the wait before retry number attempt (from 0): 1, 2, then 4
// seconds.
func Backoff(attempt int) time.Duration {
	if attempt > 4 {
		attempt = 4
	}
	return time.Second << attempt
}

// CutOffError is a dropped connection, said plainly. The raw error is kept
// for --debug, which prints errors with %+v.
type CutOffError struct {
	To  string // "Foundry", "Databricks", "the agent"
	Err error
}

func (e *CutOffError) Error() string {
	return "The connection to " + e.To + " was cut off. This is usually the network. Run it again."
}

func (e *CutOffError) Unwrap() error { return e.Err }

// Format prints the raw error too with %+v.
func (e *CutOffError) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('+') {
		fmt.Fprintf(f, "%s (%+v)", e.Error(), e.Err)
		return
	}
	_, _ = io.WriteString(f, e.Error())
}

// Plain turns a dropped connection into a CutOffError naming to, and
// returns any other error as it is.
func Plain(to string, err error) error {
	var ce *CutOffError
	if err == nil || errors.As(err, &ce) || !CutOff(err) {
		return err
	}
	return &CutOffError{To: to, Err: err}
}
