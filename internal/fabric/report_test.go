// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/fabric"
	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
)

// Get Report Definition answers 202; the polls and the result use the same
// write scope as the call, as Fabric checks them against it.
func TestReportDefinitionPollsWithItsScope(t *testing.T) {
	f := fabrictest.New(t)
	f.WriteToken = "write-token"
	c := fabric.NewClient(scoped{read: f.Token, write: f.WriteToken})
	c.FabricURL, c.PowerBIURL, c.HTTP = f.URL, f.URL, f.Client()
	c.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	parts, err := c.ReportDefinition(context.Background(), fabrictest.Workspace, fabrictest.Report)
	if err != nil {
		t.Fatal(err)
	}
	var pbir, visuals int
	for _, p := range parts {
		switch {
		case p.Path == "definition.pbir":
			pbir++
		case strings.HasSuffix(p.Path, "/visual.json"):
			visuals++
		}
		if _, err := p.Text(); err != nil {
			t.Errorf("%s: %v", p.Path, err)
		}
	}
	if pbir != 1 || visuals < 10 {
		t.Fatalf("definition.pbir %d, visuals %d", pbir, visuals)
	}
}
