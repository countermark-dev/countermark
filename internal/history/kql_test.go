// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package history

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
)

func kqlCatalog(h ...discover.Def) *discover.Catalog {
	return &discover.Catalog{Tables: []discover.Table{{Name: "Orders", Rows: 1000, Columns: []discover.Column{
		{Name: "OrderDate", Kind: discover.KindDate}, {Name: "Region", Kind: discover.KindText}, {Name: "Status", Kind: discover.KindText},
		{Name: "Email", Kind: discover.KindText}, {Name: "Amount", Kind: discover.KindNumber}}}},
		Defs: h,
		Unread: []string{".show queries: the queries people ran would add evidence; every user sees their own, and a database admin sees everyone's",
			"stored functions: reading .show functions would add the functions your team wrote"}}
}

func kq(q string, runs int64) discover.Def {
	return discover.Def{Kind: "history", Lang: "kql", SQL: q, Runs: runs}
}

func kqlMeasures(t *testing.T) []Measure {
	t.Helper()
	ms, err := sqlm.ParseMeasures("kql", []any{
		map[string]any{"name": "revenue", "expr": "sum(Amount)", "table": "Orders", "date_column": "OrderDate",
			"filter": `Status != "Cancelled"`, "dimensions": []any{"Region", "Email"}},
		map[string]any{"name": "orders", "expr": "count()", "table": "Orders", "date_column": "OrderDate", "dimensions": []any{"Region"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return KQLMeasures(ms)
}

func TestKQLMeasures(t *testing.T) {
	ms := kqlMeasures(t)
	// The KQL parser writes names in lower case, in a measure as in history,
	// and match compares aggregates without case.
	if len(ms) != 2 || len(ms[0].Defs) != 1 || !strings.EqualFold(ms[0].Defs[0].Agg, "SUM(Amount)") || len(ms[0].Defs[0].Filters) != 1 {
		t.Fatalf("revenue: %+v", ms)
	}
	if len(ms[1].Defs) != 1 || ms[1].Defs[0].Agg != "COUNT(*)" || len(ms[1].Defs[0].Filters) != 0 {
		t.Errorf("orders: %+v", ms[1])
	}
	if _, ok := ParseKQLDef("sum(Amount) - sum(Cost)", ""); ok {
		t.Error("two aggregates read as one definition")
	}
}

// TestKQLHistory reads .show queries history, as the KQL reader keeps it,
// into the same picks SQL history gives.
func TestKQLHistory(t *testing.T) {
	r := FromSQL(kqlCatalog(
		kq(`Orders | where Status != "Cancelled" and Region == "West" | summarize sum(Amount)`, 6),
		kq(`Orders | where Status != "Cancelled" | summarize revenue = sum(Amount) by Region | sort by revenue desc`, 4),
		kq(`Orders | where OrderDate >= datetime(2025-01-01) and OrderDate < datetime(2026-01-01) | count`, 3),
		kq(`Orders | where Status != "Cancelled" and Email == "ada@example.com" | summarize sum(Amount)`, 2),
		kq(`Orders | mv-expand Region | summarize count()`, 2),
		kq(`Missing | summarize sum(Amount)`, 1),
		discover.Def{Kind: "routine", Lang: "kql", Name: "f", SQL: `Orders | summarize sum(Amount)`},
	))
	if r.Statements != 6 {
		t.Errorf("read %d statements, want 6: functions aren't history", r.Statements)
	}
	if r.Dropped[ReasonUnreadable] != 1 || r.Dropped[ReasonNoTable] != 1 {
		t.Errorf("dropped %v", r.Dropped)
	}
	if len(r.Unread) != 1 {
		t.Errorf("unread %v: only what the sign-in couldn't read of the history", r.Unread)
	}
	p := PlanFor(r, kqlMeasures(t))
	want := []model.HistoryPick{
		{Measure: "revenue", Dim: "Region", Value: "West", Queries: 6},
		{Measure: "revenue", Dim: "Region", Top: true, Queries: 4},
		{Measure: "orders", Period: model.HistoryPeriod{Unit: UnitYear, Year: 2025}, Queries: 3},
	}
	if len(p.Picks) != len(want) {
		t.Fatalf("picks %+v, want %+v (dropped %v)", p.Picks, want, p.Dropped)
	}
	for i := range want {
		if p.Picks[i] != want[i] {
			t.Errorf("pick %d: %+v, want %+v", i, p.Picks[i], want[i])
		}
	}
	if p.Dropped[ReasonPrivate] != 1 && p.Dropped[ReasonPersonal] != 1 {
		t.Errorf("an email filter wasn't left out: %v", p.Dropped)
	}
	if NoteFor("kql") != KQLNote || NoteFor("sqlserver") != "" {
		t.Error("notes")
	}
}
