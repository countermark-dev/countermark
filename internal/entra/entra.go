// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package entra signs in to Microsoft Entra ID for Fabric, Power BI and the
// Fabric SQL endpoints.
//
// Service principals, environment credentials and the Azure CLI go through
// azidentity. auth.method token takes tokens the caller already has, from
// environment variables (see envtoken.go). People sign in through MSAL, the library azidentity is built
// on, so the token cache can live in the OS keychain on every platform
// Countermark ships for (see tokencache.go). The browser sign-in is the
// default; a device code is used with DeviceCode or when there's no browser
// (see browser.go).
package entra

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
)

// Scopes Countermark asks for.
const (
	ScopeFabric  = "https://api.fabric.microsoft.com/.default"
	ScopePowerBI = "https://analysis.windows.net/powerbi/api/.default"
	// ScopeFoundry is for Microsoft Foundry project endpoints. The Foundry
	// REST reference (read 2026-12-10) names https://ai.azure.com/.default.
	ScopeFoundry = "https://ai.azure.com/.default"
)

// Write scopes. Countermark only reads, but Microsoft's API for reading an
// item's definition asks for write permission. People sign in with read
// scopes only; these are asked for when a definition is first read, both in
// one sign-in, and only if Options.Consent agrees.
const (
	ScopeAgentDefinition = "https://api.fabric.microsoft.com/Item.ReadWrite.All"
	ScopeModelDefinition = "https://api.fabric.microsoft.com/SemanticModel.ReadWrite.All"
)

// writeScopes are asked for only when needed, after Options.Consent agrees.
var writeScopes = map[string]bool{ScopeAgentDefinition: true, ScopeModelDefinition: true}

// ErrConsentDeclined is returned when the person chose not to grant a write scope.
var ErrConsentDeclined = errors.New("permission to read definitions was not granted")

// ErrWriteNotAsked is returned when a write scope wasn't granted before and
// Countermark didn't ask for it: there was no one to ask, or the command
// never asks. It matches ErrConsentDeclined.
var ErrWriteNotAsked = fmt.Errorf("%w: Countermark didn't ask for it", ErrConsentDeclined)

// allWriteScopes is every write scope, asked for together.
func allWriteScopes() []string { return []string{ScopeAgentDefinition, ScopeModelDefinition} }

// DefaultClientID is Countermark's own multi-tenant public client app, used
// for device code sign-in. auth.client_id changes it.
const DefaultClientID = "442b8782-aad0-464a-85e5-f3ec62769dd1"

// FallbackClientID is the Azure CLI's public client. doctor suggests it when
// a tenant blocks Countermark's app or needs an admin to consent to it.
const FallbackClientID = "04b07795-8ddb-461a-bbee-02f9e1bf7b46"

// AppBlocked reports whether a sign-in failed because the tenant doesn't
// allow the app: it needs admin consent, is blocked, or isn't known there.
func AppBlocked(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	for _, code := range []string{"AADSTS65001", "AADSTS90094", "AADSTS90099", "AADSTS50105", "AADSTS700016", "AADSTS7000112", "AADSTS65004"} {
		if strings.Contains(s, code) {
			return true
		}
	}
	return false
}

// SharedTenant is where people sign in when auth.tenant isn't set. Microsoft
// takes only work and school accounts there.
const SharedTenant = "organizations"

// ConsumerTenant is the home directory of every personal Microsoft account.
const ConsumerTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

// SignOutCommand forgets saved sign-ins, so the next run asks who to sign in as.
const SignOutCommand = "countermark auth signout"

// TenantFix is the command that names your directory, so a personal
// Microsoft account can sign in.
const TenantFix = "countermark init --tenant <directory ID>"

// TenantWhere says where to find the directory ID.
const TenantWhere = "Your directory ID is the Tenant ID on the Overview page of Microsoft Entra ID in the Azure portal, or run: az account show --query tenantId -o tsv"

// PersonalAccount reports whether Microsoft turned away a personal Microsoft
// account (outlook.com, hotmail.com, live.com) on the shared endpoint.
func PersonalAccount(err error) bool {
	if err == nil {
		return false
	}
	var s string
	var ae *AuthError
	if errors.As(err, &ae) {
		if ae.Tenant != "" && ae.Tenant != SharedTenant {
			return false
		}
		s = ae.Err.Error()
	} else {
		s = err.Error()
	}
	return strings.Contains(s, "AADSTS500200") || (strings.Contains(s, "AADSTS50020") && strings.Contains(s, "live.com"))
}

// NotInTenant reports whether the account isn't in the directory named by
// auth.tenant.
func NotInTenant(err error) bool {
	var ae *AuthError
	return errors.As(err, &ae) && ae.Tenant != "" && ae.Tenant != SharedTenant && strings.Contains(ae.Err.Error(), "AADSTS50020")
}

// ClientID is the app the credential signs in with, for user sign-in.
func (c *Credential) ClientID() string {
	if c.user == nil {
		return ""
	}
	return c.user.clientID
}

// Methods are the values of auth.method this package understands.
var Methods = []string{"user", "service-principal", "env", "azure-cli", "token"}

// Options say how to sign in.
type Options struct {
	Method       string // user | service-principal | env | azure-cli | token
	TenantID     string
	ClientID     string
	ClientSecret string
	// CertPath is a PEM or PKCS#12 file for a service principal.
	CertPath     string
	CertPassword string
	// TokenEnv, SQLTokenEnv and KustoTokenEnv name the environment
	// variables that hold tokens, for auth.method token. SQLTokenEnv is for
	// https://database.windows.net, KustoTokenEnv for Kusto and Log
	// Analytics, and TokenEnv for everything else.
	TokenEnv, SQLTokenEnv, KustoTokenEnv string
	// TokenEnvBySource maps a source's name to the variable that holds the
	// token for its queries (auth.token_env_by_source).
	TokenEnvBySource map[string]string
	// Getenv reads environment variables. Nil means os.Getenv.
	Getenv func(string) string
	// Now is the time tokens are checked against. Nil means time.Now.
	Now func() time.Time
	// Prompt shows sign-in messages: the browser link or the device code.
	// It must not block.
	Prompt func(msg string)
	// DeviceCode signs in with a device code instead of the browser.
	DeviceCode bool
	// OpenBrowser opens a URL. Nil means the system browser.
	OpenBrowser func(url string) error
	// NoBrowser says why there's no browser, or "". Nil means NoBrowser.
	NoBrowser func() string
	// SignInTimeout limits a sign-in. Zero means DefaultSignInTimeout.
	SignInTimeout time.Duration
	// CacheDir holds the encrypted token cache. Empty means no cache file.
	CacheDir string
	// Keyring stores the cache key. Nil means the OS keychain.
	Keyring Keyring
	// Authority overrides https://login.microsoftonline.com, for tests.
	Authority string
	// HTTP is used for user sign-in. Nil means the default client.
	HTTP *http.Client
	// Consent is called before a sign-in that asks for a write scope. An
	// error stops it. Nil means go ahead.
	Consent func(scope string) error
}

// Tokens gets access tokens for a scope.
type Tokens interface {
	Token(ctx context.Context, scope string) (string, error)
}

// Credential is Tokens plus what doctor needs to know.
type Credential struct {
	cred   azcore.TokenCredential
	method string
	user   *userCred
	env    *envToken
}

// Token gets a token for one scope.
func (c *Credential) Token(ctx context.Context, scope string) (string, error) {
	if writeScopes[scope] && c.user == nil {
		// Apps get their permissions from the app registration: .default.
		scope = ScopeFabric
	}
	if c.method == "azure-cli" {
		// The Azure SDK stops az after 10 seconds unless the call has a
		// deadline of its own, and az often takes longer on a cold start.
		if _, ok := ctx.Deadline(); !ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Minute)
			defer cancel()
		}
	}
	t, err := c.cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{scope}})
	var te *TimeoutError
	if errors.Is(err, ErrConsentDeclined) || errors.As(err, &te) {
		return "", err
	}
	if err != nil {
		ae := &AuthError{Method: c.method, Err: err}
		if c.user != nil {
			ae.Tenant = c.user.tenant
		}
		return "", ae
	}
	return t.Token, nil
}

// Method is the sign-in method in use.
func (c *Credential) Method() string { return c.method }

// ForSource gives the tokens for one source's queries. With auth.method
// token and auth.token_env_by_source naming a variable for the source,
// they come from that variable. Otherwise they're c's own.
func (c *Credential) ForSource(name string) Tokens {
	if c.env == nil {
		return c
	}
	if _, ok := c.env.sourceVar(name); !ok {
		return c
	}
	return &sourceTokens{c: c, source: name}
}

// TokenSetting says, for auth.method token, which setting and variable a
// token for scope and source is read from, like "CM_KUSTO_TOKEN
// (auth.kusto_token_env)". Empty for other methods, or when none is named.
func (c *Credential) TokenSetting(scope, source string) string {
	if c.env == nil {
		return ""
	}
	k, name, _, ok := c.env.pick(scope, source)
	if !ok {
		return ""
	}
	return name + " (auth." + k + ")"
}

// sourceTokens reads one source's variable, for every resource.
type sourceTokens struct {
	c      *Credential
	source string
}

func (s *sourceTokens) Token(_ context.Context, scope string) (string, error) {
	t, err := s.c.env.token(scope, s.source)
	if err != nil {
		return "", &AuthError{Method: s.c.method, Err: err}
	}
	return t.Token, nil
}

// IsServicePrincipal reports whether tokens belong to an app, not a person.
// Environment credentials count as one unless they hold a user name.
func (c *Credential) IsServicePrincipal() bool {
	switch c.method {
	case "service-principal":
		return true
	case "env":
		return os.Getenv("AZURE_USERNAME") == ""
	case "token":
		return c.env != nil && c.env.main().IDType == "app"
	}
	return false
}

// TokenDetail says, for auth.method token, which environment variables are
// named and when the token in each expires. It never holds a token. Empty
// for other methods.
func (c *Credential) TokenDetail() string {
	if c.env == nil {
		return ""
	}
	return c.env.detail()
}

// CacheStatus says where user tokens are kept, for doctor. Empty for other methods.
func (c *Credential) CacheStatus() (saved bool, detail string) {
	if c.user == nil {
		return false, ""
	}
	return c.user.cache.status()
}

// AuthError is a failed sign-in.
type AuthError struct {
	Method string
	// Tenant is where a person signed in: a directory, or SharedTenant.
	Tenant string
	Err    error
}

func (e *AuthError) Error() string {
	var te *TokenEnvError
	if errors.As(e.Err, &te) {
		return fmt.Sprintf("sign-in with auth.method %s failed: %s", e.Method, te.Error())
	}
	if PersonalAccount(e) {
		return fmt.Sprintf("sign-in with auth.method %s failed: Microsoft takes only work or school accounts unless you name your directory, and this is a personal Microsoft account. Run: %s. %s",
			e.Method, TenantFix, TenantWhere)
	}
	if NotInTenant(e) {
		return fmt.Sprintf("sign-in with auth.method %s failed: your account isn't in the directory %s. Check auth.tenant in countermark.yaml is the directory that holds your Azure subscription. %s",
			e.Method, e.Tenant, TenantWhere)
	}
	var ne *NetworkError
	if errors.As(e.Err, &ne) || isNetwork(e.Err) {
		return fmt.Sprintf("sign-in with auth.method %s failed: %s", e.Method, (&NetworkError{}).Error())
	}
	return fmt.Sprintf("sign-in with auth.method %s failed: %s", e.Method, summary(e.Err.Error()))
}

// plainRefusals are Microsoft's common refusals, in plain words with the fix.
var plainRefusals = []struct{ code, text string }{
	{"AADSTS50076", "your organization needs multi-factor sign-in. Run the command again in a terminal with a browser, and finish signing in there"},
	{"AADSTS50079", "your organization needs multi-factor sign-in. Run the command again in a terminal with a browser, and finish signing in there"},
	{"AADSTS53003", "your organization's Conditional Access policy blocked this sign-in. Ask IT to allow Countermark on this device, or use auth.method azure-cli"},
	{"AADSTS7000215", "auth.client_secret is wrong. Use the secret's value, not its ID"},
	{"AADSTS7000222", "auth.client_secret has expired. Make a new one for the app"},
	{"AADSTS700016", "auth.client_id isn't an app in this directory. Check auth.client_id and auth.tenant"},
	{"AADSTS90002", "auth.tenant isn't a directory Microsoft knows. " + TenantWhere},
	{"AADSTS700082", "your saved sign-in expired. Run the command again to sign in"},
	{"AADSTS50173", "your saved sign-in is no longer valid. Run the command again to sign in"},
}

var errorDescription = regexp.MustCompile(`"error_description"\s*:\s*"((?:[^"\\]|\\.)*)"`)

// NetworkError is a sign-in that couldn't reach Microsoft at all.
type NetworkError struct{ Err error }

func (e *NetworkError) Error() string {
	return "can't reach Microsoft's sign-in (login.microsoftonline.com). Check your network or proxy, then run the command again"
}

func (e *NetworkError) Unwrap() error { return e.Err }

// isNetwork reports whether an error is a connection that never happened.
func isNetwork(err error) bool {
	if err == nil {
		return false
	}
	var ne *net.OpError
	var de *net.DNSError
	if errors.As(err, &ne) || errors.As(err, &de) {
		return true
	}
	s := err.Error()
	for _, k := range []string{"dial tcp", "no such host", "connectex:", "proxyconnect", "connection refused", "network is unreachable", "i/o timeout"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// summary picks the useful part of a sign-in error, in plain words. MSAL's
// errors start with a header like "server response error:" and put the
// reason below it, often as JSON with trace IDs.
func summary(s string) string {
	if strings.Contains(s, "expired_token") || strings.Contains(s, "AADSTS70020") {
		return "the sign-in code expired before it was used"
	}
	if strings.Contains(s, "authorization_declined") || strings.Contains(s, "AADSTS70016") {
		return "the sign-in was declined"
	}
	for _, r := range plainRefusals {
		if strings.Contains(s, r.code) {
			return r.text
		}
	}
	switch {
	case strings.Contains(s, "AzureCLICredential") && strings.Contains(s, "executable not found"):
		return "the Azure CLI isn't installed. Get it from https://aka.ms/installazurecli, then run: az login"
	case strings.Contains(s, "AzureCLICredential") && strings.Contains(s, "az login"):
		return "the Azure CLI isn't signed in. Run: az login"
	case strings.Contains(s, "AzureCLICredential") && strings.Contains(s, "exit status") && !strings.Contains(s, "AADSTS"):
		return "the Azure CLI didn't answer in time. Check it works: az account get-access-token"
	case strings.Contains(s, "invalid_grant"):
		return "your saved sign-in is no longer valid. Run the command again to sign in"
	}
	if m := errorDescription.FindStringSubmatch(s); m != nil {
		s = strings.ReplaceAll(m[1], `\"`, `"`)
	}
	if i := strings.Index(s, " Trace ID:"); i > 0 {
		s = s[:i]
	}
	if i := strings.Index(s, "To troubleshoot, visit"); i > 0 {
		s = strings.TrimRight(s[:i], " .")
	}
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "---") {
			lines = append(lines, l)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "AADSTS") {
			return l
		}
	}
	if len(lines) == 0 {
		return strings.TrimSpace(s)
	}
	if strings.HasSuffix(lines[0], ":") && len(lines) > 1 {
		return lines[0] + " " + lines[1]
	}
	return lines[0]
}

func (e *AuthError) Unwrap() error { return e.Err }

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "---") {
			return l
		}
	}
	return s
}

// TenantProblem says what's wrong with a directory name, or "".
func TenantProblem(tenant string) string {
	switch strings.ToLower(tenant) {
	case "organizations", "common", "consumers":
		return "auth.tenant needs your own directory, not " + tenant
	}
	for _, r := range tenant {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return fmt.Sprintf("auth.tenant %q isn't a directory ID: it's a GUID, or a domain like contoso.onmicrosoft.com", tenant)
		}
	}
	return ""
}

// New builds a credential.
func New(o Options) (*Credential, error) {
	if o.TenantID != "" {
		if p := TenantProblem(o.TenantID); p != "" {
			return nil, &SettingError{What: p, Fix: TenantWhere}
		}
	}
	if len(o.TokenEnvBySource) > 0 && o.Method != "token" {
		return nil, &SettingError{What: "auth." + TokenEnvBySourceKey + " works only with auth.method token",
			Fix: "set auth.method: token, or take out " + TokenEnvBySourceKey}
	}
	switch o.Method {
	case "", "user":
		u, err := newUser(o)
		if err != nil {
			return nil, err
		}
		return &Credential{cred: u, method: "user", user: u}, nil
	case "service-principal":
		if o.TenantID == "" || o.ClientID == "" {
			return nil, &SettingError{What: "a service principal needs auth.tenant and auth.client_id", Fix: "set both under auth: in countermark.yaml"}
		}
		var opts *azidentity.ClientSecretCredentialOptions
		if o.Authority != "" {
			opts = &azidentity.ClientSecretCredentialOptions{ClientOptions: azcore.ClientOptions{Cloud: cloudFor(o.Authority)}}
		}
		if o.CertPath != "" {
			b, err := os.ReadFile(o.CertPath)
			if err != nil {
				return nil, &SettingError{What: "can't read auth.certificate: " + err.Error(), Fix: "check the path in auth.certificate, relative to the folder you run countermark in"}
			}
			var pw []byte
			if o.CertPassword != "" {
				pw = []byte(o.CertPassword)
			}
			certs, key, err := azidentity.ParseCertificates(b, pw)
			if err != nil {
				return nil, fmt.Errorf("can't read auth.certificate: %w", err)
			}
			var co *azidentity.ClientCertificateCredentialOptions
			if opts != nil {
				co = &azidentity.ClientCertificateCredentialOptions{ClientOptions: opts.ClientOptions}
			}
			c, err := azidentity.NewClientCertificateCredential(o.TenantID, o.ClientID, certs, key, co)
			if err != nil {
				return nil, err
			}
			return &Credential{cred: c, method: o.Method}, nil
		}
		if o.ClientSecret == "" {
			return nil, &SettingError{What: "a service principal needs auth.client_secret or auth.certificate", Fix: "set one under auth: in countermark.yaml, from an environment variable: client_secret: ${CLIENT_SECRET}"}
		}
		c, err := azidentity.NewClientSecretCredential(o.TenantID, o.ClientID, o.ClientSecret, opts)
		if err != nil {
			return nil, err
		}
		return &Credential{cred: c, method: o.Method}, nil
	case "env":
		c, err := azidentity.NewEnvironmentCredential(nil)
		if err != nil {
			return nil, &SettingError{What: "environment credentials aren't set: " + firstLine(err.Error()), Fix: "set AZURE_TENANT_ID, AZURE_CLIENT_ID and AZURE_CLIENT_SECRET"}
		}
		return &Credential{cred: c, method: o.Method}, nil
	case "token":
		e, err := newEnvToken(o)
		if err != nil {
			return nil, err
		}
		return &Credential{cred: e, method: o.Method, env: e}, nil
	case "azure-cli":
		c, err := azidentity.NewAzureCLICredential(&azidentity.AzureCLICredentialOptions{TenantID: o.TenantID})
		if err != nil {
			return nil, err
		}
		return &Credential{cred: c, method: o.Method}, nil
	}
	return nil, &SettingError{What: fmt.Sprintf("auth.method %q doesn't work with Microsoft sign-in", o.Method), Fix: "use one of: " + strings.Join(Methods, ", ")}
}

// SettingError is a sign-in setting that can't work, with its fix.
type SettingError struct{ What, Fix string }

func (e *SettingError) Error() string { return e.What }

// Static is a fixed token, for tests and fakes.
type Static string

// Token returns the fixed token.
func (s Static) Token(context.Context, string) (string, error) { return string(s), nil }

// userCred signs a person in, then reuses the cached account.
type userCred struct {
	client     public.Client
	cache      *tokenCache
	prompt     func(string)
	tenant     string
	clientID   string
	consent    func(string) error
	deviceCode bool
	open       func(string) error
	noBrowser  func() string
	timeout    time.Duration
	refused    error // why write scopes weren't granted, once Consent said no

	mu      sync.Mutex
	account string // who tokens are for, once known
	noted   string // the account a note was shown for
}

func newUser(o Options) (*userCred, error) {
	id := o.ClientID
	if id == "" {
		id = DefaultClientID
	}
	tenant := o.TenantID
	if tenant == "" {
		tenant = SharedTenant
	}
	base := o.Authority
	if base == "" {
		base = "https://login.microsoftonline.com"
	}
	tc := newTokenCache(o.CacheDir, o.Keyring)
	opts := []public.Option{public.WithAuthority(strings.TrimSuffix(base, "/") + "/" + tenant), public.WithCache(tc)}
	if o.Authority != "" {
		opts = append(opts, public.WithInstanceDiscovery(false))
	}
	if o.HTTP != nil {
		opts = append(opts, public.WithHTTPClient(o.HTTP))
	}
	c, err := public.New(id, opts...)
	if err != nil {
		return nil, err
	}
	prompt := o.Prompt
	if prompt == nil {
		prompt = func(msg string) { fmt.Fprintln(os.Stderr, msg) }
	}
	u := &userCred{client: c, cache: tc, prompt: prompt, tenant: tenant, clientID: id, consent: o.Consent,
		deviceCode: o.DeviceCode, open: o.OpenBrowser, noBrowser: o.NoBrowser, timeout: o.SignInTimeout}
	if u.open == nil {
		u.open = openURL
	}
	if u.noBrowser == nil {
		u.noBrowser = NoBrowser
	}
	if u.timeout <= 0 {
		u.timeout = DefaultSignInTimeout
	}
	return u, nil
}

// GetToken tries the cached account first, then asks the person to sign in.
// The lock stops parallel questions from starting several sign-ins.
func (u *userCred) GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	accts, err := u.client.Accounts(ctx)
	if err == nil {
		own, guests := savedAccounts(accts, u.tenant)
		list := own
		if len(own) == 0 {
			list = guests
		}
		for _, a := range list {
			if r, err := u.client.AcquireTokenSilent(ctx, opts.Scopes, public.WithSilentAccount(a)); err == nil {
				u.use(a.PreferredUsername, savedNote(a.PreferredUsername, len(own) == 0, len(list)))
				return azcore.AccessToken{Token: r.AccessToken, ExpiresOn: r.ExpiresOn}, nil
			}
		}
	}
	scopes := opts.Scopes
	for _, sc := range opts.Scopes {
		if !writeScopes[sc] {
			continue
		}
		// Asked once per run: a no stays a no for the other write scope.
		if u.refused != nil {
			return azcore.AccessToken{}, u.refused
		}
		if u.consent != nil {
			if err := u.consent(sc); err != nil {
				u.refused = err
				return azcore.AccessToken{}, err
			}
		}
		// Both write scopes in one sign-in, so reading a model's definition
		// after the agent's doesn't need another.
		scopes = allWriteScopes()
	}
	r, err := u.interactive(ctx, scopes)
	if err != nil {
		return azcore.AccessToken{}, err
	}
	u.use(r.Account.PreferredUsername, "")
	return azcore.AccessToken{Token: r.AccessToken, ExpiresOn: r.ExpiresOn}, nil
}

// savedAccounts picks the saved accounts that may sign in to tenant without
// asking. own are accounts whose home is that directory, or, when tenant is a
// domain, whose name is in it. guests come from another directory but signed
// in to this one before. Accounts from other directories are left out, so a
// run never signs in as someone from another tenant without asking.
func savedAccounts(accts []public.Account, tenant string) (own, guests []public.Account) {
	t := strings.ToLower(tenant)
	for _, a := range accts {
		home := ""
		if i := strings.LastIndex(a.HomeAccountID, "."); i >= 0 {
			home = strings.ToLower(a.HomeAccountID[i+1:])
		}
		switch {
		case t == SharedTenant:
			// Personal accounts can't sign in to "organizations".
			if home != ConsumerTenant {
				own = append(own, a)
			}
		case home == t, strings.Contains(t, ".") && strings.HasSuffix(strings.ToLower(a.PreferredUsername), "@"+t):
			own = append(own, a)
		case strings.EqualFold(a.Realm, t):
			guests = append(guests, a)
		}
	}
	return own, guests
}

// savedNote says which saved account a run uses when that might surprise:
// a guest from another directory, or one of several.
func savedNote(name string, guest bool, n int) string {
	switch {
	case guest:
		return fmt.Sprintf("Using the saved sign-in for %s, an account from another directory. To sign in as someone else, run: %s", name, SignOutCommand)
	case n > 1:
		return fmt.Sprintf("%d sign-ins are saved for this directory. Using %s. To sign in as someone else, run: %s", n, name, SignOutCommand)
	}
	return ""
}

// use records who tokens are for, and shows a note once per account.
func (u *userCred) use(name, note string) {
	u.account = name
	if note != "" && u.noted != name {
		u.noted = name
		u.prompt(note)
	}
}

// Account is who a person signed in as, once a token has been got. Empty
// for other methods.
func (c *Credential) Account() string {
	if c.env != nil {
		return c.env.main().account()
	}
	if c.user == nil {
		return ""
	}
	c.user.mu.Lock()
	defer c.user.mu.Unlock()
	return c.user.account
}

// KeychainError means the saved sign-in files are deleted but the OS keychain
// couldn't be reached to delete the key that encrypted them. The sign-ins are
// gone either way: without the files, the key opens nothing. Headless Linux
// machines and containers have no keychain service, so this is common there.
type KeychainError struct{ Err error }

func (e *KeychainError) Error() string { return firstLine(e.Err.Error()) }
func (e *KeychainError) Unwrap() error { return e.Err }

// ForgetSaved deletes saved sign-ins in dir: the Entra token cache, the other
// sealed files named, and the keychain key that encrypts them. It returns the
// files it removed. A nil ring uses the OS keychain. If only the keychain step
// fails, the error is a *KeychainError.
func ForgetSaved(dir string, ring Keyring, files ...string) ([]string, error) {
	if ring == nil {
		ring = osKeyring{}
	}
	var removed []string
	for _, f := range append([]string{cacheFile}, files...) {
		err := os.Remove(filepath.Join(dir, f))
		switch {
		case err == nil:
			removed = append(removed, f)
		case !errors.Is(err, os.ErrNotExist):
			return removed, err
		}
	}
	if err := ring.Delete(keyringService, keyringUser); err != nil && !errors.Is(err, ErrNoSecret) {
		return removed, &KeychainError{Err: err}
	}
	return removed, nil
}

// SignOut forgets cached accounts and deletes the cache.
func (c *Credential) SignOut(ctx context.Context) error {
	if c.user == nil {
		return nil
	}
	accts, _ := c.user.client.Accounts(ctx)
	for _, a := range accts {
		_ = c.user.client.RemoveAccount(ctx, a)
	}
	return c.user.cache.delete()
}
