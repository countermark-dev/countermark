// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
)

func acct(user, home, realm string) public.Account {
	return public.Account{HomeAccountID: "oid." + home, Realm: realm, PreferredUsername: user}
}

func usernames(as []public.Account) string {
	var out []string
	for _, a := range as {
		out = append(out, a.PreferredUsername)
	}
	return strings.Join(out, ",")
}

// A saved account from another directory is never picked without asking.
func TestSavedAccountsByTenant(t *testing.T) {
	work := acct("me@izusoft.tech", "86ac46a1-0000-0000-0000-000000000001", "86ac46a1-0000-0000-0000-000000000001")
	personal := acct("me@gmail.com", ConsumerTenant, "86ac46a1-0000-0000-0000-000000000001")
	other := acct("me@contoso.com", "c0000000-0000-0000-0000-000000000002", "c0000000-0000-0000-0000-000000000002")
	all := []public.Account{personal, other, work}
	for _, tc := range []struct {
		tenant, own, guests string
	}{
		{"86ac46a1-0000-0000-0000-000000000001", "me@izusoft.tech", "me@gmail.com"},
		{"86AC46A1-0000-0000-0000-000000000001", "me@izusoft.tech", "me@gmail.com"},
		{"izusoft.tech", "me@izusoft.tech", ""},
		{"c0000000-0000-0000-0000-000000000002", "me@contoso.com", ""},
		{"f0000000-0000-0000-0000-000000000003", "", ""},
		{SharedTenant, "me@contoso.com,me@izusoft.tech", ""},
	} {
		own, guests := savedAccounts(all, tc.tenant)
		if usernames(own) != tc.own || usernames(guests) != tc.guests {
			t.Errorf("%s: own %q guests %q, want %q %q", tc.tenant, usernames(own), usernames(guests), tc.own, tc.guests)
		}
	}
}

func TestSavedNote(t *testing.T) {
	if n := savedNote("a@b.com", false, 1); n != "" {
		t.Errorf("one own account: %q", n)
	}
	if n := savedNote("a@b.com", true, 1); !strings.Contains(n, "another directory") || !strings.Contains(n, SignOutCommand) {
		t.Errorf("guest: %q", n)
	}
	if n := savedNote("a@b.com", false, 2); !strings.Contains(n, "2 sign-ins") || !strings.Contains(n, SignOutCommand) {
		t.Errorf("several: %q", n)
	}
}

// A guest's saved sign-in is reused, but the run says who it is and how to
// sign in as someone else.
func TestGuestSignInIsNamed(t *testing.T) {
	f := newFakeEntra(t)
	f.home.Store("home-elsewhere")
	ring := &memRing{}
	var prompts []string
	opts := Options{Method: "user", TenantID: "tid1", Authority: f.srv.URL, HTTP: f.srv.Client(), CacheDir: t.TempDir(), Keyring: ring,
		Prompt: func(m string) { prompts = append(prompts, m) }, DeviceCode: true}
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if c.Account() != "" {
		t.Fatalf("account before sign-in: %q", c.Account())
	}
	if _, err := c.Token(ctx, ScopeFabric); err != nil {
		t.Fatal(err)
	}
	if c.Account() != "person@example.com" || len(prompts) != 1 {
		t.Fatalf("after sign-in: %q, prompts %q", c.Account(), prompts)
	}
	c2, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := c2.Token(ctx, ScopePowerBI); err != nil {
			t.Fatal(err)
		}
	}
	if f.deviceN.Load() != 1 || len(prompts) != 2 || !strings.Contains(prompts[1], "person@example.com, an account from another directory") ||
		!strings.Contains(prompts[1], SignOutCommand) || c2.Account() != "person@example.com" {
		t.Fatalf("device %d, prompts %q, account %q", f.deviceN.Load(), prompts, c2.Account())
	}
}

func TestForgetSaved(t *testing.T) {
	dir := t.TempDir()
	ring := &memRing{}
	if _, err := newTokenCache(dir, ring).key(true); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{cacheFile, "databricks-tokens.bin"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := ForgetSaved(dir, ring, "databricks-tokens.bin", "snowflake.bin")
	if err != nil || strings.Join(removed, ",") != cacheFile+",databricks-tokens.bin" {
		t.Fatalf("removed %q, %v", removed, err)
	}
	if _, err := ring.Get(keyringService, keyringUser); !errors.Is(err, ErrNoSecret) {
		t.Fatalf("key still there: %v", err)
	}
	if removed, err := ForgetSaved(dir, ring); err != nil || len(removed) != 0 {
		t.Fatalf("second time: %q, %v", removed, err)
	}
	ring.fail = errors.New("keychain locked")
	var kerr *KeychainError
	if _, err := ForgetSaved(dir, ring); !errors.As(err, &kerr) {
		t.Fatalf("a keychain error was hidden or not marked: %v", err)
	}
}
