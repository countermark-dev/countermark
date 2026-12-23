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
	"sort"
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
//	  kusto_token_env: CM_KUSTO_TOKEN  # Kusto, Eventhouses and Log Analytics
//	  token_env_by_source:             # optional: one source's own token
//	    Logs: CM_LOGS_TOKEN
//
// token_env is for Fabric, Power BI and any resource without a setting of
// its own. A request to SQL (https://database.windows.net) or to Kusto or
// Log Analytics needs sql_token_env or kusto_token_env: a token for Fabric
// is never sent there instead. token_env_by_source names a variable by the
// name of one of the agent's sources; that source's queries then take their
// token from it, whatever the resource.
//
// A variable is read each time a token is needed, so the caller can put a
// new token in it while Countermark runs. A token is sent as it is and never
// written to a file, a log, an error or a report.

// TokenEnvKeys are the auth settings that name a token's environment variable.
var TokenEnvKeys = []string{"token_env", "sql_token_env", "kusto_token_env"}

// TokenEnvBySourceKey is the auth setting that maps a source's name to the
// environment variable that holds its token.
const TokenEnvBySourceKey = "token_env_by_source" // #nosec G101 -- the name of a setting, not a credential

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
	// Setting is the auth setting that names Var, like token_env. With
	// Missing, it's the setting to add.
	Setting string
	// Expired is when the token expired, if it has.
	Expired time.Time
	// Missing is the resource no setting names a variable for.
	Missing string
}

func (e *TokenEnvError) Error() string {
	switch {
	case e.Missing != "":
		setting := e.Setting
		if setting == "" {
			setting = "token_env"
		}
		return fmt.Sprintf("no environment variable is named for a token for %s. Set auth.%s", e.Missing, setting)
	case !e.Expired.IsZero():
		return fmt.Sprintf("the token in %s expired at %s. Put a new token in %s, then run the command again", e.Var, formatTime(e.Expired), e.Var)
	}
	return fmt.Sprintf("the environment variable %s is empty. auth.%s names it: put an access token in it", e.Var, e.Setting)
}

// envToken reads tokens from environment variables.
type envToken struct {
	vars map[string]string // setting to variable name, for the set ones
	// bySource is token_env_by_source: a source's name to a variable name.
	bySource map[string]string
	getenv   func(string) string
	now      func() time.Time
}

func newEnvToken(o Options) (*envToken, error) {
	e := &envToken{vars: map[string]string{}, bySource: map[string]string{}, getenv: o.Getenv, now: o.Now}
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
		if err := CheckTokenEnvName("auth."+k, v); err != nil {
			return nil, err
		}
		e.vars[k] = v
	}
	for src, v := range o.TokenEnvBySource {
		src, v = strings.TrimSpace(src), strings.TrimSpace(v)
		setting := "auth." + TokenEnvBySourceKey + "." + src
		if src == "" {
			return nil, &SettingError{What: "auth." + TokenEnvBySourceKey + " has a source with no name",
				Fix: "write each source as the agent names it, then the variable: token_env_by_source: { Logs: CM_LOGS_TOKEN }"}
		}
		if v == "" {
			return nil, &SettingError{What: setting + " is empty", Fix: "write the name of the environment variable that holds the token for " + src + ", like CM_LOGS_TOKEN"}
		}
		if err := CheckTokenEnvName(setting, v); err != nil {
			return nil, err
		}
		e.bySource[src] = v
	}
	if len(e.vars) == 0 && len(e.bySource) == 0 {
		return nil, &SettingError{What: "auth.method token needs auth.token_env", Fix: "name the environment variable that holds the access token: token_env: CM_TOKEN"}
	}
	return e, nil
}

// CheckTokenEnvName refuses a value that isn't the name of an environment
// variable: a token pasted in, or a name with other characters. setting is
// how the message names it, like auth.token_env. The value is never shown.
func CheckTokenEnvName(setting, v string) error {
	v = strings.TrimSpace(v)
	if LooksLikeJWT(v) {
		return &SettingError{What: setting + " holds a token, not the name of an environment variable", Fix: TokenEnvFix}
	}
	if !envName.MatchString(v) {
		return &SettingError{What: setting + " isn't the name of an environment variable", Fix: "use letters, digits and underscores, like CM_TOKEN"}
	}
	return nil
}

// audience is the setting whose variable holds tokens for scope, and the
// resource's name for a message.
func audience(scope string) (setting, resource string) {
	host := scope
	if u, err := url.Parse(scope); err == nil && u.Host != "" {
		host = u.Hostname()
	}
	host = strings.ToLower(host)
	switch {
	case host == "database.windows.net":
		return "sql_token_env", "SQL (https://database.windows.net)"
	case host == "api.loganalytics.io" || strings.HasSuffix(host, ".loganalytics.io") ||
		host == "api.loganalytics.azure.com" || strings.HasSuffix(host, ".loganalytics.azure.com"):
		return "kusto_token_env", "Log Analytics"
	case strings.Contains(host, "kusto"):
		return "kusto_token_env", "Kusto"
	}
	return "token_env", resourceOf(scope)
}

// sourceVar is the variable token_env_by_source names for a source: its
// name as written, or else the one name that matches it ignoring case.
func (e *envToken) sourceVar(source string) (string, bool) {
	if source == "" {
		return "", false
	}
	if v, ok := e.bySource[source]; ok {
		return v, true
	}
	for k, v := range e.bySource {
		if strings.EqualFold(k, source) {
			return v, true
		}
	}
	return "", false
}

// pick says which variable to read for a scope and a source ("" for none),
// and the setting that names it. ok is false when none is named; then
// setting is the one to add and resource names what the token is for.
func (e *envToken) pick(scope, source string) (setting, name, resource string, ok bool) {
	if v, found := e.sourceVar(source); found {
		return TokenEnvBySourceKey + "." + source, v, "", true
	}
	k, res := audience(scope)
	v, found := e.vars[k]
	return k, v, res, found
}

// read gets the token in a variable. It doesn't check expiry.
func (e *envToken) read(setting string) (name, tok string, c claims) {
	return e.readVar(e.vars[setting])
}

func (e *envToken) readVar(name string) (string, string, claims) {
	tok := strings.TrimSpace(e.getenv(name))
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
	return e.token(scope, "")
}

// token reads the variable for a scope, or for a source when
// token_env_by_source names one for it.
func (e *envToken) token(scope, source string) (azcore.AccessToken, error) {
	k, name, res, ok := e.pick(scope, source)
	if !ok {
		return azcore.AccessToken{}, &TokenEnvError{Missing: res, Setting: k}
	}
	name, tok, c := e.readVar(name)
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
		parts = append(parts, e.describe(name, tok, c))
	}
	srcs := make([]string, 0, len(e.bySource))
	for s := range e.bySource {
		srcs = append(srcs, s)
	}
	sort.Strings(srcs)
	for _, s := range srcs {
		name, tok, c := e.readVar(e.bySource[s])
		parts = append(parts, e.describe(name, tok, c)+" for "+s)
	}
	return "read " + strings.Join(parts, "; ")
}

// describe says whether a variable holds a token and when it expires.
func (e *envToken) describe(name, tok string, c claims) string {
	switch {
	case tok == "":
		return name + " is empty"
	case c.Exp == 0:
		return name + ", with no expiry Countermark can read"
	case !e.now().Before(time.Unix(c.Exp, 0)):
		return fmt.Sprintf("%s, which expired at %s", name, formatTime(time.Unix(c.Exp, 0)))
	}
	return fmt.Sprintf("%s, which expires at %s", name, formatTime(time.Unix(c.Exp, 0)))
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
