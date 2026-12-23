// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeJWT is a made-up token with the payload given. Its signature is fake:
// Countermark never verifies one.
func fakeJWT(t *testing.T, payload map[string]any) string {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc(b) + ".fake-signature"
}

var tokenNow = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func tokenCred(t *testing.T, env map[string]string, o Options) *Credential {
	t.Helper()
	o.Method = "token"
	o.Getenv = func(k string) string { return env[k] }
	o.Now = func() time.Time { return tokenNow }
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTokenFromEnv(t *testing.T) {
	tok := fakeJWT(t, map[string]any{"exp": tokenNow.Add(time.Hour).Unix(), "upn": "someone@contoso.com"})
	env := map[string]string{"CM_TOKEN": tok}
	c := tokenCred(t, env, Options{TokenEnv: "CM_TOKEN"})
	got, err := c.Token(context.Background(), ScopePowerBI)
	if err != nil || got != tok {
		t.Fatalf("token %v, err %v", got == tok, err)
	}
	if c.Method() != "token" || c.IsServicePrincipal() || c.Account() != "someone@contoso.com" {
		t.Errorf("method %s, app %v, account %q", c.Method(), c.IsServicePrincipal(), c.Account())
	}
	d := c.TokenDetail()
	if !strings.Contains(d, "CM_TOKEN") || !strings.Contains(d, "expires at 2026-12-23 13:00 UTC") || strings.Contains(d, tok) {
		t.Errorf("detail %q", d)
	}
	// A new token in the variable is used at once.
	tok2 := fakeJWT(t, map[string]any{"exp": tokenNow.Add(2 * time.Hour).Unix()})
	env["CM_TOKEN"] = "Bearer " + tok2
	if got, err := c.Token(context.Background(), ScopeFabric); err != nil || got != tok2 {
		t.Fatalf("refreshed token %v, err %v", got == tok2, err)
	}
	// An app's token is a service principal's.
	env["CM_TOKEN"] = fakeJWT(t, map[string]any{"exp": tokenNow.Add(time.Hour).Unix(), "idtyp": "app"})
	if !c.IsServicePrincipal() {
		t.Error("an app token isn't a service principal")
	}
}

func TestTokenEnvEmpty(t *testing.T) {
	c := tokenCred(t, map[string]string{}, Options{TokenEnv: "CM_TOKEN"})
	_, err := c.Token(context.Background(), ScopeFabric)
	var te *TokenEnvError
	if !errors.As(err, &te) || !strings.Contains(err.Error(), "CM_TOKEN is empty") || !strings.Contains(err.Error(), "auth.method token") {
		t.Fatalf("err %v", err)
	}
	if d := c.TokenDetail(); !strings.Contains(d, "CM_TOKEN is empty") {
		t.Errorf("detail %q", d)
	}
}

func TestTokenEnvExpired(t *testing.T) {
	tok := fakeJWT(t, map[string]any{"exp": tokenNow.Add(-time.Minute).Unix()})
	c := tokenCred(t, map[string]string{"CM_TOKEN": tok}, Options{TokenEnv: "CM_TOKEN"})
	_, err := c.Token(context.Background(), ScopeFabric)
	if err == nil || !strings.Contains(err.Error(), "the token in CM_TOKEN expired at 2026-12-23 11:59 UTC") || strings.Contains(err.Error(), tok) {
		t.Fatalf("err %v", err)
	}
	if d := c.TokenDetail(); !strings.Contains(d, "expired at") || strings.Contains(d, tok) {
		t.Errorf("detail %q", d)
	}
}

// A token isn't a JWT Countermark can read: it's still sent, with no expiry.
func TestTokenEnvOpaque(t *testing.T) {
	c := tokenCred(t, map[string]string{"CM_TOKEN": "opaque-fake-token"}, Options{TokenEnv: "CM_TOKEN"})
	if got, err := c.Token(context.Background(), ScopeFabric); err != nil || got != "opaque-fake-token" {
		t.Fatalf("got %q, err %v", got, err)
	}
	if d := c.TokenDetail(); !strings.Contains(d, "no expiry") {
		t.Errorf("detail %q", d)
	}
}

func TestTokenEnvSettings(t *testing.T) {
	jwt := fakeJWT(t, map[string]any{"exp": tokenNow.Unix()})
	for _, tc := range []struct {
		o    Options
		want string
	}{
		{Options{}, "needs auth.token_env"},
		{Options{TokenEnv: jwt}, "auth.token_env holds a token"},
		{Options{TokenEnv: "Bearer " + jwt}, "auth.token_env holds a token"},
		{Options{TokenEnv: "CM_TOKEN", KustoTokenEnv: jwt}, "auth.kusto_token_env holds a token"},
		{Options{SQLTokenEnv: "CM SQL"}, "auth.sql_token_env isn't the name"},
	} {
		tc.o.Method = "token"
		_, err := New(tc.o)
		var se *SettingError
		if !errors.As(err, &se) || !strings.Contains(se.What, tc.want) || strings.Contains(se.What+se.Fix, jwt) {
			t.Errorf("%+v: %v", tc.o.TokenEnv, err)
		}
	}
}

func TestTokenEnvAudience(t *testing.T) {
	env := map[string]string{"CM_TOKEN": "fabric-fake", "CM_SQL_TOKEN": "sql-fake", "CM_KUSTO_TOKEN": "kusto-fake"}
	c := tokenCred(t, env, Options{TokenEnv: "CM_TOKEN", SQLTokenEnv: "CM_SQL_TOKEN", KustoTokenEnv: "CM_KUSTO_TOKEN"})
	for scope, want := range map[string]string{
		ScopeFabric:                                        "fabric-fake",
		ScopePowerBI:                                       "fabric-fake",
		ScopeAgentDefinition:                               "fabric-fake",
		"https://database.windows.net//.default":           "sql-fake",
		"https://database.windows.net/":                    "sql-fake",
		"https://kusto.kusto.windows.net/.default":         "kusto-fake",
		"https://x.z0.kusto.fabric.microsoft.com/.default": "kusto-fake",
		"https://api.loganalytics.io/.default":             "kusto-fake",
		ScopeFoundry:                                       "fabric-fake",
	} {
		if got, err := c.Token(context.Background(), scope); err != nil || got != want {
			t.Errorf("%s: got %q, err %v", scope, got, err)
		}
	}
	// Without the others, token_env covers every resource.
	c = tokenCred(t, env, Options{TokenEnv: "CM_TOKEN"})
	for _, scope := range []string{"https://database.windows.net//.default", "https://api.loganalytics.io/.default"} {
		if got, err := c.Token(context.Background(), scope); err != nil || got != "fabric-fake" {
			t.Errorf("%s: got %q, err %v", scope, got, err)
		}
	}
	// With only kusto_token_env, Fabric has no variable.
	c = tokenCred(t, env, Options{KustoTokenEnv: "CM_KUSTO_TOKEN"})
	if _, err := c.Token(context.Background(), ScopeFabric); err == nil || !strings.Contains(err.Error(), "Set auth.token_env") {
		t.Errorf("err %v", err)
	}
}
