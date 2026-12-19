// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The repo is private until the first release, so GitHub answers 404. A
// failed check is one line, exits 0, and takes at most about a second.
// Other commands never look for updates.
func TestUpdateCheckFailsQuietly(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	old := UpdateAPI
	UpdateAPI = srv.URL
	defer func() { UpdateAPI = old }()

	for _, args := range [][]string{{"version"}, {"--help"}, {"telemetry", "status"}} {
		if r := cm(t, args...); r.code != 0 {
			t.Fatalf("%v: %d %s", args, r.code, r.err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("%d update lookups from commands that shouldn't look", hits.Load())
	}

	for _, args := range [][]string{{"self-update", "--check"}, {"self-update"}} {
		start := time.Now()
		r := cm(t, args...)
		if took := time.Since(start); took > 1500*time.Millisecond {
			t.Errorf("%v took %s", args, took)
		}
		all := strings.TrimSpace(r.out + r.err)
		if r.code != 0 || strings.Count(all, "\n") != 0 || !strings.Contains(all, "Can't check for updates right now: no public release was found. countermark 0.1.0-test still works.") {
			t.Errorf("%v: %d\n%s", args, r.code, all)
		}
	}
	if hits.Load() != 2 {
		t.Errorf("lookups: %d", hits.Load())
	}
}
