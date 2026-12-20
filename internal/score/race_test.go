// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

//go:build race

package score

func init() { raceDetector = true }
