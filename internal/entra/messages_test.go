// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

// TestPlainRefusals: Microsoft's refusals read as plain sentences with the
// fix, never as JSON with trace IDs.
func TestPlainRefusals(t *testing.T) {
	for in, want := range map[string]string{
		`{"error":"invalid_request","error_description":"AADSTS50076: Due to a configuration change made by your administrator, you must use multi-factor authentication. Trace ID: abc Correlation ID: def"}`: "multi-factor sign-in",
		`{"error":"invalid_grant","error_description":"AADSTS53003: Access has been blocked by Conditional Access policies. Trace ID: abc"}`:                                                                   "Conditional Access",
		`"error_description": "AADSTS7000215: Invalid client secret provided. Trace ID: x Correlation ID: y",`:                                                                                                 "Use the secret's value, not its ID",
		`AADSTS90002: Tenant 'contoso ltd' not found.`: "auth.tenant isn't a directory",
		`{"error":"invalid_grant","error_description":"AADSTS700082: The refresh token has expired due to inactivity. Trace ID: 0"}`:                          "saved sign-in expired",
		"AzureCLICredential: executable not found on path":                                                                                                    "the Azure CLI isn't installed",
		"AzureCLICredential: ERROR: Please run 'az login' to setup account. . To troubleshoot, visit https://aka.ms/azsdk/go/identity/troubleshoot#azure-cli": "Run: az login",
		"AzureCLICredential: exit status 1. To troubleshoot, visit https://aka.ms/azsdk/go/identity/troubleshoot#azure-cli":                                   "didn't answer in time",
		`{"error":"invalid_request","error_description":"AADSTS12345: Something new happened. Trace ID: abc Correlation ID: def"}`:                            "AADSTS12345: Something new happened.",
	} {
		got := (&AuthError{Method: "user", Tenant: "tid1", Err: errors.New(in)}).Error()
		if !strings.Contains(got, want) {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
		for _, bad := range []string{"Trace ID", "{", "To troubleshoot"} {
			if strings.Contains(got, bad) {
				t.Errorf("%q: still shows %q: %q", in, bad, got)
			}
		}
	}
}

// TestSignInOffline: no network says so, not "the browser couldn't start".
func TestSignInOffline(t *testing.T) {
	err := &AuthError{Method: "user", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connectex: refused")}}
	if !strings.Contains(err.Error(), "can't reach Microsoft's sign-in") {
		t.Fatalf("got %q", err)
	}
	p := &prompts{}
	f := newFakeEntra(t)
	o := userOpts(f, &browser{t: t}, p)
	o.Authority = "https://127.0.0.1:1"
	c, _ := New(o)
	_, e := c.Token(context.Background(), ScopeFoundry)
	if e == nil || !strings.Contains(e.Error(), "can't reach Microsoft's sign-in") || strings.Contains(p.all(), "Couldn't start the browser") {
		t.Fatalf("got %v, prompts %q", e, p.all())
	}
}

// TestCIFailsFast: in CI, nobody can finish a person's sign-in, so it fails
// at once, unless --device-code asks for it.
func TestCIFailsFast(t *testing.T) {
	f := newFakeEntra(t)
	o := userOpts(f, &browser{t: t}, &prompts{})
	o.NoBrowser = func() string { return ciJob }
	c, _ := New(o)
	if _, err := c.Token(context.Background(), ScopeFoundry); !errors.Is(err, ErrCIUser) {
		t.Fatalf("got %v", err)
	}
	o.DeviceCode = true
	c, _ = New(o)
	if _, err := c.Token(context.Background(), ScopeFoundry); err != nil {
		t.Fatalf("--device-code in CI: %v", err)
	}
}

// TestSettingErrors: a sign-in setting that can't work is a setting error
// with its fix, so the CLI shows it as a config problem.
func TestSettingErrors(t *testing.T) {
	for _, o := range []Options{
		{Method: "user", TenantID: "Contoso Ltd"},
		{Method: "user", TenantID: "common"},
		{Method: "service-principal"},
		{Method: "token"},
	} {
		_, err := New(o)
		var se *SettingError
		if !errors.As(err, &se) || se.Fix == "" {
			t.Errorf("%+v: got %v", o, err)
		}
	}
}
