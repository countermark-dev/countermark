// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import "runtime"

func goVersion() string { return runtime.Version() }
func goOS() string      { return runtime.GOOS }
func goArch() string    { return runtime.GOARCH }
