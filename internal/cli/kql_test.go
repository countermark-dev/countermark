// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/platform"
)

// kqlNoToken signs in to nothing, so no test reaches for the Azure CLI.
type kqlNoToken struct{}

func (kqlNoToken) Token(context.Context, string) (string, error) { return "", nil }

// TestInitKQL: init --engine kql reads --data as a query URI with the
// database, or as a Log Analytics workspace, puts the sign-in with the
// engine, and refuses what KQL can't take. Nothing answers on port 1, so
// discovery stops at the connection and init still writes the file.
func TestInitKQL(t *testing.T) {
	platform.KQLEnv.Tokens = kqlNoToken{}
	platform.KQLEnv.LogAnalyticsEndpoint = "http://127.0.0.1:1"
	t.Cleanup(func() { platform.KQLEnv.Tokens, platform.KQLEnv.LogAnalyticsEndpoint = nil, "" })
	for _, c := range []struct {
		name, data, auth string
		want, not        []string
	}{
		{"kusto", "http://127.0.0.1:1/Sales", "azure-cli",
			[]string{"kql:", "cluster: http://127.0.0.1:1", "database: Sales", "method: azure-cli"}, []string{"kind: loganalytics"}},
		{"kusto with the default sign-in", "http://127.0.0.1:1/Sales/", "user",
			[]string{"cluster: http://127.0.0.1:1", "database: Sales"}, []string{"method: azure-cli", "kind: loganalytics"}},
		{"log analytics", "loganalytics:abcd-1234", "service-principal",
			[]string{"kind: loganalytics", "workspace: abcd-1234", "method: service-principal"}, []string{"cluster:", "database:"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			r := cm(t, "init", "--yes", "--agent", "http", "--workspace", "http://127.0.0.1:1/ask", "--engine", "kql", "--data", c.data, "--auth", c.auth)
			if r.code != 0 {
				t.Fatalf("init: %d\n%s\n%s", r.code, r.out, r.err)
			}
			b, err := os.ReadFile("countermark.yaml")
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range c.want {
				if !strings.Contains(string(b), w) {
					t.Errorf("countermark.yaml is missing %q:\n%s", w, b)
				}
			}
			for _, w := range c.not {
				if strings.Contains(string(b), w) {
					t.Errorf("countermark.yaml has %q:\n%s", w, b)
				}
			}
			if strings.Contains(string(b), "\nauth:\n  method: "+c.auth) && c.auth != "user" {
				t.Errorf("the KQL sign-in went into the agent's auth:\n%s", b)
			}
		})
	}
	for _, c := range []struct{ data, auth, want string }{
		{"https://mycluster.westeurope.kusto.windows.net", "azure-cli", "isn't https://<cluster>/<database>"},
		{"https://mycluster.westeurope.kusto.windows.net/a/b", "azure-cli", "isn't https://<cluster>/<database>"},
		{"mycluster/Sales", "azure-cli", "isn't https://<cluster>/<database>"},
		{"loganalytics:", "azure-cli", "loganalytics:<workspace ID>"},
		{"https://mycluster.westeurope.kusto.windows.net/Sales", "password", "doesn't work with --engine kql"},
	} {
		t.Run(c.data+" "+c.auth, func(t *testing.T) {
			t.Chdir(t.TempDir())
			r := cm(t, "init", "--yes", "--agent", "http", "--workspace", "http://127.0.0.1:1/ask", "--engine", "kql", "--data", c.data, "--auth", c.auth)
			if r.code != ExitConfig || !strings.Contains(r.out+r.err, c.want) {
				t.Errorf("init: %d, want %q\n%s\n%s", r.code, c.want, r.out, r.err)
			}
			if _, err := os.Stat("countermark.yaml"); err == nil {
				t.Error("init wrote countermark.yaml anyway")
			}
		})
	}
}
