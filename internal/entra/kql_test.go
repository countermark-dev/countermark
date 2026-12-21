// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/kusto"
)

// TestKQLBrowserSignIn: browser sign-in for KQL asks for the delegated read
// permission of each kind, then uses the saved sign-in with no browser, and
// signing out makes the next run ask again.
func TestKQLBrowserSignIn(t *testing.T) {
	for _, scope := range []string{kusto.KustoUserScope, kusto.LogAnalyticsUserScope} {
		t.Run(scope, func(t *testing.T) {
			f := newFakeEntra(t)
			b := &browser{t: t, finish: true}
			p := &prompts{}
			o := userOpts(f, b, p)
			o.CacheDir = t.TempDir()
			ctx := context.Background()

			c, err := New(o)
			if err != nil {
				t.Fatal(err)
			}
			tok, err := c.Token(ctx, scope)
			if err != nil {
				t.Fatal(err)
			}
			if tok != "at-"+scope || len(b.opened) != 1 {
				t.Fatalf("token %q, %d pages opened", tok, len(b.opened))
			}
			q, _ := url.Parse(b.opened[0])
			asked := strings.Fields(q.Query().Get("scope"))
			found := false
			for _, s := range asked {
				if s == scope {
					found = true
				}
				if strings.HasSuffix(s, "/.default") || strings.Contains(s, "ReadWrite") || strings.Contains(s, "Write") {
					t.Errorf("asked for %s", s)
				}
			}
			if !found {
				t.Fatalf("sign-in asked for %v, want %s", asked, scope)
			}

			// A new run: the saved sign-in, no browser.
			c2, err := New(o)
			if err != nil {
				t.Fatal(err)
			}
			if tok, err := c2.Token(ctx, scope); err != nil || tok != "at-"+scope {
				t.Fatalf("second run: %q, %v", tok, err)
			}
			if len(b.opened) != 1 || f.deviceN.Load() != 0 {
				t.Fatalf("second run opened %d pages, %d device codes", len(b.opened), f.deviceN.Load())
			}
			if saved, d := c2.CacheStatus(); !saved {
				t.Fatalf("cache status: %s", d)
			}

			// Sign out, as countermark auth signout does: the next run asks again.
			if _, err := ForgetSaved(o.CacheDir, o.Keyring); err != nil {
				t.Fatal(err)
			}
			c3, err := New(o)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c3.Token(ctx, scope); err != nil {
				t.Fatal(err)
			}
			if len(b.opened) != 2 {
				t.Fatalf("after sign out, %d pages opened, want 2", len(b.opened))
			}
		})
	}
}

// TestKQLConsentBlocked: when the directory needs an admin to consent, the
// error is one AppBlocked knows, so doctor can say what to ask for.
func TestKQLConsentBlocked(t *testing.T) {
	f := newFakeEntra(t)
	f.fail.Store("AADSTS65001: The user or administrator has not consented to use the application with ID '442b8782-aad0-464a-85e5-f3ec62769dd1' named 'Countermark'.")
	b := &browser{t: t, finish: true}
	c, err := New(userOpts(f, b, &prompts{}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Token(context.Background(), kusto.KustoUserScope)
	if err == nil || !AppBlocked(err) {
		t.Fatalf("err %v, want one AppBlocked knows", err)
	}
}
