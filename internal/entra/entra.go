// Package entra signs in to Microsoft Entra ID for Fabric, Power BI and the
// Fabric SQL endpoints.
//
// Service principals, environment credentials and the Azure CLI go through
// azidentity. People sign in through MSAL, the library azidentity is built
// on, so the token cache can live in the OS keychain on every platform
// Countermark ships for (see tokencache.go). The browser sign-in is the
// default; a device code is used with DeviceCode or when there's no browser
// (see browser.go).
package entra

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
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
// scopes only; these are asked for one at a time, when a definition is read.
const (
	ScopeAgentDefinition = "https://api.fabric.microsoft.com/Item.ReadWrite.All"
	ScopeModelDefinition = "https://api.fabric.microsoft.com/SemanticModel.ReadWrite.All"
)

// writeScopes are asked for only when needed, after Options.Consent agrees.
var writeScopes = map[string]bool{ScopeAgentDefinition: true, ScopeModelDefinition: true}

// ErrConsentDeclined is returned when the person chose not to grant a write scope.
var ErrConsentDeclined = errors.New("permission to read definitions was not granted")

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

// TenantFix is the command that names your directory, so a personal
// Microsoft account can sign in.
const TenantFix = "countermark init --force --tenant <directory ID>"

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
var Methods = []string{"user", "service-principal", "env", "azure-cli"}

// Options say how to sign in.
type Options struct {
	Method       string // user | service-principal | env | azure-cli
	TenantID     string
	ClientID     string
	ClientSecret string
	// CertPath is a PEM or PKCS#12 file for a service principal.
	CertPath     string
	CertPassword string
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
}

// Token gets a token for one scope.
func (c *Credential) Token(ctx context.Context, scope string) (string, error) {
	if writeScopes[scope] && c.user == nil {
		// Apps get their permissions from the app registration: .default.
		scope = ScopeFabric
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

// IsServicePrincipal reports whether tokens belong to an app, not a person.
// Environment credentials count as one unless they hold a user name.
func (c *Credential) IsServicePrincipal() bool {
	switch c.method {
	case "service-principal":
		return true
	case "env":
		return os.Getenv("AZURE_USERNAME") == ""
	}
	return false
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
	if PersonalAccount(e) {
		return fmt.Sprintf("sign-in with auth.method %s failed: Microsoft takes only work or school accounts unless you name your directory, and this is a personal Microsoft account. Run: %s. %s",
			e.Method, TenantFix, TenantWhere)
	}
	if NotInTenant(e) {
		return fmt.Sprintf("sign-in with auth.method %s failed: your account isn't in the directory %s. Check auth.tenant in countermark.yaml is the directory that holds your Azure subscription. %s",
			e.Method, e.Tenant, TenantWhere)
	}
	return fmt.Sprintf("sign-in with auth.method %s failed: %s", e.Method, summary(e.Err.Error()))
}

// summary picks the useful part of a sign-in error. MSAL's errors start
// with a header like "server response error:" and put the reason below it.
func summary(s string) string {
	if strings.Contains(s, "expired_token") || strings.Contains(s, "AADSTS70020") {
		return "the sign-in code expired before it was used"
	}
	if strings.Contains(s, "authorization_declined") || strings.Contains(s, "AADSTS70016") {
		return "the sign-in was declined"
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

// New builds a credential.
func New(o Options) (*Credential, error) {
	switch o.Method {
	case "", "user":
		u, err := newUser(o)
		if err != nil {
			return nil, err
		}
		return &Credential{cred: u, method: "user", user: u}, nil
	case "service-principal":
		if o.TenantID == "" || o.ClientID == "" {
			return nil, errors.New("a service principal needs auth.tenant and auth.client_id")
		}
		var opts *azidentity.ClientSecretCredentialOptions
		if o.Authority != "" {
			opts = &azidentity.ClientSecretCredentialOptions{ClientOptions: azcore.ClientOptions{Cloud: cloudFor(o.Authority)}}
		}
		if o.CertPath != "" {
			b, err := os.ReadFile(o.CertPath)
			if err != nil {
				return nil, fmt.Errorf("can't read auth.certificate: %w", err)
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
			return nil, errors.New("a service principal needs auth.client_secret or auth.certificate")
		}
		c, err := azidentity.NewClientSecretCredential(o.TenantID, o.ClientID, o.ClientSecret, opts)
		if err != nil {
			return nil, err
		}
		return &Credential{cred: c, method: o.Method}, nil
	case "env":
		c, err := azidentity.NewEnvironmentCredential(nil)
		if err != nil {
			return nil, fmt.Errorf("environment credentials aren't set: %s", firstLine(err.Error()))
		}
		return &Credential{cred: c, method: o.Method}, nil
	case "azure-cli":
		c, err := azidentity.NewAzureCLICredential(&azidentity.AzureCLICredentialOptions{TenantID: o.TenantID})
		if err != nil {
			return nil, err
		}
		return &Credential{cred: c, method: o.Method}, nil
	}
	return nil, fmt.Errorf("auth.method %q doesn't work with this platform. Use %s", o.Method, strings.Join(Methods, ", "))
}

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

	mu sync.Mutex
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
		for _, a := range accts {
			if r, err := u.client.AcquireTokenSilent(ctx, opts.Scopes, public.WithSilentAccount(a)); err == nil {
				return azcore.AccessToken{Token: r.AccessToken, ExpiresOn: r.ExpiresOn}, nil
			}
		}
	}
	for _, sc := range opts.Scopes {
		if writeScopes[sc] && u.consent != nil {
			if err := u.consent(sc); err != nil {
				return azcore.AccessToken{}, err
			}
		}
	}
	r, err := u.interactive(ctx, opts.Scopes)
	if err != nil {
		return azcore.AccessToken{}, err
	}
	return azcore.AccessToken{Token: r.AccessToken, ExpiresOn: r.ExpiresOn}, nil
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
