// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

//go:build !windows

package ui

import "os"

func enableVT(*os.File) bool { return true }
