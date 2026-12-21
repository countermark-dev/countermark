// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/kusto"
)

// scopeRecorder records the scopes asked for and refuses each one with err,
// so doctor stops at the sign-in and nothing reaches the network.
type scopeRecorder struct {
	mu     sync.Mutex
	scopes []string
	err    error
}

func (r *scopeRecorder) Token(_ context.Context, scope string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scopes = append(r.scopes, scope)
	return "", r.err
}

// TestKQLSignInScopes: browser sign-in, the default, asks for the delegated
// read permission of each kind. The other sign-ins keep .default, and
// engine.kql.scope still wins.
func TestKQLSignInScopes(t *testing.T) {
	for _, tc := range []struct{ name, yml, want string }{
		{"default is browser sign-in", "    cluster: https://x.westeurope.kusto.windows.net\n    database: Sales\n", kusto.KustoUserScope},
		{"user", "    cluster: https://x.westeurope.kusto.windows.net\n    database: Sales\n    auth: { method: user }\n", kusto.KustoUserScope},
		{"fabric eventhouse", "    cluster: https://trd-abc.z0.kusto.fabric.microsoft.com\n    database: Telemetry DB\n", kusto.KustoUserScope},
		{"other host", "    cluster: https://kusto.contoso.example\n    database: Sales\n", "https://kusto.contoso.example/user_impersonation"},
		{"log analytics", "    kind: loganalytics\n    workspace: 11111111-2222-3333-4444-555555555555\n", kusto.LogAnalyticsUserScope},
		{"azure-cli", "    cluster: https://x.westeurope.kusto.windows.net\n    database: Sales\n    auth: { method: azure-cli }\n", kusto.KustoScope},
		{"log analytics, service principal", "    kind: loganalytics\n    workspace: 11111111-2222-3333-4444-555555555555\n    auth: { method: service-principal, tenant: t, client_id: c, client_secret: s }\n", kusto.LogAnalyticsScope},
		{"scope set", "    cluster: https://x.westeurope.kusto.windows.net\n    database: Sales\n    scope: https://x.westeurope.kusto.windows.net/.default\n", "https://x.westeurope.kusto.windows.net/.default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &scopeRecorder{err: errors.New("no sign-in in tests")}
			KQLEnv.Tokens = rec
			t.Cleanup(func() { KQLEnv.Tokens = nil })
			c, err := openData(context.Background(), parseConfig(t, kqlBase+tc.yml), "an HTTP agent")
			if err != nil {
				t.Fatal(err)
			}
			checks := c.Doctor(context.Background())
			if len(rec.scopes) != 1 || rec.scopes[0] != tc.want {
				t.Fatalf("asked for %v, want %s", rec.scopes, tc.want)
			}
			if last := checks[len(checks)-1]; last.OK || last.Code != "auth" {
				t.Fatalf("sign-in check: %+v", last)
			}
		})
	}
}

// TestKQLConsentBlockedMessage: when the directory needs admin consent,
// doctor names the permission, the app and the admin consent page, and the
// role on the data that's still needed.
func TestKQLConsentBlockedMessage(t *testing.T) {
	blocked := &entra.AuthError{Method: "user", Err: errors.New("AADSTS65001: The user or administrator has not consented to use the application")}
	for _, tc := range []struct {
		name, yml string
		want      []string
	}{
		{"kusto", "    cluster: https://x.westeurope.kusto.windows.net\n    database: Sales\n    auth: { method: user, tenant: contoso.onmicrosoft.com }\n", []string{
			"admin consent for the Countermark app (client ID " + entra.DefaultClientID + ") for the delegated permission user_impersonation on Azure Data Explorer",
			"https://login.microsoftonline.com/contoso.onmicrosoft.com/v2.0/adminconsent?client_id=" + entra.DefaultClientID + "&scope=" + kusto.KustoUserScope + "&redirect_uri=http://localhost",
			"auth: { method: azure-cli } under engine.kql", "Database Viewer"}},
		{"log analytics", "    kind: loganalytics\n    workspace: 11111111-2222-3333-4444-555555555555\n", []string{
			"for the delegated permission Data.Read on Log Analytics API",
			"https://login.microsoftonline.com/<directory ID>/v2.0/adminconsent?client_id=" + entra.DefaultClientID + "&scope=" + kusto.LogAnalyticsUserScope,
			"Log Analytics Reader on the workspace"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			KQLEnv.Tokens = &scopeRecorder{err: blocked}
			t.Cleanup(func() { KQLEnv.Tokens = nil })
			c, err := openData(context.Background(), parseConfig(t, kqlBase+tc.yml), "an HTTP agent")
			if err != nil {
				t.Fatal(err)
			}
			checks := c.Doctor(context.Background())
			ch := checks[len(checks)-1]
			if ch.Name != "Signed in to Microsoft Entra" || ch.OK || ch.Code != "auth" {
				t.Fatalf("check: %+v", ch)
			}
			got := ch.Why + "\n" + ch.Fix + "\n" + ch.Note
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
		})
	}
}

// TestKQLAppNotSetUp: AADSTS650057 means the app can't ask for the
// permission at all; doctor says to use the Azure CLI.
func TestKQLAppNotSetUp(t *testing.T) {
	KQLEnv.Tokens = &scopeRecorder{err: &entra.AuthError{Method: "user", Err: errors.New("AADSTS650057: Invalid resource.")}}
	t.Cleanup(func() { KQLEnv.Tokens = nil })
	c, err := openData(context.Background(), parseConfig(t, kqlBase+"    cluster: https://x.westeurope.kusto.windows.net\n    database: Sales\n"), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	checks := c.Doctor(context.Background())
	ch := checks[len(checks)-1]
	if !strings.Contains(ch.Why, "user_impersonation on Azure Data Explorer") || !strings.Contains(ch.Fix, "method: azure-cli") {
		t.Fatalf("check: %+v", ch)
	}
}

// TestKQLPermissionCheck: after a browser sign-in, doctor names the
// permission granted and the role on the data still needed.
func TestKQLPermissionCheck(t *testing.T) {
	KQLEnv.Tokens = entra.Static("tok")
	t.Cleanup(func() { KQLEnv.Tokens = nil })
	// Nothing answers on port 1: the checks after the sign-in fail, which
	// doesn't matter here.
	c, err := openData(context.Background(), parseConfig(t, kqlBase+"    cluster: http://127.0.0.1:1\n    database: Sales\n"), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, ch := range c.Doctor(context.Background()) {
		if ch.Name == "Read permission for the app" {
			found = true
			if !ch.OK || !strings.Contains(ch.Detail, "user_impersonation on Azure Data Explorer") || !strings.Contains(ch.Note, "viewer role on the database") {
				t.Errorf("check: %+v", ch)
			}
		}
	}
	if !found {
		t.Fatal("no permission check")
	}
}

func TestKQLUserScope(t *testing.T) {
	for cluster, want := range map[string]string{
		"https://help.kusto.windows.net":                     kusto.KustoUserScope,
		"https://HELP.Kusto.Windows.Net":                     kusto.KustoUserScope,
		"https://trd-abc.z0.kusto.fabric.microsoft.com":      kusto.KustoUserScope,
		"https://ws.kusto.azuresynapse.net":                  kusto.KustoUserScope,
		"http://localhost:8080":                              kusto.KustoUserScope,
		"https://kusto.windows.net.example.com":              "https://kusto.windows.net.example.com/user_impersonation",
		"https://mycluster.kusto.chinacloudapi.cn":           "https://mycluster.kusto.chinacloudapi.cn/user_impersonation",
		"https://evil-kusto.windows.net.attacker.example:44": "https://evil-kusto.windows.net.attacker.example/user_impersonation",
	} {
		if got := kqlUserScope(kusto.KindKusto, cluster); got != want {
			t.Errorf("%s: %s, want %s", cluster, got, want)
		}
	}
	if got := kqlUserScope(kusto.KindLogAnalytics, ""); got != kusto.LogAnalyticsUserScope {
		t.Errorf("log analytics: %s", got)
	}
}
