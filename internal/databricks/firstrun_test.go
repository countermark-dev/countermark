// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"net"
	"os/exec"
	"strings"
	"testing"
)

// TestUserSignInWhereItCantWork: over SSH or in CI, the browser sign-in
// says so at once, and a workspace that doesn't answer is named before any
// browser opens.
func TestUserSignInWhereItCantWork(t *testing.T) {
	opened := false
	u := &UserOAuth{Host: "https://adb-1.7.azuredatabricks.net", Open: func(string) error { opened = true; return nil },
		NoBrowser: func() string { return "this is an SSH session" }}
	if _, err := u.signIn(context.Background(), u.Host); err == nil || !strings.Contains(err.Error(), "auth.method token") || opened {
		t.Fatalf("SSH: %v (opened %v)", err, opened)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := "http://" + ln.Addr().String()
	ln.Close()
	u = &UserOAuth{Host: dead, Open: func(string) error { opened = true; return nil }, NoBrowser: func() string { return "" }}
	if _, err := u.signIn(context.Background(), dead); err == nil || !strings.Contains(err.Error(), "Check agent.workspace") || opened {
		t.Fatalf("dead host: %v (opened %v)", err, opened)
	}
}

func TestDatabricksCLINotInstalled(t *testing.T) {
	c := &CLITokens{Host: "https://adb-1.7.azuredatabricks.net", Run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, &exec.Error{Name: "databricks", Err: exec.ErrNotFound}
	}}
	if _, err := c.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Fatalf("got %v", err)
	}
}
