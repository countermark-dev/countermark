// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/score"
)

// The browser demo must give the same result as the demo package.
func TestDemoMatchesTheCLI(t *testing.T) {
	ctx := context.Background()
	for _, fix := range []bool{false, true} {
		var out bytes.Buffer
		got, err := Demo(ctx, &out, Options{Fix: fix})
		if err != nil {
			t.Fatal(err)
		}
		p, err := demo.Prepare(ctx, demo.Quick, fix, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := p.Run(ctx, demo.RunOptions{})
		c, sc := score.Summarize(r.Tests, r.Results, demo.Headline)
		if got.Score != sc || got.Counts != c {
			t.Errorf("fix=%v: got score %d %+v, want %d %+v", fix, got.Score, got.Counts, sc, c)
		}
		if !strings.Contains(got.Report, "<html") || !strings.Contains(out.String(), "./countermark-demo-report.html") {
			t.Errorf("fix=%v: no report, or no report line in the output", fix)
		}
		if strings.Contains(out.String(), "--fix") == fix {
			t.Errorf("fix=%v: the --fix hint is wrong", fix)
		}
	}
}
