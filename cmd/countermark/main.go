// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command countermark tests data agents against your own sources of truth.
package main

import (
	"os"

	"github.com/countermark-dev/countermark/internal/cli"
	"github.com/countermark-dev/countermark/internal/telemetry"
)

// Set by the release build with -ldflags.
var (
	version = "dev"
	commit  = ""
	date    = ""
)

func main() {
	app := &cli.App{
		Build:     cli.Build{Version: version, Commit: commit, Date: date},
		Out:       os.Stdout,
		Err:       os.Stderr,
		Stdout:    os.Stdout,
		Stdin:     os.Stdin,
		Telemetry: telemetry.New(version),
	}
	os.Exit(app.Run(os.Args[1:]))
}
