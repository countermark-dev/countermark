// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package definitions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
)

func TestLoadAndSave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	f, err := Load(path)
	if err != nil || len(f.Definitions) != 0 {
		t.Fatalf("missing file: %v %+v", err, f)
	}
	f.Put(Definition{Name: "Sales", Expr: "SUM(SalesAmount)", Table: "dbo.sales", DateColumn: "OrderDate", Source: SourceConfirmed,
		ConfirmedBy: "Ada Lovelace", ConfirmedAt: "2026-12-23"})
	f.Put(Definition{Name: "Orders", Expr: "COUNT(*)", Table: "dbo.sales", DateColumn: "OrderDate", Source: SourceAgentExample,
		Question: "How many orders were there?", Query: "SELECT COUNT(*) FROM dbo.sales"})
	if err := f.Save(path); err != nil {
		t.Fatal(err)
	}
	g, err := Load(path)
	if err != nil || len(g.Definitions) != 2 || g.Definitions[0].ConfirmedBy != "Ada Lovelace" {
		t.Fatalf("round trip: %v %+v", err, g)
	}
	if PathFor(filepath.Join(dir, "countermark.yaml")) != path {
		t.Errorf("PathFor = %s", PathFor(filepath.Join(dir, "countermark.yaml")))
	}
	if !g.Remove("sales") || g.Remove("sales") || len(g.Definitions) != 1 {
		t.Errorf("remove: %+v", g.Definitions)
	}
}

func TestCheck(t *testing.T) {
	ok := Definition{Name: "Sales", Expr: "SUM(a)", Table: "t", DateColumn: "d", Source: SourceConfirmed, ConfirmedBy: "Ada", ConfirmedAt: "2026-12-23"}
	bad := map[string]Definition{
		"has no expr":     {Name: "Sales", Table: "t", DateColumn: "d", Source: SourceHistory},
		"doesn't say who": {Name: "Sales", Expr: "SUM(a)", Table: "t", DateColumn: "d", Source: SourceConfirmed},
		"confirmed_at":    func() Definition { d := ok; d.ConfirmedAt = "23/12/2026"; return d }(),
		"has no query":    {Name: "Sales", Expr: "SUM(a)", Table: "t", DateColumn: "d", Source: SourceAgentExample},
		`source "guess"`:  {Name: "Sales", Expr: "SUM(a)", Table: "t", DateColumn: "d", Source: "guess"},
	}
	for want, d := range bad {
		err := (&File{Definitions: []Definition{d}}).Check()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want an error with %q", d, err, want)
		}
	}
	if err := (&File{Definitions: []Definition{ok, ok}}).Check(); err == nil || !strings.Contains(err.Error(), "two definitions") {
		t.Errorf("two with one name: %v", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	os.WriteFile(path, []byte("definitions:\n  - { name: Sales, expr: SUM(a), table: t, date_column: d, source: confirmed, shade: blue }\n"), 0o644)
	if _, err := Load(path); err == nil {
		t.Error("an unknown setting was accepted")
	}
}

func TestGradeAndLabel(t *testing.T) {
	cases := []struct {
		d     Definition
		grade model.Grade
		label string
	}{
		{Definition{Source: SourceConfirmed, ConfirmedBy: "Ada", ConfirmedAt: "2026-12-23"}, model.GradeA, "Confirmed by Ada on 2026-12-23"},
		{Definition{Source: SourceAgentExample}, model.GradeA, "From your agent's examples"},
		{Definition{Source: SourceHistory, Queries: 7}, model.GradeB, "Suggested from query history (7 queries)"},
	}
	for _, c := range cases {
		if c.d.Grade() != c.grade || c.d.Label() != c.label {
			t.Errorf("%s: %s %q", c.d.Source, c.d.Grade(), c.d.Label())
		}
	}
}

// TestMerge checks a definition replaces the measure discovery wrote,
// keeps its dimensions, drops its other definitions, and that the SQL
// engine reads the result with the definition's grade.
func TestMerge(t *testing.T) {
	raw := []any{
		map[string]any{"name": "Sales", "expr": "SUM(Amount)", "table": "dbo.sales", "date_column": "ModifiedDate", "grade": "C",
			"dimensions": []any{"Region"}, "alternatives": []any{map[string]any{"label": "by OrderDate", "date_column": "OrderDate"}}},
		map[string]any{"name": "Orders", "expr": "COUNT(*)", "table": "dbo.sales", "date_column": "OrderDate", "grade": "C"},
	}
	defs := []Definition{
		{Name: "sales", Expr: "SUM(SalesAmount)", Table: "dbo.sales", DateColumn: "OrderDate", Source: SourceConfirmed, ConfirmedBy: "Ada", ConfirmedAt: "2026-12-23"},
		{Name: "Units", Expr: "SUM(Qty)", Table: "dbo.sales", DateColumn: "OrderDate", Source: SourceHistory, Queries: 3},
	}
	merged := Merge(raw, defs)
	ms, err := sqlm.ParseMeasures("sqlserver", merged)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]sqlm.Measure{}
	for _, m := range ms {
		by[m.Name] = m
	}
	s := by["sales"]
	if s.Expr != "SUM(SalesAmount)" || s.DateColumn != "OrderDate" || s.Grade != "" || len(s.Alts) != 0 || len(s.Dimensions) != 1 ||
		s.Evidence != "Confirmed by Ada on 2026-12-23" {
		t.Errorf("confirmed definition: %+v", s)
	}
	if u := by["Units"]; u.Grade != model.GradeB || !strings.Contains(u.Evidence, "query history") {
		t.Errorf("history definition: %+v", u)
	}
	if o := by["Orders"]; o.Grade != model.GradeC {
		t.Errorf("a measure with no definition changed: %+v", o)
	}
	if len(raw[0].(map[string]any)) != 7 {
		t.Error("Merge changed the list it was given")
	}
	c := Count(raw, &File{Definitions: defs})
	if c.Confirmed != 1 || c.Suggested != 1 || c.Unconfirmed != 1 {
		t.Errorf("counts %+v", c)
	}
}
