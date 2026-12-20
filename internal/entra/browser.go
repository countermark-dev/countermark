// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
)

// DefaultSignInTimeout is how long a person has to finish signing in.
// A device code from Entra lasts 15 minutes, so this stays under it.
const DefaultSignInTimeout = 10 * time.Minute

// TimeoutError is a sign-in the person didn't finish in time.
type TimeoutError struct {
	After time.Duration
	// Shared is true when the sign-in was on SharedTenant, where a personal
	// Microsoft account is turned away and the person may have given up.
	Shared bool
}

func (e *TimeoutError) Error() string {
	n := Duration(e.After)
	msg := fmt.Sprintf("Sign-in timed out after %s. Run the command again and finish signing in within %s.", n, n)
	if e.Shared {
		msg += " If Microsoft said only work or school accounts can sign in, you used a personal Microsoft account: run " + TenantFix + ". " + TenantWhere
	}
	return msg
}

// personalHint is shown with the sign-in link on the shared endpoint.
const personalHint = "Personal Microsoft account (outlook.com, hotmail.com)? Microsoft takes only work or school accounts here. Press Ctrl+C and run: " + TenantFix

// Duration says a sign-in time limit in words: "10 minutes", "1 minute", "30 seconds".
func Duration(d time.Duration) string {
	if d >= time.Minute {
		m := int((d + 30*time.Second) / time.Minute)
		if m == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", m)
	}
	s := int((d + 500*time.Millisecond) / time.Second)
	if s == 1 {
		return "1 second"
	}
	return fmt.Sprintf("%d seconds", s)
}

// NoBrowser says why this machine can't show a browser sign-in, or "" if
// it can. It looks at the environment only: CI, SSH, containers and Linux
// without a display.
func NoBrowser() string {
	return noBrowser(os.Getenv, fileExists, runtime.GOOS)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func noBrowser(env func(string) string, exists func(string) bool, goos string) string {
	for _, k := range []string{"CI", "GITHUB_ACTIONS", "TF_BUILD", "GITLAB_CI", "BUILDKITE", "JENKINS_URL"} {
		if v := env(k); v != "" && v != "false" && v != "0" {
			return ciJob
		}
	}
	if env("SSH_CONNECTION") != "" || env("SSH_TTY") != "" || env("SSH_CLIENT") != "" {
		return "this is an SSH session"
	}
	if goos == "linux" {
		if exists("/.dockerenv") || exists("/run/.containerenv") || env("container") != "" {
			return "this is a container"
		}
		if env("DISPLAY") == "" && env("WAYLAND_DISPLAY") == "" && env("WSL_DISTRO_NAME") == "" {
			return "there is no display"
		}
	}
	return ""
}

const ciJob = "this looks like a CI job"

// ErrCIUser is a person's sign-in asked for in a CI job, where nobody can
// finish it. --device-code still allows it.
var ErrCIUser = errors.New("a CI job can't sign in as a person. Use auth.method service-principal, env or azure-cli, or add --device-code to sign in with a code anyway")

// errNoStart is a browser sign-in that couldn't begin: no browser opened,
// or the local address for the redirect couldn't be used.
type errNoStart struct{ err error }

func (e *errNoStart) Error() string { return firstLine(e.err.Error()) }

// browserSignIn signs in with the authorization code flow and PKCE. Entra
// sends the code back to http://localhost on a free port, which the app
// registration allows for public clients.
func (u *userCred) browserSignIn(ctx context.Context, scopes []string) (public.AuthResult, error) {
	opened := false
	open := func(url string) error {
		if err := u.open(url); err != nil {
			return err
		}
		opened = true
		u.prompt(fmt.Sprintf("Opening your browser to sign in to Microsoft. Finish within %s. If it doesn't open, go to:\n  %s", Duration(u.timeout), url))
		u.hint()
		return nil
	}
	opts := []public.AcquireInteractiveOption{public.WithRedirectURI("http://localhost"), public.WithOpenURL(open)}
	r, err := u.client.AcquireTokenInteractive(ctx, scopes, opts...)
	if err != nil && isNetwork(err) {
		return r, &NetworkError{Err: err}
	}
	if err != nil && !opened && ctx.Err() == nil {
		return r, &errNoStart{err}
	}
	return r, err
}

// deviceSignIn shows a code to enter at microsoft.com/devicelogin.
func (u *userCred) deviceSignIn(ctx context.Context, scopes []string) (public.AuthResult, error) {
	dc, err := u.client.AcquireTokenByDeviceCode(ctx, scopes)
	if err != nil {
		if isNetwork(err) {
			return public.AuthResult{}, &NetworkError{Err: err}
		}
		return public.AuthResult{}, err
	}
	res := dc.Result
	if res.UserCode != "" && res.VerificationURL != "" {
		u.prompt(fmt.Sprintf("To sign in, open %s and enter the code %s. Finish within %s.", res.VerificationURL, res.UserCode, Duration(u.timeout)))
	} else {
		u.prompt(fmt.Sprintf("%s Finish within %s.", res.Message, Duration(u.timeout)))
	}
	u.hint()
	return dc.AuthenticationResult(ctx)
}

// hint says what to do with a personal account, on the shared endpoint only.
func (u *userCred) hint() {
	if u.tenant == SharedTenant {
		u.prompt(personalHint)
	}
}

// interactive signs a person in: in the browser when it can, else with a
// device code, and says in one line why it fell back.
func (u *userCred) interactive(parent context.Context, scopes []string) (public.AuthResult, error) {
	ctx, cancel := context.WithTimeout(parent, u.timeout)
	defer cancel()
	r, err := u.signIn(ctx, scopes)
	if err != nil && parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return r, &TimeoutError{After: u.timeout, Shared: u.tenant == SharedTenant}
	}
	return r, err
}

func (u *userCred) signIn(ctx context.Context, scopes []string) (public.AuthResult, error) {
	if u.deviceCode {
		return u.deviceSignIn(ctx, scopes)
	}
	if why := u.noBrowser(); why != "" {
		if why == ciJob {
			// Nobody is there to enter a code: say so now, not in 10 minutes.
			return public.AuthResult{}, ErrCIUser
		}
		u.prompt(fmt.Sprintf("Signing in with a device code, because %s.", why))
		return u.deviceSignIn(ctx, scopes)
	}
	r, err := u.browserSignIn(ctx, scopes)
	var ns *errNoStart
	if errors.As(err, &ns) {
		u.prompt(fmt.Sprintf("Couldn't start the browser sign-in (%s), so signing in with a device code instead.", ns.Error()))
		return u.deviceSignIn(ctx, scopes)
	}
	return r, err
}

// openURL opens a URL in the system browser.
func openURL(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	return cmd.Start()
}
