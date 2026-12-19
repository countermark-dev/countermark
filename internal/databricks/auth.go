// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/entra"

	"github.com/countermark-dev/countermark/internal/netx"
)

// AzureDatabricksScope is the Entra ID scope for Azure Databricks. The
// application ID is the same in every Azure cloud.
const AzureDatabricksScope = "2ff814a6-3304-4ab8-85cb-cd0e6f879c1d/.default"

// UserClientID is the OAuth client every Databricks workspace has for
// user sign-in from tools. Its redirect URL is http://localhost:8020.
const UserClientID = "databricks-cli"

// StaticToken is a personal access token.
type StaticToken string

// Token returns the token.
func (s StaticToken) Token(context.Context) (string, error) {
	if s == "" {
		return "", errors.New("the access token is empty")
	}
	return string(s), nil
}

type cached struct {
	mu  sync.Mutex
	tok string
	exp time.Time
}

func (c *cached) get() (string, bool) {
	if c.tok != "" && time.Until(c.exp) > time.Minute {
		return c.tok, true
	}
	return "", false
}

type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

// postForm asks the token endpoint for a token. A dropped connection is
// retried for client credentials, which only issue another token. A
// refresh token may be replaced when it's used, and a sign-in code works
// once, so those are sent again only if they never reached Databricks.
func postForm(ctx context.Context, hc *http.Client, u string, form url.Values, basic [2]string) (*tokenAnswer, error) {
	if hc == nil {
		hc = &http.Client{Timeout: time.Minute}
	}
	repeatable := form.Get("grant_type") == "client_credentials"
	var res *http.Response
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if basic[0] != "" {
			req.SetBasicAuth(basic[0], basic[1])
		}
		res, err = hc.Do(req)
		if err == nil {
			break
		}
		if attempt >= netx.Retries || !netx.Retry(ctx, err, repeatable) {
			if netx.CutOff(err) {
				return nil, netx.Plain("Databricks", err)
			}
			if p := netx.Explain(err, netx.Target{URL: u, Setting: "agent.workspace"}); p != nil {
				return nil, p
			}
			return nil, fmt.Errorf("can't reach the sign-in endpoint: %w", err)
		}
		if err := waitCtx(ctx, netx.Backoff(attempt)); err != nil {
			return nil, err
		}
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var t tokenAnswer
	_ = json.Unmarshal(b, &t)
	if res.StatusCode != http.StatusOK || t.AccessToken == "" {
		msg := t.Description
		if msg == "" {
			msg = t.Error
		}
		if msg == "" {
			msg = res.Status
		}
		return &t, &AuthError{Status: res.StatusCode, Code: t.Error, Message: msg}
	}
	if t.ExpiresIn == 0 {
		t.ExpiresIn = 3600
	}
	return &t, nil
}

// AuthError is a refused sign-in.
type AuthError struct {
	Status        int
	Code, Message string
}

func (e *AuthError) Error() string { return "sign-in failed: " + e.Message }

// ClientCredentials is OAuth machine-to-machine sign-in for a service
// principal: client_credentials at the workspace's /oidc/v1/token, with the
// client ID and secret as basic auth and scope all-apis.
type ClientCredentials struct {
	Host, ClientID, Secret string
	HTTP                   *http.Client
	c                      cached
}

// Token returns a token, getting a new one shortly before it expires.
func (cc *ClientCredentials) Token(ctx context.Context) (string, error) {
	cc.c.mu.Lock()
	defer cc.c.mu.Unlock()
	if t, ok := cc.c.get(); ok {
		return t, nil
	}
	if cc.ClientID == "" || cc.Secret == "" {
		return "", errors.New("a service principal needs client_id and client_secret")
	}
	t, err := postForm(ctx, cc.HTTP, NormalizeHost(cc.Host)+"/oidc/v1/token",
		url.Values{"grant_type": {"client_credentials"}, "scope": {"all-apis"}}, [2]string{cc.ClientID, cc.Secret})
	if err != nil {
		return "", err
	}
	cc.c.tok, cc.c.exp = t.AccessToken, time.Now().Add(time.Duration(t.ExpiresIn)*time.Second)
	return cc.c.tok, nil
}

// UserOAuth is OAuth user-to-machine sign-in: the authorization code flow
// with PKCE, in the browser, through the workspace's databricks-cli client.
// The refresh token is kept in an encrypted file, so the next run doesn't
// open the browser.
type UserOAuth struct {
	Host string
	HTTP *http.Client
	// Store keeps refresh tokens by host. Nil keeps them for the run only.
	Store *entra.SealedFile
	// Open opens a URL in the browser. Prompt shows a line to the person.
	Open   func(u string) error
	Prompt func(msg string)
	// Port is where the browser comes back to: 8020 unless set.
	Port int
	// Wait is how long to wait for the browser. Five minutes unless set.
	Wait time.Duration
	// NoBrowser says why there's no browser here, or "". Nil means entra.NoBrowser.
	NoBrowser func() string
	c         cached
}

type savedTokens map[string]string // host to refresh token

func (u *UserOAuth) load() savedTokens {
	s := savedTokens{}
	if u.Store != nil {
		if b := u.Store.Load(); b != nil {
			_ = json.Unmarshal(b, &s)
		}
	}
	return s
}

func (u *UserOAuth) save(refresh string) {
	if u.Store == nil || refresh == "" {
		return
	}
	s := u.load()
	s[NormalizeHost(u.Host)] = refresh
	b, _ := json.Marshal(s)
	u.Store.Save(b)
}

// Token returns a token: from memory, then from the saved refresh token,
// then by signing in in the browser.
func (u *UserOAuth) Token(ctx context.Context) (string, error) {
	u.c.mu.Lock()
	defer u.c.mu.Unlock()
	if t, ok := u.c.get(); ok {
		return t, nil
	}
	host := NormalizeHost(u.Host)
	if rt := u.load()[host]; rt != "" {
		t, err := postForm(ctx, u.HTTP, host+"/oidc/v1/token", url.Values{"grant_type": {"refresh_token"},
			"client_id": {UserClientID}, "refresh_token": {rt}}, [2]string{})
		if err == nil {
			u.keep(t)
			return t.AccessToken, nil
		}
	}
	t, err := u.signIn(ctx, host)
	if err != nil {
		return "", err
	}
	u.keep(t)
	return t.AccessToken, nil
}

func (u *UserOAuth) keep(t *tokenAnswer) {
	u.c.tok, u.c.exp = t.AccessToken, time.Now().Add(time.Duration(t.ExpiresIn)*time.Second)
	u.save(t.RefreshToken)
}

// CacheStatus says whether the sign-in is kept between runs.
func (u *UserOAuth) CacheStatus() (bool, string) {
	if u.Store == nil {
		return false, "the sign-in is kept for this run only"
	}
	return u.Store.Status()
}

// reachable checks the workspace answers at all before a browser opens.
// Any HTTP answer will do: only a connection that never happens fails.
func reachable(ctx context.Context, c *http.Client, host string) error {
	if c == nil {
		c = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host+"/oidc/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return fmt.Errorf("agent.workspace %q isn't a URL: %w", host, err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach %s. Check agent.workspace is your workspace URL, like https://adb-1234567890123456.7.azuredatabricks.net, and your network", host)
	}
	_ = resp.Body.Close()
	return nil
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (u *UserOAuth) signIn(ctx context.Context, host string) (*tokenAnswer, error) {
	noBrowser := u.NoBrowser
	if noBrowser == nil {
		noBrowser = entra.NoBrowser
	}
	if why := noBrowser(); why != "" {
		// The browser comes back to localhost, which can't work here.
		return nil, fmt.Errorf("the Databricks browser sign-in can't work here, because %s. Use auth.method token, databricks-cli or service-principal", why)
	}
	// A mistyped workspace URL would open a dead page and wait for minutes.
	if err := reachable(ctx, u.HTTP, host); err != nil {
		return nil, err
	}
	port := u.Port
	if port == 0 {
		port = 8020
	}
	redirect := fmt.Sprintf("http://localhost:%d", port)
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, fmt.Errorf("can't listen on port %d for the browser sign-in (%w). Close what uses it, or use auth.method token or service-principal", port, err)
	}
	// Browsers may try ::1 for localhost first. Listen there too when we can.
	ln6, _ := net.Listen("tcp", fmt.Sprintf("[::1]:%d", port))

	verifier := randomString(32) // 43 characters
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	state := randomString(16)
	auth := host + "/oidc/v1/authorize?" + url.Values{
		"client_id": {UserClientID}, "response_type": {"code"}, "redirect_uri": {redirect},
		"scope": {"all-apis offline_access"}, "state": {state},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}.Encode()

	type result struct {
		code string
		err  error
	}
	done := make(chan result, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") == "" && q.Get("code") == "" && q.Get("error") == "" {
			http.NotFound(w, r)
			return
		}
		var res result
		switch {
		case q.Get("state") != state:
			res.err = errors.New("the browser came back from another sign-in")
		case q.Get("error") != "":
			res.err = &AuthError{Code: q.Get("error"), Message: strings.TrimSpace(q.Get("error") + ": " + q.Get("error_description"))}
		default:
			res.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if res.err != nil {
			_, _ = io.WriteString(w, "Sign-in didn't work. Go back to the terminal to see why.\n")
		} else {
			_, _ = io.WriteString(w, "Signed in to Countermark. You can close this tab.\n")
		}
		select {
		case done <- res:
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	if ln6 != nil {
		go func() { _ = srv.Serve(ln6) }()
	}
	defer func() { _ = srv.Close() }()

	wait := u.Wait
	if wait == 0 {
		wait = 5 * time.Minute
	}
	if u.Prompt != nil {
		u.Prompt("Sign in to " + host + " in your browser. Finish within " + entra.Duration(wait) + ". If it doesn't open, go to:\n  " + auth)
	}
	if u.Open != nil {
		_ = u.Open(auth)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var res result
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, &entra.TimeoutError{After: wait}
	case res = <-done:
	}
	if res.err != nil {
		return nil, res.err
	}
	return postForm(ctx, u.HTTP, host+"/oidc/v1/token", url.Values{"grant_type": {"authorization_code"},
		"client_id": {UserClientID}, "code": {res.code}, "redirect_uri": {redirect}, "code_verifier": {verifier}}, [2]string{})
}

// OpenBrowser opens a URL with the system's default browser.
func OpenBrowser(u string) error {
	var cmd *exec.Cmd
	switch {
	case isWindows():
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case isMac():
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	return cmd.Start()
}

// EntraTokens signs in to Azure Databricks with Microsoft Entra ID.
type EntraTokens struct{ T entra.Tokens }

// Token returns an Entra ID token for Azure Databricks.
func (e EntraTokens) Token(ctx context.Context) (string, error) {
	return e.T.Token(ctx, AzureDatabricksScope)
}

// CLITokens asks the Databricks CLI for a token: `databricks auth token`,
// which uses the CLI's own saved sign-in.
type CLITokens struct {
	Host    string
	Profile string
	// Run runs a command and returns its output; tests replace it.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	c   cached
}

// Token runs the CLI when the last token is near its end.
func (t *CLITokens) Token(ctx context.Context) (string, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	if tok, ok := t.c.get(); ok {
		return tok, nil
	}
	args := []string{"auth", "token"}
	if t.Profile != "" {
		args = append(args, "--profile", t.Profile)
	} else {
		args = append(args, "--host", NormalizeHost(t.Host))
	}
	run := t.Run
	if run == nil {
		run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).Output()
		}
	}
	out, err := run(ctx, "databricks", args...)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return "", fmt.Errorf("the Databricks CLI couldn't give a token: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		if errors.Is(err, exec.ErrNotFound) {
			return "", fmt.Errorf("the Databricks CLI isn't installed. Get it from https://docs.databricks.com/dev-tools/cli/install.html, then run: databricks auth login --host %s", NormalizeHost(t.Host))
		}
		return "", fmt.Errorf("the Databricks CLI couldn't give a token: %w. Run: databricks auth login --host %s", err, NormalizeHost(t.Host))
	}
	var a struct {
		AccessToken string    `json:"access_token"`
		Expiry      time.Time `json:"expiry"`
	}
	if err := json.Unmarshal(out, &a); err != nil || a.AccessToken == "" {
		return "", errors.New("the Databricks CLI gave no token")
	}
	if a.Expiry.IsZero() {
		a.Expiry = time.Now().Add(30 * time.Minute)
	}
	t.c.tok, t.c.exp = a.AccessToken, a.Expiry
	return a.AccessToken, nil
}

func waitCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
