// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"context"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/platform"
	"github.com/countermark-dev/countermark/internal/ui"
)

// refreshRelative makes sure questions like "last month" are scored against
// the period they mean today. A test worked out for an earlier period is
// rebuilt and its right answer worked out again, in one batch. When that
// can't be done, the test is marked stale and not asked: an answer for a
// different period is never used to score.
func (a *App) refreshRelative(ctx context.Context, conn *platform.Conn, tests []model.Test) []model.Test {
	now := conn.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var moved []model.Test
	at := map[string]int{}
	for i, t := range tests {
		if t.Status != model.StatusActive {
			continue
		}
		if nt, ok := gen.Rebase(t, now); ok {
			at[t.ID] = i
			moved = append(moved, nt)
		}
	}
	if len(moved) == 0 {
		return tests
	}
	out := append([]model.Test(nil), tests...)
	answered := map[string]model.Test{}
	if conn.Engine != nil {
		got, _, err := gen.Answer(ctx, conn.Engine, conn.ComputedBy, now, moved, nil)
		if err == nil {
			for _, t := range got {
				answered[t.ID] = t
			}
		}
	}
	stale := 0
	for _, t := range moved {
		if nt, ok := answered[t.ID]; ok {
			out[at[t.ID]] = nt
			continue
		}
		old := out[at[t.ID]]
		old.Status = model.StatusStale
		out[at[t.ID]] = old
		stale++
	}
	if a.JSON {
		return out
	}
	p := ui.Printer{W: a.Err, M: a.mode()}
	if n := len(moved) - stale; n > 0 {
		p.Line("%s %d %s about last month or last quarter %s worked out again for today's date.",
			p.M.Ok(), n, plural(n, "question", "questions"), plural(n, "was", "were"))
	}
	if stale > 0 {
		p.Line("%s %d %s about last month or last quarter skipped: the right %s for an earlier period, and the %s couldn't be reached to work %s out again. Run countermark gen to update them.",
			p.M.Warn(), stale, plural(stale, "question", "questions"), plural(stale, "answer is", "answers are"),
			conn.Label, plural(stale, "it", "them"))
	}
	return out
}
