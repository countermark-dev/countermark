// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/ui"
)

// SignInDir overrides where saved sign-ins live, for tests. Empty means the
// user cache folder.
var SignInDir = ""

// SignInKeyring overrides the OS keychain, for tests.
var SignInKeyring entra.Keyring

// savedSignIns are the files a sign-out removes besides the Entra token cache.
var savedSignIns = []string{"databricks-tokens.bin"}

func (a *App) authCmd() *cobra.Command {
	return withExamples(&cobra.Command{
		Use:       "auth signout",
		Short:     "Forgets saved sign-ins",
		Long:      "signout deletes the Microsoft and Databricks sign-ins Countermark saved, so the next command asks who to sign in as.",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"signout"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "signout" {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: fmt.Sprintf("%q isn't an auth command", args[0]), Why: []string{"auth has one command: signout."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "sign out with:", Command: entra.SignOutCommand}}}}
			}
			dir := SignInDir
			if dir == "" {
				base, err := os.UserCacheDir()
				if err != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{
						What: "Can't find the folder that holds saved sign-ins", Why: []string{err.Error()},
						Fixes: []ui.Fix{{Label: "Fix", Text: "set HOME (LocalAppData on Windows) so your user cache folder can be found, then try again"}}}}
				}
				dir = filepath.Join(base, "countermark")
			}
			removed, err := entra.ForgetSaved(dir, SignInKeyring, savedSignIns...)
			// No keychain (headless Linux, containers): the files are gone, so
			// a key left behind opens nothing. That's still a sign-out.
			var kerr *entra.KeychainError
			if errors.As(err, &kerr) {
				err = nil
			}
			if err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{
					What: "Can't delete the saved sign-ins", Why: []string{err.Error()},
					Fixes: []ui.Fix{{Label: "Fix", Text: "close any other countermark command that's running, then try again:", Command: entra.SignOutCommand}}}}
			}
			p := a.printer()
			if len(removed) == 0 {
				p.Line("%s No saved sign-ins. The next command asks you to sign in.", p.M.Ok())
			} else {
				p.Line("%s Signed out. The next command asks who to sign in as.", p.M.Ok())
			}
			if kerr != nil && len(removed) > 0 {
				p.Line("%s Couldn't reach the OS keychain to delete the key for the saved sign-ins. Without them it opens nothing: %s", p.M.Warn(), kerr.Error())
			}
			return nil
		},
	},
		Example{"Sign out, so the next command asks who to sign in as", "countermark auth signout"},
		Example{"Switch accounts: sign out, then sign in as someone else", "countermark auth signout && countermark doctor"},
	)
}
