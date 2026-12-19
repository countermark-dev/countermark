// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package sources holds the sources of truth that every platform shares:
// a semantic model, example or verified queries, and plain tables. Each
// platform gives them a Discover function that reads its own API.
package sources

import (
	"context"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// Discover reads a catalog from a platform.
type Discover func(ctx context.Context) (*model.Catalog, error)

// Model is a semantic model (grade A): Power BI and Fabric semantic models,
// Databricks metric views, Snowflake semantic views.
type Model struct {
	KindName string // "powerbi-model", "metric-view", "semantic-view", "sample-model"
	Label    string // "semantic-model:Sales"
	Read     Discover
	// GradeOf is the grade of every test; empty is A. Discovered measures
	// are B (found in views, routines or history) or C (schema only).
	GradeOf model.Grade
	// Decorate, when set, finishes each test: evidence and the other
	// definitions of its measure.
	Decorate func([]model.Test) []model.Test
}

func (s *Model) Kind() string { return s.KindName }

// Name is the source label, like "semantic-model:Sales".
func (s *Model) Name() string                                         { return s.Label }
func (s *Model) Grade() model.Grade {
	if s.GradeOf != "" {
		return s.GradeOf
	}
	return model.GradeA
}
func (s *Model) Discover(ctx context.Context) (*model.Catalog, error) { return s.Read(ctx) }

// Tests writes questions from the model.
func (s *Model) Tests(ctx context.Context, cat *model.Catalog, opt model.GenOptions) ([]model.Test, error) {
	taken := opt.Taken
	if taken == nil {
		taken = map[string]bool{}
	}
	ts := gen.ModelQuestions(cat, s.Label, opt, taken)
	if s.GradeOf != "" {
		for i := range ts {
			ts[i].Grade = s.GradeOf
		}
	}
	if s.Decorate != nil {
		ts = s.Decorate(ts)
	}
	return ts, nil
}

// Examples are example or verified queries (grade A): Fabric data agent example
// queries, Genie example SQL, Cortex verified queries.
type Examples struct {
	KindName string // "fabric-examples", "genie-examples", "cortex-verified", "sample-examples"
	Label    string // "example-queries:SalesAgent"
	Read     Discover
}

func (s *Examples) Kind() string { return s.KindName }

// Name is the source label, like "semantic-model:Sales".
func (s *Examples) Name() string                                         { return s.Label }
func (s *Examples) Grade() model.Grade                                   { return model.GradeA }
func (s *Examples) Discover(ctx context.Context) (*model.Catalog, error) { return s.Read(ctx) }

// Tests turns each example into a test. Its answer comes from running its own query.
func (s *Examples) Tests(ctx context.Context, cat *model.Catalog, opt model.GenOptions) ([]model.Test, error) {
	return gen.ExampleTests(cat, s.Label), nil
}

// Tables is table mode (grade C): counts, sums and distinct counts on plain tables.
type Tables struct {
	KindName string // "lakehouse-tables", "databricks-tables", "snowflake-tables", "sample-tables"
	Label    string // "table:SalesLakehouse"
	Max      int
	Read     Discover
}

func (s *Tables) Kind() string { return s.KindName }

// Name is the source label, like "semantic-model:Sales".
func (s *Tables) Name() string                                         { return s.Label }
func (s *Tables) Grade() model.Grade                                   { return model.GradeC }
func (s *Tables) Discover(ctx context.Context) (*model.Catalog, error) { return s.Read(ctx) }

// Tests writes table questions.
func (s *Tables) Tests(ctx context.Context, cat *model.Catalog, opt model.GenOptions) ([]model.Test, error) {
	return gen.TableTests(cat, s.Label, s.Max), nil
}
