// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"fmt"
	"sync"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// DashSource is an AI/BI dashboard as a source of truth (grade B). Each
// widget that shows a number becomes a question; its right answer is the
// widget's dataset SQL, aggregated as the widget does, run on the SQL
// warehouse.
type DashSource struct {
	s   *Session
	ref DashboardRef

	once sync.Once
	dash *Dashboard
	plan *DashPlan
	err  error
}

// Kind is the source kind.
func (d *DashSource) Kind() string { return "databricks-dashboard" }

// Name is the source label: dashboard: and the dashboard's name once read.
func (d *DashSource) Name() string {
	if d.dash != nil && d.dash.DisplayName != "" {
		return "dashboard:" + d.dash.DisplayName
	}
	return "dashboard:" + d.ref.ID
}

// Grade is B: a dashboard is checked by the people who use it, but its
// questions are written from its names, not by them.
func (d *DashSource) Grade() model.Grade { return model.GradeB }

// Ref is the dashboard named in the config.
func (d *DashSource) Ref() DashboardRef { return d.ref }

// Read reads the dashboard and works out what each widget gives. It's
// done once.
func (d *DashSource) Read(ctx context.Context) (*Dashboard, *DashPlan, error) {
	d.once.Do(func() {
		dash, err := d.s.C.Dashboard(ctx, d.ref.ID)
		if err != nil {
			d.err = fmt.Errorf("can't read dashboard %s: %w", d.ref.ID, err)
			return
		}
		if dash.Lifecycle == "TRASHED" {
			d.err = fmt.Errorf("dashboard %q is in the trash. Restore it, or take it out of sources", dash.DisplayName)
			return
		}
		name := dash.DisplayName
		if name == "" {
			name = dash.ID
		}
		wh, err := d.s.WarehouseID(ctx)
		if err != nil {
			d.err = err
			return
		}
		plan, err := PlanDashboard(name, dash.Serialized, d.ref, func(sql string) ([]DashColumn, error) {
			if err := readonly.CheckSelect(sql); err != nil {
				return nil, err
			}
			return d.s.C.Columns(ctx, wh, sql)
		})
		if err != nil {
			d.err = err
			return
		}
		d.dash, d.plan = dash, plan
	})
	return d.dash, d.plan, d.err
}

// Discover reads the dashboard.
func (d *DashSource) Discover(ctx context.Context) (*model.Catalog, error) {
	dash, _, err := d.Read(ctx)
	if err != nil {
		return nil, err
	}
	return &model.Catalog{Name: dash.DisplayName}, nil
}

// Tests makes one test per question. Each records where it came from.
func (d *DashSource) Tests(ctx context.Context, _ *model.Catalog, _ model.GenOptions) ([]model.Test, error) {
	dash, plan, err := d.Read(ctx)
	if err != nil {
		return nil, err
	}
	source := d.Name()
	var out []model.Test
	for _, q := range plan.Questions {
		out = append(out, model.Test{
			Grade:      model.GradeB,
			Source:     source,
			Kind:       gen.KindDashboard,
			Question:   q.Question,
			QueryText:  q.SQL,
			Unit:       q.Unit,
			Notes:      "dashboard widget",
			Evidence:   q.Evidence(dash.DisplayName),
			SourceHash: gen.Hash(source, q.Page, q.Widget, q.Question, q.SQL),
		})
		if !q.List {
			// One number each, so they can share a statement.
			d.s.mu.Lock()
			if d.s.scalars == nil {
				d.s.scalars = map[string]bool{}
			}
			d.s.scalars[q.SQL] = true
			d.s.mu.Unlock()
		}
	}
	return out, nil
}

// Skips counts the widgets that gave no question, by reason.
func (d *DashSource) Skips() []gen.Skipped {
	if d.plan == nil {
		return nil
	}
	return d.plan.Skipped(d.Name())
}

// Summary says how many questions the dashboard gives, and how many widgets
// it skips: "7 questions, 6 widgets skipped".
func (d *DashSource) Summary() string {
	if d.plan == nil {
		return ""
	}
	s := fmt.Sprintf("%d questions", len(d.plan.Questions))
	if len(d.plan.Questions) == 1 {
		s = "1 question"
	}
	switch n := len(d.plan.Skips); n {
	case 0:
	case 1:
		s += ", 1 widget skipped"
	default:
		s += fmt.Sprintf(", %d widgets skipped", n)
	}
	return s
}

// Dashboards lists the dashboard sources, for doctor.
func (s *Session) Dashboards() []*DashSource {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*DashSource(nil), s.dashes...)
}
