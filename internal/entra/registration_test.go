// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// A person signing in with the Countermark app can only get tokens for
// resources the app registration lists. A scope for any other resource fails
// with AADSTS650057 at sign-in, which no fake server catches. This test finds
// every scope in the code and checks its resource against a copy of the
// registration in testdata/app-registration.json.

// runtimeScopes are asked for with a resource the server names at run time.
var runtimeScopes = map[string]string{
	// The Fabric SQL endpoint names this resource during login (fabric/sql.go).
	"https://database.windows.net//.default": "Fabric SQL endpoint login",
}

// notThisApp are scopes Countermark never asks for with its own app.
var notThisApp = map[string]string{
	// Azure Databricks: a person signs in through the workspace's own
	// databricks-cli OAuth client. Entra is used only for service principals
	// and the Azure CLI, which bring their own app (platform/genie.go).
	"2ff814a6-3304-4ab8-85cb-cd0e6f879c1d/.default": "Databricks signs people in without the Countermark app",
	// Azure Database for PostgreSQL: only the Azure CLI, a service principal
	// or env, which bring their own app (platform/postgres.go).
	"https://ossrdbms-aad.database.windows.net/.default": "Postgres signs in without the Countermark app",
	// Kusto and Log Analytics: .default is for the Azure CLI, a service
	// principal or env. Browser sign-in asks for the delegated scopes in
	// awaitingRegistration instead (platform/kql.go).
	"https://kusto.kusto.windows.net/.default": "KQL signs in without the Countermark app",
	"https://api.loganalytics.io/.default":     "KQL signs in without the Countermark app",
}

// awaitingRegistration are scopes browser sign-in on KQL asks for that the
// app registration doesn't list yet (platform/kql.go). Until it does,
// Microsoft may refuse them with AADSTS650057, and doctor then says to sign
// in through the Azure CLI. Once Azure Data Explorer user_impersonation and
// Log Analytics API Data.Read are added to the app, copy the registration to
// testdata/app-registration.json and remove these entries.
var awaitingRegistration = map[string]string{
	"https://kusto.kusto.windows.net/user_impersonation": "Azure Data Explorer, user_impersonation",
	"https://api.loganalytics.io/Data.Read":              "Log Analytics API, Data.Read",
}

type registration struct {
	PublicClient struct {
		RedirectURIs []string `json:"redirectUris"`
	} `json:"publicClient"`
	RequiredResourceAccess []struct {
		ResourceAppID  string `json:"resourceAppId"`
		ResourceAccess []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"resourceAccess"`
	} `json:"requiredResourceAccess"`
	Resources map[string]struct {
		Name   string            `json:"name"`
		URIs   []string          `json:"uris"`
		Scopes map[string]string `json:"scopes"`
	} `json:"resources"`
}

var scopeLiteral = regexp.MustCompile(`"((?:https://[a-z0-9.\-]+(?:/[A-Za-z0-9_\-]+)*|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/(?:\.default|user_impersonation|[A-Z][A-Za-z]*(?:\.[A-Za-z]+)+))"`)

// codeScopes returns every scope string literal in the module's non-test
// code, with the files it appears in.
func codeScopes(t *testing.T) map[string][]string {
	t.Helper()
	root := filepath.Join("..", "..")
	found := map[string][]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			n := d.Name()
			if p != root && (strings.HasPrefix(n, ".") || n == "testdata" || n == "dist" || n == "node_modules" || strings.HasSuffix(n, "test")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range scopeLiteral.FindAllStringSubmatch(string(b), -1) {
			found[m[1]] = append(found[m[1]], filepath.ToSlash(p))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestScopesAreInTheAppRegistration(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "app-registration.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reg registration
	if err := json.Unmarshal(b, &reg); err != nil {
		t.Fatal(err)
	}
	// Which registered resource app each URI or app ID belongs to.
	listed := map[string]bool{}
	for _, r := range reg.RequiredResourceAccess {
		for _, a := range r.ResourceAccess {
			if a.Type != "Scope" {
				t.Errorf("%s: %s is an application permission; the app asks for delegated scopes only", r.ResourceAppID, a.ID)
			}
		}
		listed[r.ResourceAppID] = true
	}
	owner := map[string]string{}
	for id, res := range reg.Resources {
		owner[id] = id
		for _, u := range res.URIs {
			owner[strings.TrimSuffix(u, "/")] = id
		}
	}

	scopes := codeScopes(t)
	if len(scopes) < 4 {
		t.Fatalf("found only %d scopes in the code; the search is probably broken: %v", len(scopes), scopes)
	}
	for s, why := range runtimeScopes {
		scopes[s] = append(scopes[s], why)
	}
	var names []string
	for s := range scopes {
		names = append(names, s)
	}
	sort.Strings(names)
	for _, s := range names {
		if _, ok := notThisApp[s]; ok {
			continue
		}
		if _, ok := awaitingRegistration[s]; ok {
			continue
		}
		resource := strings.TrimSuffix(s[:strings.LastIndex(s, "/")], "/")
		app, ok := owner[resource]
		if !ok {
			t.Errorf("%s (in %s): resource %s isn't in testdata/app-registration.json. Look up its service principal, add its delegated scope to the Countermark app, then add it here", s, strings.Join(scopes[s], ", "), resource)
			continue
		}
		if !listed[app] {
			t.Errorf("%s (in %s): %s (%s) isn't in the app's required resource access, so sign-in fails with AADSTS650057", s, strings.Join(scopes[s], ", "), reg.Resources[app].Name, app)
		}
	}
	for s := range notThisApp {
		if _, ok := scopes[s]; !ok {
			t.Errorf("%s is listed as not used with this app, but the code no longer asks for it: remove it from notThisApp", s)
		}
	}
	for s := range awaitingRegistration {
		if _, ok := scopes[s]; !ok {
			t.Errorf("%s is listed as awaiting registration, but the code no longer asks for it: remove it from awaitingRegistration", s)
		}
	}
}

// TestRedirectIsInTheAppRegistration: the browser sign-in sends the code
// back to http://localhost on a free port. Entra ignores the port for
// localhost, but the address must be a public client redirect on the app.
func TestRedirectIsInTheAppRegistration(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "app-registration.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reg registration
	if err := json.Unmarshal(b, &reg); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("browser.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`WithRedirectURI\("([^"]+)"\)`).FindSubmatch(src)
	if m == nil {
		t.Fatal("no redirect URI in browser.go")
	}
	for _, r := range reg.PublicClient.RedirectURIs {
		if r == string(m[1]) {
			return
		}
	}
	t.Fatalf("%s isn't a public client redirect URI on the app registration (%v)", m[1], reg.PublicClient.RedirectURIs)
}
