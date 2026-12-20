// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import "context"

// Progress shows a slow step while it runs, such as waiting for an agent's
// answer. It returns a function that ends the step. The CLI puts one in the
// context; without one, slow steps show nothing.
type Progress func(text string) (done func())

type progressKey struct{}

// WithProgress returns ctx carrying p.
func WithProgress(ctx context.Context, p Progress) context.Context {
	return context.WithValue(ctx, progressKey{}, p)
}

// slow starts showing a slow step, if ctx carries a Progress.
func slow(ctx context.Context, text string) (done func()) {
	if p, ok := ctx.Value(progressKey{}).(Progress); ok && p != nil {
		return p(text)
	}
	return func() {}
}

// AskingNote is what doctor shows while it waits for an agent's answer.
const AskingNote = "Asking the agent a test question. Agents that run code can take 30 seconds."
