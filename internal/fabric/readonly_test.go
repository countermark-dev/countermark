// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/fabric"
	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// DAX can't write, but anything that isn't a DAX query is refused before
// it's sent.
func TestExecuteQueriesRefusesWrites(t *testing.T) {
	f := fabrictest.New(t)
	c, _ := client(f)
	_, err := c.ExecuteQueries(context.Background(), fabrictest.Workspace, fabrictest.Model, "DELETE FROM sales", "")
	var e *readonly.Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v, want a readonly refusal", err)
	}
}

// Reading a definition that comes back as a long-running operation uses the
// write scope Microsoft asks for on every call, including the polls.
func TestDefinitionPollsWithItsScope(t *testing.T) {
	f := fabrictest.New(t)
	f.WriteToken = "write-token"
	c := fabric.NewClient(scoped{read: f.Token, write: f.WriteToken})
	c.FabricURL, c.PowerBIURL, c.HTTP = f.URL, f.URL, f.Client()
	c.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	parts, err := c.Definition(context.Background(), fabrictest.Workspace, fabrictest.Model, "", entra.ScopeModelDefinition)
	if err != nil || len(parts) == 0 {
		t.Fatalf("%d parts, %v", len(parts), err)
	}
}

type scoped struct{ read, write string }

func (s scoped) Token(_ context.Context, scope string) (string, error) {
	if scope == entra.ScopeModelDefinition || scope == entra.ScopeAgentDefinition {
		return s.write, nil
	}
	return s.read, nil
}
