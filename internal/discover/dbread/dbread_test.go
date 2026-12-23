// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package dbread

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/edgecases"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

// recorder answers every query with an empty table, after the read-only
// guard, and keeps what was sent.
type recorder struct {
	sent []string
	fail map[string]bool // queries containing one of these words fail
}

func (r *recorder) run(_ context.Context, sql string) (*model.ResultTable, error) {
	if err := readonly.CheckSelect(sql); err != nil {
		return nil, err
	}
	r.sent = append(r.sent, sql)
	for w := range r.fail {
		if strings.Contains(sql, w) {
			return nil, errors.New("permission denied")
		}
	}
	return &model.ResultTable{}, nil
}

func dialects() map[string]Dialect {
	return map[string]Dialect{"postgres": Of(sqlm.Postgres), "tsql": Of(sqlm.TSQL), "bigquery": Of(sqlm.BigQuery), "duckdb": Of(sqlm.DuckDB)}
}

// TestReadersOnlyRead sends every catalog query through the read-only guard.
func TestReadersOnlyRead(t *testing.T) {
	ctx := context.Background()
	for name, read := range map[string]Reader{
		"postgres":  Postgres(Of(sqlm.Postgres)),
		"sqlserver": SQLServer(Of(sqlm.TSQL)),
		"bigquery":  BigQuery("proj.sales", "EU"),
		"files":     Files(Of(sqlm.DuckDB), []File{{Name: "orders", Columns: [][2]string{{"id", "INTEGER"}}}}),
	} {
		r := &recorder{}
		if _, err := read(ctx, r.run); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(r.sent) == 0 {
			t.Errorf("%s sent nothing", name)
		}
	}
}

// TestReadersSayWhatIsUnread checks that history the sign-in can't read
// becomes a note, not a failure, and that discovery asks for nothing more.
func TestReadersSayWhatIsUnread(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		read Reader
		word string
		want string
	}{
		"postgres":  {Postgres(Of(sqlm.Postgres)), "pg_stat_statements", "pg_stat_statements"},
		"sqlserver": {SQLServer(Of(sqlm.TSQL)), "query_store", "Query Store"},
		"bigquery":  {BigQuery("proj.sales", ""), "JOBS_BY_USER", "JOBS_BY_USER"},
	} {
		r := &recorder{fail: map[string]bool{tc.word: true}}
		cat, err := tc.read(ctx, r.run)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// SQL Server goes on to query insights, which Fabric keeps instead
		// of Query Store; the sign-in that can't read one can't read either.
		want := 1
		if name == "sqlserver" {
			r.fail["queryinsights"] = true
			if cat, err = tc.read(ctx, r.run); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want = 2
		}
		if len(cat.Unread) != want || !strings.Contains(cat.Unread[0], tc.want) {
			t.Errorf("%s: unread %v", name, cat.Unread)
		}
	}
}

// TestQueryInsightsStandInForQueryStore checks that on a Fabric endpoint,
// where Query Store can't be read, query insights is history instead.
func TestQueryInsightsStandInForQueryStore(t *testing.T) {
	r := &recorder{fail: map[string]bool{"query_store": true}}
	cat, err := SQLServer(Of(sqlm.TSQL))(context.Background(), r.run)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Unread) != 0 {
		t.Errorf("unread %v: query insights answered, so Query Store isn't missed", cat.Unread)
	}
	asked := false
	for _, q := range r.sent {
		asked = asked || strings.Contains(q, "queryinsights.frequently_run_queries")
	}
	if !asked {
		t.Error("query insights wasn't read")
	}
}

// TestProberQueriesOnlyRead writes every prober query in every dialect and
// sends it through the guard.
func TestProberQueriesOnlyRead(t *testing.T) {
	ctx := context.Background()
	tb := &discover.Table{Name: "sales.orders"}
	parent := &discover.Table{Name: "sales.customers"}
	for name, d := range dialects() {
		r := &recorder{}
		p := &Prober{D: d, Run: func(ctx context.Context, sql string) (*model.ResultTable, error) {
			if _, err := r.run(ctx, sql); err != nil {
				return nil, err
			}
			one := 1.0
			return &model.ResultTable{Rows: [][]model.Value{{{Num: &one}, {Num: &one}, {Num: &one}, {Num: &one}, {Num: &one}, {Num: &one}, {Num: &one}, {Num: &one}}}}, nil
		}}
		if _, err := p.NonNull(ctx, tb, []string{"amount", "order date"}); err != nil {
			t.Errorf("%s NonNull: %v", name, err)
		}
		if _, err := p.Distinct(ctx, tb, "region", 1000); err != nil {
			t.Errorf("%s Distinct: %v", name, err)
		}
		if _, err := p.DistinctFolded(ctx, tb, "region", 1000); err != nil {
			t.Errorf("%s DistinctFolded: %v", name, err)
		}
		if _, err := p.Unique(ctx, tb, []string{"id"}, d.Ident("is_current")+" = 1"); err != nil {
			t.Errorf("%s Unique: %v", name, err)
		}
		if _, err := p.Included(ctx, tb, []string{"customer_id"}, parent, []string{"id"}); err != nil {
			t.Errorf("%s Included: %v", name, err)
		}
		if _, _, _, _, err := p.FirstPeriod(ctx, tb, "day", "fiscal_period"); err != nil {
			t.Errorf("%s FirstPeriod: %v", name, err)
		}
		spec := retailcal.Spec{Table: "sales.dim_date", Date: "day", Year: "fiscal_year", Quarter: "fiscal_quarter", Period: "fiscal_period", Week: "fiscal_week"}
		if _, err := p.CalendarRows(ctx, &discover.Table{Name: "sales.dim_date"}, spec); err != nil {
			t.Errorf("%s CalendarRows: %v", name, err)
		}
		if n, _, err := p.Missing(ctx, tb, "order_date", spec, 5); err != nil || n != 1 {
			t.Errorf("%s Missing: %d %v", name, n, err)
		}
		for _, q := range r.sent {
			if strings.Contains(q, "SELECT *") {
				t.Errorf("%s: a query reads whole rows: %s", name, q)
			}
			if regexp.MustCompile(`TOP \(\d+\) DISTINCT`).MatchString(q) {
				t.Errorf("%s: SQL Server refuses TOP before DISTINCT: %s", name, q)
			}
		}
		if p.Queries != 9 {
			t.Errorf("%s: %d queries", name, p.Queries)
		}
	}
}

func TestKindOf(t *testing.T) {
	for typ, want := range map[string]discover.Kind{
		"numeric(12,2)": discover.KindNumber, "DECIMAL(38,2)": discover.KindNumber, "INT64": discover.KindNumber,
		"datetime2": discover.KindDate, "timestamp without time zone": discover.KindDate, "TIMESTAMP": discover.KindDate,
		"nvarchar": discover.KindText, "STRING": discover.KindText, "character varying": discover.KindText,
		"bit": discover.KindBool, "BOOLEAN": discover.KindBool, "uuid": discover.KindOther, "ARRAY<INT64>": discover.KindOther,
	} {
		if got, _ := KindOf(typ); got != want {
			t.Errorf("%s: %s, want %s", typ, got, want)
		}
	}
	if _, z := KindOf("timestamp with time zone"); !z {
		t.Error("timestamptz isn't zoned")
	}
	if _, z := KindOf("datetimeoffset"); !z {
		t.Error("datetimeoffset isn't zoned")
	}
}

func TestQueryStoreParamsAreStripped(t *testing.T) {
	for in, want := range map[string]string{
		"(@P1 int,@P2 nvarchar(10))SELECT SUM(a) FROM t WHERE b = @P1": "SELECT SUM(a) FROM t WHERE b = @P1",
		"(@p decimal(12,2)) SELECT 1":                                  "SELECT 1",
		"SELECT (1)":                                                   "SELECT (1)",
	} {
		if got := tsqlParams.ReplaceAllString(in, ""); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// TestFixtureTypesAreKnown checks that every type the edge-case fixtures
// use for real databases reads back as the kind the fixture means.
func TestFixtureTypesAreKnown(t *testing.T) {
	for typ, want := range map[string]discover.Kind{"int": discover.KindNumber, "decimal": discover.KindNumber,
		"text": discover.KindText, "date": discover.KindDate, "timestamp": discover.KindDate, "bool": discover.KindBool} {
		got, _ := KindOf(typ)
		fix, _ := edgecases.Kind(typ)
		if got != want || fix != want {
			t.Errorf("%s: reader %s, fixtures %s", typ, got, fix)
		}
	}
}

// TestSQLServerKeysWithoutForXML covers Fabric SQL endpoints and
// warehouses, which have no FOR XML: keys come from STRING_AGG, and when
// neither reads, discovery goes on with a note.
func TestSQLServerKeysWithoutForXML(t *testing.T) {
	ctx := context.Background()
	r := &recorder{fail: map[string]bool{"FOR XML": true}}
	cat, err := SQLServer(Of(sqlm.TSQL))(ctx, r.run)
	if err != nil {
		t.Fatal(err)
	}
	agg := false
	for _, q := range r.sent {
		agg = agg || strings.Contains(q, "STRING_AGG")
	}
	if !agg {
		t.Error("no STRING_AGG query after FOR XML failed")
	}
	for _, u := range cat.Unread {
		if strings.HasPrefix(u, "keys:") {
			t.Errorf("keys noted as unread though STRING_AGG read them: %v", cat.Unread)
		}
	}

	r = &recorder{fail: map[string]bool{"FOR XML": true, "STRING_AGG": true}}
	cat, err = SQLServer(Of(sqlm.TSQL))(ctx, r.run)
	if err != nil {
		t.Fatalf("discovery stopped when keys couldn't be read: %v", err)
	}
	found := false
	for _, u := range cat.Unread {
		found = found || strings.HasPrefix(u, "keys:")
	}
	if !found {
		t.Errorf("no keys note: %v", cat.Unread)
	}
}
