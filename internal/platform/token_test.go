// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/httplog"
)

// fakeAccessToken is a made-up JWT that expires an hour from now. Its
// signature is fake.
func fakeAccessToken(extra string) string {
	enc := base64.RawURLEncoding.EncodeToString
	exp := time.Now().Add(time.Hour).Unix()
	return enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc([]byte(fmt.Sprintf(`{"exp":%d%s}`, exp, extra))) + ".fake-signature"
}

// tokenFabric is a fake Fabric that takes the token in CM_TEST_FABRIC_TOKEN,
// signed in with auth.method token.
func tokenFabric(t *testing.T, log *bytes.Buffer, full bool) (string, func() []Check) {
	t.Helper()
	f, _ := fakeFabric(t)
	f.Token = fakeAccessToken(`,"upn":"someone@contoso.com"`)
	f.Answer = func(q string) string { return "It was 12." }
	t.Setenv("CM_TEST_FABRIC_TOKEN", f.Token)
	FabricEnv.Tokens = nil
	FabricEnv.HTTP = &http.Client{Transport: &httplog.Transport{W: log, Base: f.Client().Transport, Full: full}}
	conn, err := Open(context.Background(), fabricConfig(t, "auth:\n  method: token\n  token_env: CM_TEST_FABRIC_TOKEN\n"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return f.Token, func() []Check { return conn.Doctor(context.Background()) }
}

// TestFabricTokenFromEnv signs in to a fake Fabric with a token from an
// environment variable. doctor names the variable and when the token
// expires, and neither doctor nor the debug log shows the token.
func TestFabricTokenFromEnv(t *testing.T) {
	for _, full := range []bool{false, true} {
		var log bytes.Buffer
		tok, doctor := tokenFabric(t, &log, full)
		checks := doctor()
		var all strings.Builder
		signed := false
		for _, c := range checks {
			fmt.Fprintf(&all, "%+v\n", c)
			if c.Name == "Signed in to Microsoft Entra ID" {
				signed = c.OK && strings.Contains(c.Detail, "auth.method token") && strings.Contains(c.Detail, "CM_TEST_FABRIC_TOKEN, which expires at ") &&
					strings.Contains(c.Detail, "someone@contoso.com")
			}
		}
		if !signed {
			t.Fatalf("full %v: no sign-in check with the variable:\n%s", full, all.String())
		}
		if !strings.Contains(log.String(), "<-- 200 OK") {
			t.Fatalf("full %v: the log is missing requests:\n%.2000s", full, log.String())
		}
		payload := strings.Split(tok, ".")[1]
		for _, s := range []string{tok, payload} {
			if strings.Contains(log.String(), s) {
				t.Errorf("full %v: the debug log holds the token", full)
			}
			if strings.Contains(all.String(), s) {
				t.Errorf("full %v: doctor shows the token", full)
			}
		}
	}
}

// An empty variable and an expired token fail the sign-in check with the
// variable's name and no token.
func TestFabricTokenProblems(t *testing.T) {
	var log bytes.Buffer
	_, doctor := tokenFabric(t, &log, false)
	enc := base64.RawURLEncoding.EncodeToString
	expired := enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(`{"exp":1700000000}`)) + ".fake-signature"
	for value, want := range map[string]string{
		"":      "CM_TEST_FABRIC_TOKEN is empty",
		expired: "the token in CM_TEST_FABRIC_TOKEN expired at 2023-11-14 22:13 UTC",
	} {
		t.Setenv("CM_TEST_FABRIC_TOKEN", value)
		checks := doctor()
		var c Check
		for _, ch := range checks {
			if ch.Name == "Signed in to Microsoft Entra ID" {
				c = ch
			}
		}
		if c.OK || c.Code != "auth" || !strings.Contains(c.Detail, want) || !strings.Contains(c.Fix, "auth.token_env") {
			t.Errorf("%s: %+v", want, c)
		}
		if value != "" && strings.Contains(fmt.Sprintf("%+v", checks), value) {
			t.Errorf("%s: doctor shows the token", want)
		}
	}
}

// A token written where the variable's name goes is refused.
func TestFabricTokenEnvHoldsToken(t *testing.T) {
	fakeFabric(t)
	FabricEnv.Tokens = nil
	tok := fakeAccessToken("")
	t.Setenv("CM_TEST_FABRIC_TOKEN", tok)
	// ${NAME} gets past the file check but is still a token once expanded.
	_, err := Open(context.Background(), fabricConfig(t, "auth:\n  method: token\n  token_env: ${CM_TEST_FABRIC_TOKEN}\n"))
	if err == nil || !strings.Contains(err.Error(), "auth.token_env holds a token") || strings.Contains(err.Error(), tok) {
		t.Fatalf("err %v", err)
	}
}

// KQL takes auth.method token too, and reads kusto_token_env for the
// cluster. An empty variable stops doctor at the sign-in, by name.
func TestKQLTokenFromEnv(t *testing.T) {
	KQLEnv.Tokens = nil
	t.Setenv("CM_TEST_TOKEN", fakeAccessToken(""))
	t.Setenv("CM_TEST_KUSTO_TOKEN", "")
	c, err := openData(context.Background(), parseConfig(t, kqlBase+
		"    cluster: https://x.westeurope.kusto.windows.net\n    database: Sales\n"+
		"    auth: { method: token, token_env: CM_TEST_TOKEN, kusto_token_env: CM_TEST_KUSTO_TOKEN }\n"), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	checks := c.Doctor(context.Background())
	last := checks[len(checks)-1]
	if last.OK || last.Code != "auth" || !strings.Contains(last.Detail, "CM_TEST_KUSTO_TOKEN is empty") || !strings.Contains(last.Fix, "auth.token_env") {
		t.Fatalf("sign-in check: %+v", last)
	}
}
