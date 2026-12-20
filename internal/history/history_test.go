// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package history

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
)

func catalog(h ...discover.Def) *discover.Catalog {
	return &discover.Catalog{Tables: []discover.Table{{Name: "shop.orders", Rows: 1000, Columns: []discover.Column{
		{Name: "id", Kind: discover.KindNumber}, {Name: "order_date", Kind: discover.KindDate}, {Name: "region", Kind: discover.KindText},
		{Name: "channel", Kind: discover.KindText}, {Name: "status", Kind: discover.KindText}, {Name: "email", Kind: discover.KindText},
		{Name: "is_test", Kind: discover.KindNumber}, {Name: "amount", Kind: discover.KindNumber}}}},
		Defs:   h,
		Unread: []string{"pg_stat_statements: 3 queries by other users are hidden; pg_read_all_stats would add them", "routines: something else"}}
}

func hq(sql string, runs int64) discover.Def {
	return discover.Def{Kind: "history", SQL: sql, Runs: runs}
}

func measures(t *testing.T) []Measure {
	t.Helper()
	ms, err := sqlm.ParseMeasures("postgres", []any{
		map[string]any{"name": "revenue", "expr": "SUM(amount)", "table": "shop.orders", "date_column": "order_date",
			"filter": "status <> 'cancelled'", "fiscal_start_month": 7, "dimensions": []any{"region", "channel"},
			"alternatives": []any{map[string]any{"label": "with cancelled orders", "filter": ""}}},
		map[string]any{"name": "orders", "expr": "COUNT(*)", "table": "shop.orders", "date_column": "order_date", "dimensions": []any{"region"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return Measures(ms)
}

func TestMeasures(t *testing.T) {
	ms := measures(t)
	want := []Measure{
		{Name: "revenue", Table: "shop.orders", DateColumn: "order_date", FiscalStart: 7, Dims: []string{"region", "channel"},
			Defs: []Def{{Agg: "SUM(amount)", Filters: []string{"(status <> 'cancelled')"}}, {Agg: "SUM(amount)"}}},
		{Name: "orders", Table: "shop.orders", DateColumn: "order_date", Dims: []string{"region"}, Defs: []Def{{Agg: "COUNT(*)"}}},
	}
	if !reflect.DeepEqual(ms, want) {
		t.Errorf("measures:\n%+v\nwant\n%+v", ms, want)
	}
	if _, ok := ParseDef("SUM(a) - SUM(b)", ""); ok {
		t.Error("two aggregates read as one definition")
	}
	if d, ok := ParseDef("SUM(CASE WHEN status = 'paid' THEN amount END)", ""); !ok || d.Agg != "SUM(amount)" || len(d.Filters) != 1 {
		t.Errorf("CASE WHEN: %+v", d)
	}
}

func TestFromSQL(t *testing.T) {
	r := FromSQL(catalog(
		hq("SELECT SUM(o.amount) AS total FROM shop.orders o WHERE o.region = 'North' AND o.order_date >= '2025-01-01'", 7),
		hq("SELECT region, COUNT(*) FROM orders GROUP BY 1", 3),
		hq("SELECT SUM(amount) AS v FROM shop.orders", 900),
		hq("SELECT COUNT(*) AS countermark_n FROM shop.orders", 4),
		hq("WITH x AS (SELECT 1) SELECT 1", 2),
		hq("SELECT SUM(o.amount) FROM shop.orders o JOIN shop.orders p ON p.id = o.id", 2),
		hq("SELECT SUM(amount) FROM shop.missing", 2),
		hq("SELECT region FROM shop.orders", 2),
		hq("SELECT DATE_TRUNC('month', order_date), SUM(amount) FROM shop.orders GROUP BY 1", 5),
		discover.Def{Kind: "view", Name: "v", SQL: "SELECT SUM(amount) FROM shop.orders"},
	))
	if r.Statements != 9 {
		t.Errorf("read %d statements, want 9: views aren't history", r.Statements)
	}
	want := map[string]int{ReasonOwn: 2, ReasonUnreadable: 1, ReasonJoin: 1, ReasonNoTable: 1, ReasonNoAggregate: 1}
	if !reflect.DeepEqual(r.Dropped, want) {
		t.Errorf("dropped %v, want %v", r.Dropped, want)
	}
	if len(r.Unread) != 1 || !strings.Contains(r.Unread[0], "pg_stat_statements") {
		t.Errorf("unread %v", r.Unread)
	}
	if len(r.Uses) != 3 {
		t.Fatalf("%d uses: %+v", len(r.Uses), r.Uses)
	}
	u := r.Uses[0]
	if u.Table != "shop.orders" || u.Agg != "SUM(amount)" || u.Runs != 7 || len(u.Where) != 2 {
		t.Fatalf("use %+v", u)
	}
	if c := u.Where[0]; c.Column != "region" || c.Value != "North" || c.Key != "(region = 'North')" {
		t.Errorf("filter %+v", c)
	}
	if c := u.Where[1]; c.Date == nil || c.Column != "order_date" || c.Date.Op != ">=" || c.Date.Value != "2025-01-01" {
		t.Errorf("date %+v", c)
	}
	if u := r.Uses[1]; u.Agg != "COUNT(*)" || !reflect.DeepEqual(u.GroupBy, []string{"region"}) || u.GroupOther {
		t.Errorf("GROUP BY 1: %+v", u)
	}
	if u := r.Uses[2]; !u.GroupOther {
		t.Errorf("a grouping by month: %+v", u)
	}
	// What it keeps of a statement is its parts, never its text.
	for _, u := range r.Uses {
		for _, c := range u.Where {
			if strings.Contains(c.Key, "SELECT") {
				t.Errorf("a condition holds a statement: %q", c.Key)
			}
		}
	}
}

func TestSQLSourceReadsOnce(t *testing.T) {
	n := 0
	s := SQL{ReadCatalog: func(context.Context) (*discover.Catalog, error) {
		n++
		return catalog(hq("SELECT SUM(amount) FROM shop.orders", 1)), nil
	}}
	r, err := s.Read(context.Background())
	if err != nil || n != 1 || len(r.Uses) != 1 {
		t.Fatalf("%v %d %+v", err, n, r)
	}
	r, err = Catalog(catalog(hq("SELECT SUM(amount) FROM shop.orders", 1))).Read(context.Background())
	if err != nil || len(r.Uses) != 1 {
		t.Fatalf("%v %+v", err, r)
	}
}

func plan(t *testing.T, h ...discover.Def) Plan {
	t.Helper()
	return PlanFor(FromSQL(catalog(h...)), measures(t))
}

func TestPlanRanksByRuns(t *testing.T) {
	p := plan(t,
		hq("SELECT SUM(amount) FROM shop.orders WHERE status <> 'cancelled' AND region = 'North'", 10),
		hq("SELECT SUM(amount) FROM shop.orders WHERE region = 'North'", 15),
		hq("SELECT SUM(amount) FROM shop.orders WHERE region = 'South'", 20),
		hq("SELECT region, COUNT(*) FROM shop.orders GROUP BY region", 25),
		hq("SELECT COUNT(*) FROM shop.orders WHERE region = 'East'", 20),
		hq("SELECT SUM(amount) FROM shop.orders WHERE channel = 'Web' GROUP BY channel", 1),
	)
	got := p.Picks
	want := []model.HistoryPick{
		{Measure: "orders", Dim: "region", Top: true, Queries: 25},
		{Measure: "revenue", Dim: "region", Value: "North", Queries: 25},
		{Measure: "orders", Dim: "region", Value: "East", Queries: 20},
		{Measure: "revenue", Dim: "region", Value: "South", Queries: 20},
		{Measure: "revenue", Dim: "channel", Value: "Web", Queries: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("picks:\n%+v\nwant\n%+v", got, want)
	}
	if p.Matched != 6 {
		t.Errorf("matched %d", p.Matched)
	}
}

func TestPlanRefuses(t *testing.T) {
	cases := map[string]string{
		"SELECT SUM(amount) FROM shop.orders WHERE email = 'ana@example.com'":                                ReasonPrivate,
		"SELECT SUM(amount) FROM shop.orders WHERE is_test = 0":                                              ReasonPrivate,
		"SELECT email, SUM(amount) FROM shop.orders GROUP BY email":                                          ReasonPrivate,
		"SELECT SUM(amount) FROM shop.orders WHERE region = '4111 1111 1111 1111'":                           ReasonPersonal,
		"SELECT SUM(amount) FROM shop.orders WHERE region = 'ana@example.com'":                               ReasonPersonal,
		"SELECT SUM(amount) FROM shop.orders WHERE region = '123e4567-e89b-12d3-a456-426614174000'":          ReasonPersonal,
		"SELECT SUM(amount) FROM shop.orders WHERE region = $1":                                              ReasonParam,
		"SELECT SUM(amount) FROM shop.orders WHERE region = @P1":                                             ReasonParam,
		"SELECT SUM(amount) FROM shop.orders WHERE status = 'paid'":                                          ReasonNotDim,
		"SELECT SUM(amount) FROM shop.orders WHERE region LIKE 'N%'":                                         ReasonCondition,
		"SELECT SUM(amount) FROM shop.orders WHERE region IN ('North', 'South')":                             ReasonCondition,
		"SELECT SUM(amount) FROM shop.orders WHERE region = 'North' AND channel = 'Web'":                     ReasonTwoFilters,
		"SELECT region, channel, SUM(amount) FROM shop.orders GROUP BY region, channel":                      ReasonGrouping,
		"SELECT status, SUM(amount) FROM shop.orders GROUP BY status":                                        ReasonGrouping,
		"SELECT region, SUM(amount) FROM shop.orders WHERE channel = 'Web' GROUP BY region":                  ReasonBoth,
		"SELECT AVG(amount) FROM shop.orders":                                                                ReasonNoMeasure,
		"SELECT SUM(id) FROM shop.orders":                                                                    ReasonNoMeasure,
		"SELECT SUM(amount) FROM shop.orders WHERE region = 'TRUE'":                                          ReasonTrueFalse,
		"SELECT SUM(amount) FROM shop.orders WHERE order_date >= '2025-01-15' AND order_date < '2025-02-15'": ReasonPeriod,
		"SELECT SUM(amount) FROM shop.orders WHERE order_date >= '2025-01-01'":                               ReasonPeriod,
		"SELECT SUM(amount) FROM shop.orders WHERE MONTH(order_date) = 3":                                    ReasonPeriod,
	}
	for sql, why := range cases {
		p := plan(t, hq(sql, 1))
		if len(p.Picks) != 0 || p.Dropped[why] != 1 {
			t.Errorf("%s: picks %+v, dropped %v, want %q", sql, p.Picks, p.Dropped, why)
		}
	}
}

func TestPeriods(t *testing.T) {
	p := func(unit string, y, n int) model.HistoryPeriod { return model.HistoryPeriod{Unit: unit, Year: y, N: n} }
	cases := map[string]model.HistoryPeriod{
		"order_date >= '2025-01-01' AND order_date < '2026-01-01'":                     p(UnitYear, 2025, 0),
		"order_date BETWEEN '2025-01-01' AND '2025-12-31'":                             p(UnitYear, 2025, 0),
		"order_date >= DATE '2025-01-01' AND order_date <= '2025-12-31 23:59:59'":      p(UnitYear, 2025, 0),
		"order_date > '2024-12-31' AND order_date < '2026-01-01'":                      p(UnitYear, 2025, 0),
		"'2025-01-01' <= order_date AND '2026-01-01' > order_date":                     p(UnitYear, 2025, 0),
		"YEAR(order_date) = 2024":                                                      p(UnitYear, 2024, 0),
		"DATEPART(year, order_date) = 2024 AND DATEPART(quarter, order_date) = 2":      p(UnitQuarter, 2024, 2),
		"order_date >= '2025-04-01' AND order_date < '2025-07-01'":                     p(UnitQuarter, 2025, 2),
		"order_date >= '2025-03-01' AND order_date < '2025-04-01'":                     p(UnitMonth, 2025, 3),
		"YEAR(order_date) = 2025 AND MONTH(order_date) = 3":                            p(UnitMonth, 2025, 3),
		"date_part('year', order_date) = 2025 AND date_part('month', order_date) = 11": p(UnitMonth, 2025, 11),
		"order_date >= '2024-07-01' AND order_date < '2025-07-01'":                     p(UnitFiscalYear, 2025, 0),
		"order_date >= $1 AND order_date < $2":                                         {},
	}
	for where, want := range cases {
		pl := plan(t, hq("SELECT SUM(amount) FROM shop.orders WHERE "+where, 1))
		if len(pl.Picks) != 1 || pl.Picks[0].Period != want {
			t.Errorf("%s: %+v (dropped %v), want %+v", where, pl.Picks, pl.Dropped, want)
		}
	}
}

func TestFiscalQuarter(t *testing.T) {
	ms := []Measure{{Name: "revenue", Table: "shop.orders", Defs: []Def{{Agg: "SUM(amount)"}}, DateColumn: "order_date", FiscalStart: 2}}
	pl := PlanFor(FromSQL(catalog(hq("SELECT SUM(amount) FROM shop.orders WHERE order_date >= '2024-08-01' AND order_date < '2024-11-01'", 1))), ms)
	if len(pl.Picks) != 1 || pl.Picks[0].Period != (model.HistoryPeriod{Unit: UnitFiscalQuarter, Year: 2025, N: 3}) {
		t.Errorf("%+v %v", pl.Picks, pl.Dropped)
	}
	// With the fiscal year starting in July, a quarter from July is the
	// calendar quarter: the same months either way.
	pl = plan(t, hq("SELECT SUM(amount) FROM shop.orders WHERE order_date >= '2024-07-01' AND order_date < '2024-10-01'", 1))
	if len(pl.Picks) != 1 || pl.Picks[0].Period != (model.HistoryPeriod{Unit: UnitQuarter, Year: 2024, N: 3}) {
		t.Errorf("%+v %v", pl.Picks, pl.Dropped)
	}
}

func TestPlanOfNothing(t *testing.T) {
	if p := PlanFor(nil, nil); len(p.Picks) != 0 {
		t.Error("picks from no history")
	}
	p := plan(t)
	if len(p.Picks) != 0 || len(p.Dropped) != 0 {
		t.Errorf("an empty history: %+v", p)
	}
}

func TestSameTable(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{{"shop.orders", "SHOP.ORDERS", true}, {"orders", "shop.orders", true}, {"shop.orders", "sales.orders", false}, {"orders", "order", false}} {
		if sameTable(c.a, c.b) != c.same {
			t.Errorf("%s, %s", c.a, c.b)
		}
	}
}

// TestNoteFor: only Postgres history drops values, so only it has a note.
func TestNoteFor(t *testing.T) {
	if NoteFor("postgres") != PostgresNote || !strings.Contains(PostgresNote, "no filter values") {
		t.Errorf("postgres: %q", NoteFor("postgres"))
	}
	for _, e := range []string{"sqlserver", "bigquery", "duckdb", ""} {
		if n := NoteFor(e); n != "" {
			t.Errorf("%s: %q", e, n)
		}
	}
}
