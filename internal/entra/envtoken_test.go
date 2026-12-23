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
		{Options{TokenEnv: "CM_TOKEN", TokenEnvBySource: map[string]string{"Logs": jwt}}, "auth.token_env_by_source.Logs holds a token"},
		{Options{TokenEnv: "CM_TOKEN", TokenEnvBySource: map[string]string{"Logs": "Bearer " + jwt}}, "auth.token_env_by_source.Logs holds a token"},
		{Options{TokenEnv: "CM_TOKEN", TokenEnvBySource: map[string]string{"Logs": "CM LOGS"}}, "auth.token_env_by_source.Logs isn't the name"},
		{Options{TokenEnv: "CM_TOKEN", TokenEnvBySource: map[string]string{"Logs": ""}}, "auth.token_env_by_source.Logs is empty"},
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
	// Without the others, the token for Fabric isn't sent to SQL or Kusto:
	// the error names the setting to add.
	c = tokenCred(t, env, Options{TokenEnv: "CM_TOKEN"})
	for scope, want := range map[string]string{
		"https://database.windows.net//.default":           "no environment variable is named for a token for SQL (https://database.windows.net). Set auth.sql_token_env",
		"https://kusto.kusto.windows.net/.default":         "no environment variable is named for a token for Kusto. Set auth.kusto_token_env",
		"https://x.z0.kusto.fabric.microsoft.com/.default": "for a token for Kusto. Set auth.kusto_token_env",
		"https://api.loganalytics.io/.default":             "for a token for Log Analytics. Set auth.kusto_token_env",
	} {
		got, err := c.Token(context.Background(), scope)
		var te *TokenEnvError
		if got != "" || !errors.As(err, &te) || te.Missing == "" || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "fabric-fake") {
			t.Errorf("%s: got %q, err %v", scope, got, err)
		}
	}
	// token_env still covers Fabric, Power BI and anything else.
	for _, scope := range []string{ScopeFabric, ScopePowerBI, ScopeFoundry} {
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

// token_env_by_source gives one source its own variable, for every resource
// its queries go to. The other sources keep the variable for their audience.
func TestTokenEnvBySource(t *testing.T) {
	env := map[string]string{"CM_TOKEN": "fabric-fake", "CM_KUSTO_TOKEN": "kusto-fake", "CM_LOGS_TOKEN": "logs-fake", "CM_EMPTY": ""}
	c := tokenCred(t, env, Options{TokenEnv: "CM_TOKEN", KustoTokenEnv: "CM_KUSTO_TOKEN",
		TokenEnvBySource: map[string]string{"Logs": "CM_LOGS_TOKEN", "Audit": "CM_EMPTY"}})
	ctx := context.Background()
	kustoScope := "https://kusto.kusto.windows.net/.default"
	for _, tc := range []struct{ source, scope, want string }{
		{"Logs", kustoScope, "logs-fake"},
		{"logs", kustoScope, "logs-fake"},
		{"Logs", ScopePowerBI, "logs-fake"},
		{"Telemetry", kustoScope, "kusto-fake"},
		{"Sales Model", ScopePowerBI, "fabric-fake"},
	} {
		got, err := c.ForSource(tc.source).Token(ctx, tc.scope)
		if err != nil || got != tc.want {
			t.Errorf("%s %s: got %q, err %v", tc.source, tc.scope, got, err)
		}
	}
	// The credential itself never reads a source's variable.
	if got, _ := c.Token(ctx, kustoScope); got != "kusto-fake" {
		t.Errorf("got %q", got)
	}
	if got := c.TokenSetting(kustoScope, "Logs"); got != "CM_LOGS_TOKEN (auth.token_env_by_source.Logs)" {
		t.Errorf("setting %q", got)
	}
	if got := c.TokenSetting(kustoScope, "Telemetry"); got != "CM_KUSTO_TOKEN (auth.kusto_token_env)" {
		t.Errorf("setting %q", got)
	}
	_, err := c.ForSource("Audit").Token(ctx, kustoScope)
	var te *TokenEnvError
	if !errors.As(err, &te) || !strings.Contains(err.Error(), "CM_EMPTY is empty. auth.token_env_by_source.Audit names it") {
		t.Errorf("err %v", err)
	}
	if d := c.TokenDetail(); !strings.Contains(d, "CM_EMPTY is empty for Audit") || !strings.Contains(d, "for Logs") || strings.Contains(d, "logs-fake") {
		t.Errorf("detail %q", d)
	}
	// Only auth.method token reads variables.
	if _, err := New(Options{Method: "azure-cli", TokenEnvBySource: map[string]string{"Logs": "CM_LOGS_TOKEN"}}); err == nil ||
		!strings.Contains(err.Error(), "works only with auth.method token") {
		t.Errorf("err %v", err)
	}
}
