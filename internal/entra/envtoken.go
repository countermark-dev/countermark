// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// auth.method token takes access tokens the caller already has, from
// environment variables. The settings name the variables, never the tokens:
//
//	auth:
//	  method: token
//	  token_env: CM_TOKEN              # Fabric and Power BI, and any other resource
//	  sql_token_env: CM_SQL_TOKEN      # optional: https://database.windows.net
//	  kusto_token_env: CM_KUSTO_TOKEN  # optional: Kusto, Eventhouses and Log Analytics
//
// A variable is read each time a token is needed, so the caller can put a
// new token in it while Countermark runs. A token is sent as it is and never
// written to a file, a log, an error or a report.

// TokenEnvKeys are the auth settings that name a token's environment variable.
var TokenEnvKeys = []string{"token_env", "sql_token_env", "kusto_token_env"}

// TokenEnvFix says how to write a token_env setting.
const TokenEnvFix = "put the token in an environment variable and write the variable's name, like token_env: CM_TOKEN. Write the name itself, not ${CM_TOKEN}"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// LooksLikeJWT reports whether s looks like a token rather than the name of
// a variable: it starts with eyJ and has two dots.
func LooksLikeJWT(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) > 7 && strings.EqualFold(s[:7], "bearer ") {
		s = strings.TrimSpace(s[7:])
	}
	return strings.HasPrefix(s, "eyJ") && strings.Count(s, ".") == 2
}

// TokenEnvError is a token that couldn't be used: its variable is empty, or
// the token in it has expired. It names the variable, never the token.
type TokenEnvError struct {
	Var string
	// Setting is the auth setting that names Var, like token_env.
	Setting string
	// Expired is when the token expired, if it has.
	Expired time.Time
	// Missing is the resource no setting names a variable for.
	Missing string
}

func (e *TokenEnvError) Error() string {
	switch {
	case e.Missing != "":
		return fmt.Sprintf("no environment variable is named for a token for %s. Set auth.token_env", e.Missing)
	case !e.Expired.IsZero():
		return fmt.Sprintf("the token in %s expired at %s. Put a new token in %s, then run the command again", e.Var, formatTime(e.Expired), e.Var)
	}
	return fmt.Sprintf("the environment variable %s is empty. auth.%s names it: put an access token in it", e.Var, e.Setting)
}

// envToken reads tokens from environment variables.
type envToken struct {
	vars   map[string]string // setting to variable name, for the set ones
	getenv func(string) string
	now    func() time.Time
}

func newEnvToken(o Options) (*envToken, error) {
	e := &envToken{vars: map[string]string{}, getenv: o.Getenv, now: o.Now}
	if e.getenv == nil {
		e.getenv = os.Getenv
	}
	if e.now == nil {
		e.now = time.Now
	}
	for _, kv := range [][2]string{{"token_env", o.TokenEnv}, {"sql_token_env", o.SQLTokenEnv}, {"kusto_token_env", o.KustoTokenEnv}} {
		k, v := kv[0], strings.TrimSpace(kv[1])
		if v == "" {
			continue
		}
		if LooksLikeJWT(v) {
			return nil, &SettingError{What: "auth." + k + " holds a token, not the name of an environment variable", Fix: TokenEnvFix}
		}
		if !envName.MatchString(v) {
			return nil, &SettingError{What: "auth." + k + " isn't the name of an environment variable", Fix: "use letters, digits and underscores, like CM_TOKEN"}
		}
		e.vars[k] = v
	}
	if len(e.vars) == 0 {
		return nil, &SettingError{What: "auth.method token needs auth.token_env", Fix: "name the environment variable that holds the access token: token_env: CM_TOKEN"}
	}
	return e, nil
}

// settingFor is the setting whose variable holds tokens for scope.
func (e *envToken) settingFor(scope string) string {
	host := scope
	if u, err := url.Parse(scope); err == nil && u.Host != "" {
		host = u.Hostname()
	}
	host = strings.ToLower(host)
	k := "token_env"
	switch {
	case host == "database.windows.net":
		k = "sql_token_env"
	case strings.Contains(host, "kusto") || host == "api.loganalytics.io" || strings.HasSuffix(host, ".loganalytics.io") ||
		host == "api.loganalytics.azure.com" || strings.HasSuffix(host, ".loganalytics.azure.com"):
		k = "kusto_token_env"
	}
	if _, ok := e.vars[k]; !ok {
		k = "token_env"
	}
	return k
}

// read gets the token in a setting's variable. It doesn't check expiry.
func (e *envToken) read(setting string) (name, tok string, c claims) {
	name = e.vars[setting]
	tok = strings.TrimSpace(e.getenv(name))
	if len(tok) > 7 && strings.EqualFold(tok[:7], "bearer ") {
		tok = strings.TrimSpace(tok[7:])
	}
	return name, tok, readClaims(tok)
}

// GetToken reads the variable for the scope's resource.
func (e *envToken) GetToken(_ context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	scope := ""
	if len(opts.Scopes) > 0 {
		scope = opts.Scopes[0]
	}
	k := e.settingFor(scope)
	if _, ok := e.vars[k]; !ok {
		return azcore.AccessToken{}, &TokenEnvError{Missing: resourceOf(scope)}
	}
	name, tok, c := e.read(k)
	if tok == "" {
		return azcore.AccessToken{}, &TokenEnvError{Var: name, Setting: k}
	}
	t := azcore.AccessToken{Token: tok}
	if c.Exp > 0 {
		t.ExpiresOn = time.Unix(c.Exp, 0).UTC()
		if !e.now().Before(t.ExpiresOn) {
			return azcore.AccessToken{}, &TokenEnvError{Var: name, Setting: k, Expired: t.ExpiresOn}
		}
	} else {
		// No expiry to read: let azcore use it for this request only.
		t.ExpiresOn = e.now().Add(time.Minute)
	}
	return t, nil
}

// detail says which variables are named and when each token expires.
func (e *envToken) detail() string {
	var parts []string
	for _, k := range TokenEnvKeys {
		if _, ok := e.vars[k]; !ok {
			continue
		}
		name, tok, c := e.read(k)
		switch {
		case tok == "":
			parts = append(parts, name+" is empty")
		case c.Exp == 0:
			parts = append(parts, name+", with no expiry Countermark can read")
		case !e.now().Before(time.Unix(c.Exp, 0)):
			parts = append(parts, fmt.Sprintf("%s, which expired at %s", name, formatTime(time.Unix(c.Exp, 0))))
		default:
			parts = append(parts, fmt.Sprintf("%s, which expires at %s", name, formatTime(time.Unix(c.Exp, 0))))
		}
	}
	return "read " + strings.Join(parts, "; ")
}

// main is the claims of the token in the first variable named.
func (e *envToken) main() claims {
	for _, k := range TokenEnvKeys {
		if _, ok := e.vars[k]; ok {
			_, _, c := e.read(k)
			return c
		}
	}
	return claims{}
}

// claims are the parts of a token's payload Countermark reads. The token
// isn't verified: these only make messages clearer. Microsoft checks it.
type claims struct {
	Exp      int64  `json:"exp"`
	IDType   string `json:"idtyp"`
	UPN      string `json:"upn"`
	Username string `json:"preferred_username"`
	Unique   string `json:"unique_name"`
}

func readClaims(tok string) claims {
	var c claims
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return c
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return c
	}
	_ = json.Unmarshal(b, &c)
	return c
}

func (c claims) account() string {
	for _, v := range []string{c.UPN, c.Username, c.Unique} {
		if v != "" {
			return v
		}
	}
	return ""
}

func resourceOf(scope string) string {
	if u, err := url.Parse(scope); err == nil && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return scope
}

func formatTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }
