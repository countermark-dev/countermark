// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/cache"
)

type memRing struct {
	mu   sync.Mutex
	m    map[string]string
	fail error
}

func (r *memRing) Get(s, u string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return "", r.fail
	}
	v, ok := r.m[s+"/"+u]
	if !ok {
		return "", ErrNoSecret
	}
	return v, nil
}

func (r *memRing) Set(s, u, v string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	if r.m == nil {
		r.m = map[string]string{}
	}
	r.m[s+"/"+u] = v
	return nil
}

func (r *memRing) Delete(s, u string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	delete(r.m, s+"/"+u)
	return nil
}

type bytesM []byte

func (b bytesM) Marshal() ([]byte, error) { return b, nil }

type sink struct{ got []byte }

func (s *sink) Unmarshal(b []byte) error { s.got = append([]byte(nil), b...); return nil }

func TestCacheIsEncrypted(t *testing.T) {
	dir := t.TempDir()
	ring := &memRing{}
	c := newTokenCache(dir, ring)
	secret := []byte(`{"RefreshToken":{"x":{"secret":"refresh-token-value"}}}`)
	if err := c.Export(context.Background(), bytesM(secret), cache.ExportHints{}); err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, cacheFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(onDisk, []byte("refresh-token-value")) {
		t.Fatal("the cache file holds the token in plain text")
	}
	if saved, _ := c.status(); !saved {
		t.Fatal("status says not saved")
	}
	// A new run reads it back with the key from the keychain.
	var s sink
	if err := newTokenCache(dir, ring).Replace(context.Background(), &s, cache.ReplaceHints{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.got, secret) {
		t.Fatalf("read back %q", s.got)
	}
	// Without the key the file is ignored, not an error.
	var s2 sink
	if err := newTokenCache(dir, &memRing{}).Replace(context.Background(), &s2, cache.ReplaceHints{}); err != nil || s2.got != nil {
		t.Fatalf("got %q, %v", s2.got, err)
	}
	if err := newTokenCache(dir, ring).delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, cacheFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("delete left the file")
	}
}

func TestCacheWithoutKeychain(t *testing.T) {
	ring := &memRing{fail: errors.New("no secret service on this machine")}
	c := newTokenCache(t.TempDir(), ring)
	if err := c.Export(context.Background(), bytesM("abc"), cache.ExportHints{}); err != nil {
		t.Fatal(err)
	}
	saved, detail := c.status()
	if saved || !strings.Contains(detail, "no secret service") {
		t.Fatalf("status %v %q", saved, detail)
	}
	var s sink
	if err := c.Replace(context.Background(), &s, cache.ReplaceHints{}); err != nil || string(s.got) != "abc" {
		t.Fatalf("memory copy %q %v", s.got, err)
	}
}

// fakeEntra serves the parts of the Microsoft identity platform that device
// code sign-in uses: OpenID discovery, the device code endpoint and the token
// endpoint, with the documented field names.
type fakeEntra struct {
	srv      *httptest.Server
	deviceN  atomic.Int32
	refreshN atomic.Int32
	// pending keeps device code sign-in waiting, as if no one signed in.
	pending atomic.Bool
	// verifier is the PKCE code verifier sent with the last auth code.
	verifier atomic.Value
	// fail, when set, is the error_description of a refused sign-in.
	fail atomic.Value
	// scope is the scope of the last device code sign-in.
	scope atomic.Value
	// home, when set, is the signed-in person's home directory, for a guest.
	home atomic.Value
}

func newFakeEntra(t *testing.T) *fakeEntra { return newFakeEntraIn(t, "tid1") }

// newFakeEntraIn serves one tenant: a directory, or SharedTenant.
func newFakeEntraIn(t *testing.T, tenant string) *fakeEntra {
	f := &fakeEntra{}
	mux := http.NewServeMux()
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	base := f.srv.URL + "/" + tenant
	mux.HandleFunc("/"+tenant+"/v2.0/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"authorization_endpoint":        base + "/oauth2/v2.0/authorize",
			"token_endpoint":                base + "/oauth2/v2.0/token",
			"device_authorization_endpoint": base + "/oauth2/v2.0/devicecode",
			"issuer":                        base + "/v2.0",
		})
	})
	mux.HandleFunc("/"+tenant+"/oauth2/v2.0/devicecode", func(w http.ResponseWriter, r *http.Request) {
		f.deviceN.Add(1)
		_ = r.ParseForm()
		f.scope.Store(r.Form.Get("scope"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_code": "ABCD1234", "device_code": "dc-1", "verification_uri": "https://microsoft.com/devicelogin",
			"expires_in": 900, "interval": 1,
			"message": "To sign in, use a web browser to open the page https://microsoft.com/devicelogin and enter the code ABCD1234 to authenticate.",
		})
	})
	mux.HandleFunc("/"+tenant+"/oauth2/v2.0/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if d, _ := f.fail.Load().(string); d != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_request", "error_description": d})
			return
		}
		switch r.Form.Get("grant_type") {
		case "refresh_token":
			f.refreshN.Add(1)
		case "authorization_code":
			f.verifier.Store(r.Form.Get("code_verifier"))
		case "urn:ietf:params:oauth:grant-type:device_code", "device_code":
			if f.pending.Load() {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending", "error_description": "AADSTS70016: OAuth 2.0 device flow error. Authorization is pending."})
				return
			}
		}
		claims, _ := json.Marshal(map[string]any{"aud": DefaultClientID, "iss": base + "/v2.0", "oid": "oid-1", "tid": "tid1",
			"preferred_username": "person@example.com", "sub": "s", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()})
		enc := base64.RawURLEncoding.EncodeToString
		home, _ := f.home.Load().(string)
		if home == "" {
			home = "tid1"
		}
		idToken := enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc(claims) + "."
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type": "Bearer", "scope": r.Form.Get("scope"), "expires_in": 3600, "ext_expires_in": 3600,
			"access_token": fmt.Sprintf("at-%s", strings.Fields(r.Form.Get("scope"))[0]), "refresh_token": "rt-1",
			"id_token": idToken, "client_info": enc([]byte(`{"uid":"oid-1","utid":"` + home + `"}`)),
		})
	})
	return f
}

func TestDeviceCodeThenCache(t *testing.T) {
	f := newFakeEntra(t)
	dir := t.TempDir()
	ring := &memRing{}
	var prompts []string
	opts := Options{Method: "user", TenantID: "tid1", Authority: f.srv.URL, HTTP: f.srv.Client(), CacheDir: dir, Keyring: ring,
		Prompt: func(m string) { prompts = append(prompts, m) }, DeviceCode: true}
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tok, err := c.Token(ctx, ScopePowerBI)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "at-https://analysis.windows.net") || len(prompts) != 1 || !strings.Contains(prompts[0], "ABCD1234") {
		t.Fatalf("token %q prompts %q", tok, prompts)
	}
	// The same run asks again: from memory, no prompt.
	if _, err := c.Token(ctx, ScopePowerBI); err != nil || len(prompts) != 1 {
		t.Fatalf("second token: %v, %d prompts", err, len(prompts))
	}
	// A new run with another scope: the saved refresh token is used, no prompt.
	c2, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	tok, err = c2.Token(ctx, ScopeFabric)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "at-https://api.fabric") || len(prompts) != 1 || f.refreshN.Load() != 1 || f.deviceN.Load() != 1 {
		t.Fatalf("token %q prompts %d refresh %d device %d", tok, len(prompts), f.refreshN.Load(), f.deviceN.Load())
	}
	if saved, d := c2.CacheStatus(); !saved {
		t.Fatalf("cache status: %s", d)
	}
	if err := c2.SignOut(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ring.Get(keyringService, keyringUser); !errors.Is(err, ErrNoSecret) {
		t.Fatal("sign out left the key")
	}
}

func TestNewChecksSettings(t *testing.T) {
	if _, err := New(Options{Method: "service-principal"}); err == nil || !strings.Contains(err.Error(), "auth.tenant") {
		t.Fatalf("got %v", err)
	}
	if _, err := New(Options{Method: "service-principal", TenantID: "t", ClientID: "c"}); err == nil || !strings.Contains(err.Error(), "client_secret") {
		t.Fatalf("got %v", err)
	}
	if _, err := New(Options{Method: "keypair"}); err == nil {
		t.Fatal("keypair accepted")
	}
	c, err := New(Options{Method: "service-principal", TenantID: "t", ClientID: "c", ClientSecret: "s"})
	if err != nil || !c.IsServicePrincipal() {
		t.Fatalf("got %v", err)
	}
	if tok, _ := Static("x").Token(context.Background(), ScopeFabric); tok != "x" {
		t.Fatal("static token")
	}
}

func TestAppBlocked(t *testing.T) {
	if !AppBlocked(errors.New("AADSTS65001: The user or administrator has not consented to use the application")) {
		t.Fatal("consent error not seen")
	}
	if AppBlocked(errors.New("AADSTS50126: Error validating credentials")) || AppBlocked(nil) {
		t.Fatal("wrong error seen as blocked")
	}
	c, _ := New(Options{Method: "user"})
	if c.ClientID() != DefaultClientID {
		t.Fatal(c.ClientID())
	}
	c, _ = New(Options{Method: "user", ClientID: FallbackClientID})
	if c.ClientID() != FallbackClientID {
		t.Fatal(c.ClientID())
	}
}

// TestWriteScopeAsksFirst: a write scope isn't asked for until Consent agrees.
func TestWriteScopeAsksFirst(t *testing.T) {
	f := newFakeEntra(t)
	var asked []string
	decline := true
	opts := Options{Method: "user", TenantID: "tid1", Authority: f.srv.URL, HTTP: f.srv.Client(), Keyring: &memRing{},
		Prompt: func(string) {}, DeviceCode: true,
		Consent: func(scope string) error {
			asked = append(asked, scope)
			if decline {
				return ErrConsentDeclined
			}
			return nil
		}}
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := c.Token(ctx, ScopeFabric); err != nil || len(asked) != 0 {
		t.Fatalf("read scope: %v, asked %v", err, asked)
	}
	// The fake grants any scope by refresh token, so force a new sign-in with a fresh cache.
	opts.Keyring = &memRing{}
	c, _ = New(opts)
	if _, err := c.Token(ctx, ScopeAgentDefinition); !errors.Is(err, ErrConsentDeclined) || len(asked) != 1 {
		t.Fatalf("declined: %v, asked %v", err, asked)
	}
	// A no stays a no for the rest of the run: the other write scope isn't asked.
	if _, err := c.Token(ctx, ScopeModelDefinition); !errors.Is(err, ErrConsentDeclined) || len(asked) != 1 {
		t.Fatalf("second scope after a no: %v, asked %v", err, asked)
	}
	// The next run asks again. A yes signs in once for both write scopes.
	decline = false
	c, _ = New(opts)
	devices := f.deviceN.Load()
	if _, err := c.Token(ctx, ScopeModelDefinition); err != nil || len(asked) != 2 {
		t.Fatalf("agreed: %v, asked %v", err, asked)
	}
	if got, _ := f.scope.Load().(string); !strings.Contains(got, ScopeAgentDefinition) || !strings.Contains(got, ScopeModelDefinition) {
		t.Fatalf("one sign-in asked for %q", got)
	}
	if _, err := c.Token(ctx, ScopeAgentDefinition); err != nil || len(asked) != 2 || f.deviceN.Load() != devices+1 {
		t.Fatalf("other write scope: %v, asked %v, %d sign-ins", err, asked, f.deviceN.Load()-devices)
	}
	// Service principals use .default for write scopes and are never asked.
	sp, _ := New(Options{Method: "service-principal", TenantID: "t", ClientID: "c", ClientSecret: "s"})
	if sp.IsServicePrincipal() != true {
		t.Fatal("not a service principal")
	}
}

func TestSealedFile(t *testing.T) {
	dir := t.TempDir()
	ring := &memRing{}
	f := NewSealedFile(dir, "other.bin", ring)
	if f.Load() != nil {
		t.Fatal("empty file loaded something")
	}
	f.Save([]byte("refresh-abc"))
	raw, _ := os.ReadFile(filepath.Join(dir, "other.bin"))
	if len(raw) == 0 || bytes.Contains(raw, []byte("refresh-abc")) {
		t.Fatalf("not sealed: %q", raw)
	}
	if got := NewSealedFile(dir, "other.bin", ring).Load(); string(got) != "refresh-abc" {
		t.Fatalf("got %q", got)
	}
	if ok, _ := f.Status(); !ok {
		t.Fatal("status says not saved")
	}
	if err := f.Delete(); err != nil || NewSealedFile(dir, "other.bin", ring).Load() != nil {
		t.Fatal("not deleted")
	}
}

func TestAuthErrorSummary(t *testing.T) {
	for in, want := range map[string]string{
		"server response error:\n expired_token\n AADSTS70020: The provided value for the input parameter 'device_code' is not valid.": "the sign-in code expired before it was used",
		"server response error:\n invalid_client\n AADSTS65001: The user or administrator has not consented to use the application.":   "AADSTS65001: The user or administrator has not consented to use the application.",
		"server response error:\n something went wrong": "server response error: something went wrong",
		"one line": "one line",
	} {
		e := &AuthError{Method: "user", Err: errors.New(in)}
		if got := e.Error(); got != "sign-in with auth.method user failed: "+want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

const personalRefusal = "AADSTS500200: User account 'person@outlook.com' is a personal Microsoft account. Personal Microsoft accounts are not supported for this application unless explicitly invited to an organization."

// TestPersonalAccount: on the shared endpoint, the sign-in prompt says what
// to do with a personal account, and Microsoft's refusal names the fix.
func TestPersonalAccount(t *testing.T) {
	f := newFakeEntraIn(t, SharedTenant)
	f.fail.Store(personalRefusal)
	var prompts []string
	c, err := New(Options{Method: "user", Authority: f.srv.URL, HTTP: f.srv.Client(), Keyring: &memRing{},
		Prompt: func(m string) { prompts = append(prompts, m) }, DeviceCode: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Token(context.Background(), ScopeFoundry)
	if !PersonalAccount(err) || NotInTenant(err) {
		t.Fatalf("not seen as a personal account: %v", err)
	}
	for _, want := range []string{"personal Microsoft account", TenantFix, "Tenant ID", "az account show"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error is missing %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "outlook.com") {
		t.Errorf("error repeats the account name: %v", err)
	}
	if !strings.Contains(strings.Join(prompts, " "), "Press Ctrl+C and run: "+TenantFix) {
		t.Errorf("no hint with the sign-in code: %q", prompts)
	}
}

// TestTenantNamed: with auth.tenant, no hint is shown, and an account that
// isn't in the directory is told so.
func TestTenantNamed(t *testing.T) {
	f := newFakeEntra(t)
	f.fail.Store("AADSTS50020: User account 'person@outlook.com' from identity provider 'live.com' does not exist in tenant 'Contoso' and cannot access the application.")
	var prompts []string
	c, _ := New(Options{Method: "user", TenantID: "tid1", Authority: f.srv.URL, HTTP: f.srv.Client(), Keyring: &memRing{},
		Prompt: func(m string) { prompts = append(prompts, m) }, DeviceCode: true})
	_, err := c.Token(context.Background(), ScopeFoundry)
	if PersonalAccount(err) || !NotInTenant(err) || !strings.Contains(err.Error(), "isn't in the directory tid1") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(strings.Join(prompts, " "), "Ctrl+C") {
		t.Errorf("hint shown with a tenant named: %q", prompts)
	}
	if PersonalAccount(nil) || PersonalAccount(errors.New("AADSTS50126: Error validating credentials")) {
		t.Error("wrong error seen as a personal account")
	}
}
