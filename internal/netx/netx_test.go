// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package netx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/netx/netxtest"
)

// A real dropped connection is seen as cut off, and retried only when the
// request is repeatable.
func TestDroppedConnection(t *testing.T) {
	srv := httptest.NewServer(&netxtest.Dropper{Drops: 1, Next: http.NotFoundHandler()})
	defer srv.Close()
	_, err := http.Post(srv.URL, "text/plain", strings.NewReader("hi"))
	if err == nil {
		t.Fatal("no error from a dropped connection")
	}
	if !CutOff(err) {
		t.Fatalf("CutOff(%v) = false", err)
	}
	if NotSent(err) {
		t.Errorf("NotSent(%v) = true", err)
	}
	ctx := context.Background()
	if !Retry(ctx, err, true) || Retry(ctx, err, false) {
		t.Error("a cut-off request is retried only when repeatable")
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if Retry(done, err, true) {
		t.Error("retried after the context ended")
	}
}

func TestNotSent(t *testing.T) {
	// Port 1 on localhost refuses: the dial fails and nothing is sent.
	_, err := http.Get("http://127.0.0.1:1/")
	if err == nil || !NotSent(err) {
		t.Fatalf("NotSent(%v) = false", err)
	}
	if !Retry(context.Background(), err, false) {
		t.Error("a request that was never sent is always retried")
	}
	if !NotSent(errors.New("net/http: TLS handshake timeout")) {
		t.Error("TLS handshake timeout")
	}
	if CutOff(errors.New("HTTP 500")) || NotSent(errors.New("HTTP 500")) {
		t.Error("an ordinary error")
	}
}

func TestCutOffErrorMessage(t *testing.T) {
	raw := fmt.Errorf("read tcp 10.0.0.2:5555->1.2.3.4:443: %w", io.ErrUnexpectedEOF)
	err := Plain("Foundry", raw)
	want := "The connection to Foundry was cut off. This is usually the network. Run it again."
	if err.Error() != want {
		t.Errorf("Error() = %q", err.Error())
	}
	if s := fmt.Sprintf("%v", err); strings.Contains(s, "read tcp") {
		t.Errorf("%%v shows the raw error: %s", s)
	}
	if s := fmt.Sprintf("%+v", err); !strings.Contains(s, "read tcp") || !strings.HasPrefix(s, want) {
		t.Errorf("%%+v (--debug) = %s", s)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("the raw error isn't kept")
	}
	// Plain hands back the very same error in these two cases.
	if again := Plain("Foundry", err); again != err { //nolint:errorlint // the same value is the point
		t.Error("wrapped twice")
	}
	other := errors.New("HTTP 404")
	if got := Plain("Foundry", other); got != other { //nolint:errorlint // the same value is the point
		t.Error("an ordinary error was changed")
	}
}

func TestBackoff(t *testing.T) {
	var total int64
	for i := 0; i < Retries; i++ {
		total += int64(Backoff(i).Seconds())
	}
	if total != 7 {
		t.Errorf("waits add up to %ds, want 7", total)
	}
}
