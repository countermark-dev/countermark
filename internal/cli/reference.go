// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"sort"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Flag is one command-line flag, as the docs list it.
type Flag struct {
	Name      string `json:"name"`
	Shorthand string `json:"shorthand,omitempty"`
	Type      string `json:"type"`
	Default   string `json:"default,omitempty"`
	Usage     string `json:"usage"`
	When      string `json:"when"`
	Example   string `json:"example"`
	Platform  string `json:"platform,omitempty"`
}

// CommandRef is one command, as the docs list it.
type CommandRef struct {
	Name     string       `json:"name"`
	Usage    string       `json:"usage"`
	Short    string       `json:"short"`
	Long     string       `json:"long,omitempty"`
	Examples []Example    `json:"examples"`
	Flags    []Flag       `json:"flags,omitempty"`
	Commands []CommandRef `json:"commands,omitempty"`
}

// Reference lists every command and flag, for the website's reference
// pages. It reads the same command tree the CLI runs.
func Reference() (commands []CommandRef, global []Flag) {
	a := &App{}
	root := a.root()
	global = flags(root.PersistentFlags())
	for _, c := range root.Commands() {
		if c.Hidden || c.Name() == "help" {
			continue
		}
		commands = append(commands, commandRef(c))
	}
	return commands, global
}

func commandRef(c *cobra.Command) CommandRef {
	r := CommandRef{Name: c.Name(), Usage: c.UseLine(), Short: c.Short, Long: c.Long, Examples: examplesOf(c), Flags: flags(c.LocalNonPersistentFlags())}
	for _, sub := range c.Commands() {
		if !sub.Hidden && sub.Name() != "help" {
			r.Commands = append(r.Commands, commandRef(sub))
		}
	}
	return r
}

func flags(fs *pflag.FlagSet) []Flag {
	var out []Flag
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		out = append(out, Flag{Name: f.Name, Shorthand: f.Shorthand, Type: f.Value.Type(), Default: flagDefault(f), Usage: f.Usage,
			When: annotation(f, annWhen), Example: annotation(f, annExample), Platform: annotation(f, annPlatform)})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
