// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
)

func TestUnambiguousQuestionsAreMedium(t *testing.T) {
	m := sqlm.Measure{Name: "Sales", Expr: "SUM(SalesAmount)", Table: "dbo.sales", DateColumn: "OrderDate", Grade: model.GradeC}
	g := &sqlm.Group{Table: "dbo.sales", Date: "OrderDate", Grade: model.GradeC, Measures: []sqlm.Measure{m}}
	year := "dbo.sales[OrderDate.year]"
	// definitions changes the tests it's given, so each call gets new ones.
	single := func() model.Test {
		return model.Test{ID: "single", Kind: "single", Grade: model.GradeC, Query: &model.Query{Measure: "Sales", Filters: map[string]string{year: "2025"}}}
	}
	tests := []model.Test{
		single(),
		{ID: "region", Kind: "filtered", Grade: model.GradeC, Query: &model.Query{Measure: "Sales", Filters: map[string]string{year: "2025", "dbo.sales[Region]": "West"}}},
		{ID: "joined", Kind: "filtered", Grade: model.GradeC, Query: &model.Query{Measure: "Sales", Filters: map[string]string{year: "2025", "dbo.sales[customers.segment]": "Retail"}}},
		{ID: "change", Kind: "change", Grade: model.GradeC, Query: &model.Query{Measure: "Sales"}},
		{ID: "fiscal", Kind: "single", Grade: model.GradeC, Query: &model.Query{Measure: "Sales", Filters: map[string]string{"dbo.sales[OrderDate.fiscal_year]": "2025"}}},
	}
	got := map[string]model.Test{}
	for _, x := range definitions(g)(tests) {
		got[x.ID] = x
	}
	for _, id := range []string{"single", "region"} {
		if got[id].Grade != model.GradeB {
			t.Errorf("%s: grade %s, want B (one sensible query)", id, got[id].Grade)
		}
		if got[id].Readings {
			t.Errorf("%s: two readings set with no other definition", id)
		}
	}
	for id, why := range map[string]string{"joined": "another table", "change": "two periods", "fiscal": "fiscal year"} {
		if got[id].Grade != model.GradeC {
			t.Errorf("%s: grade %s, want C", id, got[id].Grade)
		}
		if !strings.Contains(got[id].Notes, "Not scored: ") || !strings.Contains(got[id].Notes, why) {
			t.Errorf("%s: notes %q don't say why it isn't scored (%s)", id, got[id].Notes, why)
		}
	}

	// Another plausible definition: the question becomes a two-readings one.
	m.Alts = []sqlm.Alt{{Label: "by ShipDate", DateColumn: "ShipDate"}}
	g.Measures = []sqlm.Measure{m}
	x := definitions(g)([]model.Test{single()})[0]
	if x.Grade != model.GradeB || !x.Readings || len(x.Alternates) != 1 {
		t.Errorf("with another date column: grade %s, readings %v, %d alternates", x.Grade, x.Readings, len(x.Alternates))
	}

	// A measure with a filter of its own, or more than one aggregation,
	// stays Low.
	for _, mm := range []sqlm.Measure{
		{Name: "Sales", Expr: "SUM(SalesAmount)", Filter: "Status <> 'X'", Table: "dbo.sales", DateColumn: "OrderDate", Grade: model.GradeC},
		{Name: "Sales", Expr: "SUM(SalesAmount) - SUM(Returns)", Table: "dbo.sales", DateColumn: "OrderDate", Grade: model.GradeC},
	} {
		g.Measures = []sqlm.Measure{mm}
		if x := definitions(g)([]model.Test{single()})[0]; x.Grade != model.GradeC {
			t.Errorf("%s with filter %q: grade %s, want C", mm.Expr, mm.Filter, x.Grade)
		}
	}
	// A measure found in a view keeps its grade.
	g.Measures = []sqlm.Measure{{Name: "Sales", Expr: "SUM(SalesAmount)", Table: "dbo.sales", DateColumn: "OrderDate", Grade: model.GradeB, Evidence: "a view"}}
	b := single()
	b.Grade = model.GradeB
	if x := definitions(g)([]model.Test{b})[0]; x.Grade != model.GradeB || x.Readings || x.Notes != "" {
		t.Errorf("evidence measure changed: %+v", x)
	}
}
