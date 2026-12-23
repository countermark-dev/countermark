// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/discover/edgecases"
	"github.com/countermark-dev/countermark/internal/discover/memdb"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

// The discovery edge cases run on real databases too. Each case's tables
// are created and filled, its views created where the database takes them,
// and discovery reads the database with the same readers and prober that
// countermark discover uses. The result must equal the case's golden.json,
// which the in-memory run checks too, so a database never changes what is
// proposed. Then every proposal is compiled the way gen compiles it and its
// value checked against the case's rows worked out directly.
//
// What a test database can't hold is added from the case as it is: query
// history (pg_stat_statements and Query Store only fill from real use),
// routines (each dialect writes them differently), a foreign key to columns
// that aren't unique (the database refuses it), and what the case says
// couldn't be read.

type flavor struct {
	name  string
	d     sqlm.Dialect
	types map[string]string
	lit   func(v memdb.Value, typ string) string
}

var (
	pgFlavor = flavor{name: "postgres", d: sqlm.Postgres,
		types: map[string]string{"int": "bigint", "decimal": "numeric(18,4)", "text": "text", "date": "date",
			"timestamp": "timestamp", "timestamptz": "timestamptz", "bool": "boolean"},
		lit: func(v memdb.Value, typ string) string { return stdLit(v, typ, sqlm.Postgres.Lit, true) }}
	tsqlFlavor = flavor{name: "sqlserver", d: sqlm.TSQL,
		types: map[string]string{"int": "bigint", "decimal": "decimal(18,4)", "text": "nvarchar(400)", "date": "date",
			"timestamp": "datetime2", "timestamptz": "datetimeoffset", "bool": "bit"},
		lit: func(v memdb.Value, typ string) string { return stdLit(v, typ, sqlm.TSQL.Lit, false) }}
	duckFlavor = flavor{name: "duckdb", d: sqlm.DuckDB,
		types: map[string]string{"int": "BIGINT", "decimal": "DECIMAL(18,4)", "text": "VARCHAR", "date": "DATE",
			"timestamp": "TIMESTAMP", "timestamptz": "TIMESTAMPTZ", "bool": "BOOLEAN"},
		lit: func(v memdb.Value, typ string) string { return stdLit(v, typ, sqlm.DuckDB.Lit, true) }}
)

// stdLit writes a fixture value as a literal. typed writes DATE '...' and
// TIMESTAMP '...'; SQL Server takes plain strings.
func stdLit(v memdb.Value, typ string, text func(string) string, typed bool) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if typed {
			return strings.ToUpper(strconv.FormatBool(x))
		}
		if x {
			return "1"
		}
		return "0"
	case time.Time:
		var s, kw string
		switch typ {
		case "date":
			s, kw = x.Format("2006-01-02"), "DATE"
		case "timestamptz":
			s, kw = x.Format("2006-01-02 15:04:05-07:00"), "TIMESTAMPTZ"
		default:
			s, kw = x.Format("2006-01-02 15:04:05"), "TIMESTAMP"
		}
		if typed {
			return kw + " '" + s + "'"
		}
		return "'" + s + "'"
	case string:
		return text(x)
	}
	return text(fmt.Sprint(v))
}

func discoveryCases(t *testing.T) []*edgecases.Case {
	t.Helper()
	all, err := edgecases.Load("../../testdata/edge-cases")
	if err != nil {
		t.Fatal(err)
	}
	var out []*edgecases.Case
	for _, c := range all {
		// KQL cases run in memory and on the Kusto emulator, not here.
		if c.Kind == "discovery" && c.Dialect == "" {
			out = append(out, c)
		}
	}
	return out
}

// fixtureSQL creates a case's schemas, tables, rows and keys. It returns the
// statements and the foreign keys the database can't hold.
func fixtureSQL(f flavor, c *edgecases.Case) (stmts []string, injected map[string][]discover.FK, err error) {
	injected = map[string][]discover.FK{}
	schemas := map[string]bool{}
	pk := map[string][]string{}
	views := map[string]bool{}
	for _, td := range c.Tables {
		pk[strings.ToLower(td.Name)] = td.PK
		if td.View {
			views[strings.ToLower(td.Name)] = true
		}
		if i := strings.Index(td.Name, "."); i > 0 && !schemas[td.Name[:i]] {
			schemas[td.Name[:i]] = true
			s := f.d.Ident(td.Name[:i])
			if f.name == "sqlserver" {
				stmts = append(stmts, "CREATE SCHEMA "+s)
			} else {
				stmts = append(stmts, "CREATE SCHEMA IF NOT EXISTS "+s)
			}
		}
	}
	for _, td := range c.Tables {
		if td.View {
			continue
		}
		var cols []string
		for _, cd := range td.Columns {
			typ, ok := f.types[cd.Type]
			if !ok {
				return nil, nil, fmt.Errorf("%s.%s: no %s type for %s", td.Name, cd.Name, f.name, cd.Type)
			}
			cols = append(cols, f.d.Ident(cd.Name)+" "+typ)
		}
		if len(td.PK) > 0 {
			var k []string
			for _, p := range td.PK {
				k = append(k, f.d.Ident(p))
			}
			cols = append(cols, "PRIMARY KEY ("+strings.Join(k, ", ")+")")
		}
		stmts = append(stmts, "CREATE TABLE "+f.d.Table(td.Name)+" ("+strings.Join(cols, ", ")+")")
		rows, err := td.Data()
		if err != nil {
			return nil, nil, err
		}
		var names []string
		for _, cd := range td.Columns {
			names = append(names, f.d.Ident(cd.Name))
		}
		for i := 0; i < len(rows); i += 500 {
			var vals []string
			for _, r := range rows[i:min(i+500, len(rows))] {
				var vs []string
				for k, v := range r {
					vs = append(vs, f.lit(v, td.Columns[k].Type))
				}
				vals = append(vals, "("+strings.Join(vs, ", ")+")")
			}
			stmts = append(stmts, "INSERT INTO "+f.d.Table(td.Name)+" ("+strings.Join(names, ", ")+") VALUES "+strings.Join(vals, ", "))
		}
	}
	for _, td := range c.Tables {
		for n, fk := range td.FKs {
			ref := pk[strings.ToLower(fk.Ref)]
			if fk.Inferred || strings.Join(ref, ",") != strings.Join(fk.RefCols, ",") || views[strings.ToLower(td.Name)] {
				injected[strings.ToLower(td.Name)] = append(injected[strings.ToLower(td.Name)], fk)
				continue
			}
			var a, b []string
			for i := range fk.Cols {
				a, b = append(a, f.d.Ident(fk.Cols[i])), append(b, f.d.Ident(fk.RefCols[i]))
			}
			name := f.d.Ident(fmt.Sprintf("fk_%d_%s_%d", c.ID, strings.ToLower(strings.NewReplacer(".", "_", " ", "_").Replace(td.Name)), n))
			switch f.name {
			case "postgres":
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s) NOT VALID",
					f.d.Table(td.Name), name, strings.Join(a, ", "), f.d.Table(fk.Ref), strings.Join(b, ", ")))
			case "sqlserver":
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s WITH NOCHECK ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
					f.d.Table(td.Name), name, strings.Join(a, ", "), f.d.Table(fk.Ref), strings.Join(b, ", ")))
			default:
				injected[strings.ToLower(td.Name)] = append(injected[strings.ToLower(td.Name)], fk)
			}
		}
	}
	return stmts, injected, nil
}

// viewSQL creates the case's views, tables marked as views included.
func viewSQL(f flavor, c *edgecases.Case) []struct{ name, sql string } {
	var out []struct{ name, sql string }
	for _, v := range c.Views {
		out = append(out, struct{ name, sql string }{v.Name, "CREATE VIEW " + f.d.Table(v.Name) + " AS " + v.SQL})
	}
	return out
}

// fromCase finishes a catalog read from a database with what the database
// can't hold, and keeps only the case's tables: a view the case defines
// only as evidence is a definition, not a table.
func fromCase(cat *discover.Catalog, c *edgecases.Case, injected map[string][]discover.FK, created map[string]bool) {
	keep := map[string]bool{}
	for _, td := range c.Tables {
		keep[strings.ToLower(td.Name)] = true
	}
	var tables []discover.Table
	for _, t := range cat.Tables {
		if keep[strings.ToLower(t.Name)] {
			t.FKs = append(t.FKs, injected[strings.ToLower(t.Name)]...)
			tables = append(tables, t)
		}
	}
	cat.Tables = tables
	var defs []discover.Def
	for _, d := range cat.Defs {
		if d.Kind == "view" {
			defs = append(defs, d)
		}
	}
	for _, v := range c.Views {
		if !created[strings.ToLower(v.Name)] {
			defs = append(defs, discover.Def{Kind: "view", Name: v.Name, SQL: v.SQL})
		}
	}
	for _, r := range c.Routines {
		defs = append(defs, discover.Def{Kind: "routine", Name: r.Name, SQL: r.SQL})
	}
	for _, h := range c.History {
		runs := h.Runs
		if runs == 0 {
			runs = 1
		}
		defs = append(defs, discover.Def{Kind: "history", SQL: h.SQL, Runs: runs})
	}
	for _, e := range c.Examples {
		defs = append(defs, discover.Def{Kind: "example", Name: e.Name, SQL: e.SQL})
	}
	cat.Defs, cat.Unread, cat.Denied = defs, c.Unread, c.Denied
}

// checkDiscovered compares a database's result with the golden file, then
// checks every proposal's value against the rows.
func checkDiscovered(t *testing.T, c *edgecases.Case, res *discover.Result, f flavor, run sqlm.Runner) {
	t.Helper()
	compared := res
	if f.name == "sqlserver" {
		// SQL Server quotes with brackets where the case has "".
		cp := *res
		cp.Proposals = make([]discover.Proposal, len(res.Proposals))
		for i, p := range res.Proposals {
			p.Expr, p.Filter = sqlQuotes(p.Expr), sqlQuotes(p.Filter)
			alts := make([]discover.Alt, len(p.Alternatives))
			for j, a := range p.Alternatives {
				a.Expr, a.Filter = sqlQuotes(a.Expr), sqlQuotes(a.Filter)
				alts[j] = a
			}
			p.Alternatives = alts
			cp.Proposals[i] = p
		}
		compared = &cp
	}
	edgecases.Check(t, c.For(f.name), compared)
	got, err := json.MarshalIndent(edgecases.Golden(res), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	g := string(got) + "\n"
	if f.name == "sqlserver" {
		// And the golden file has "" too.
		g = bracketsToQuotes(g)
	}
	want, err := os.ReadFile(filepath.Join("../../testdata/edge-cases", c.Folder(), c.GoldenFile(f.name)))
	if err != nil {
		t.Fatalf("%v; %s gives:\n%s", err, f.name, g)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != g {
		t.Errorf("%s gives a different result from golden.json:\n%s", f.name, g)
	}
	_, mem, err := c.Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range res.Proposals {
		node := p.YAML()
		var m map[string]any
		if err := node.Decode(&m); err != nil {
			t.Fatal(err)
		}
		ms, err := sqlm.ParseMeasures(f.name, []any{m})
		if err != nil {
			t.Errorf("%s: countermark.yaml can't read what discover wrote: %v", p.Name, err)
			continue
		}
		e := &sqlm.Engine{D: f.d, Run: run, Measures: ms}
		defs := []struct{ name, expr, filter string }{{p.Name, p.Expr, p.Filter}}
		for i, a := range p.Alternatives {
			expr := a.Expr
			if expr == "" {
				expr = p.Expr
			}
			defs = append(defs, struct{ name, expr, filter string }{p.Name + sqlm.AltSep + strconv.Itoa(i+1), expr, a.Filter})
		}
		for _, d := range defs {
			text, err := e.Compile(model.Query{Measure: d.name})
			if err != nil {
				t.Errorf("%s: %v", d.name, err)
				continue
			}
			r, err := e.Execute(context.Background(), text)
			if err != nil {
				t.Errorf("%s: %s: %v", d.name, text, err)
				continue
			}
			want, ok, err := mem.Tables[strings.ToLower(p.Table)].Aggregate(unquote(d.expr), unquote(d.filter))
			if err != nil {
				t.Errorf("%s: worked out directly: %v", d.name, err)
				continue
			}
			var gotV *float64
			if len(r.Rows) == 1 && len(r.Rows[0]) == 1 {
				gotV = r.Rows[0][0].Num
			}
			switch {
			case !ok && gotV == nil:
			case !ok || gotV == nil:
				t.Errorf("%s: %s gave %v, worked out directly %v (ok %v)", d.name, f.name, gotV, want, ok)
			case math.Abs(*gotV-want) > 1e-6*math.Max(1, math.Abs(want)):
				t.Errorf("%s: %s gave %v, worked out directly %v", d.name, f.name, *gotV, want)
			}
		}
		if p.Calendar != nil {
			checkCalendarJoin(t, f, e, p, mem)
		}
	}
}

// checkCalendarJoin compiles fiscal questions on a measure with a retail
// calendar, runs them, and checks each against the rows between the
// period's first and last day, worked out directly.
func checkCalendarJoin(t *testing.T, f flavor, e *sqlm.Engine, p discover.Proposal, mem *memdb.DB) {
	t.Helper()
	ctx := context.Background()
	rows, err := mem.CalendarRows(ctx, &discover.Table{Name: p.Calendar.Table}, *p.Calendar)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := retailcal.Check(*p.Calendar, rows)
	if err != nil {
		t.Fatalf("the calendar discovery chose doesn't check: %v", err)
	}
	ref := func(field string) string { return p.Table + "[" + p.DateColumn + "." + field + "]" }
	type ask struct {
		filters  map[string]string
		from, to time.Time
	}
	var asks []ask
	for _, y := range rc.Years {
		fy := strconv.Itoa(y.Year)
		per := y.Periods[2]
		asks = append(asks, ask{map[string]string{ref("fiscal_year"): fy, ref("fiscal_period"): "3"}, per.Start, per.End})
		asks = append(asks, ask{map[string]string{ref("fiscal_year"): fy, ref("fiscal_quarter"): "2"}, y.Periods[3].Start, y.Periods[5].End})
		if y.Weeks == 53 && p.Calendar.Week != "" {
			asks = append(asks, ask{map[string]string{ref("fiscal_year"): fy, ref("fiscal_week"): "53"}, y.End.AddDate(0, 0, -6), y.End})
		}
	}
	for _, a := range asks {
		text, err := e.Compile(model.Query{Measure: p.Name, Filters: a.filters})
		if err != nil {
			t.Errorf("%s %v: %v", p.Name, a.filters, err)
			continue
		}
		r, err := e.Execute(ctx, text)
		if err != nil {
			t.Errorf("%s: %s: %v", p.Name, text, err)
			continue
		}
		filter := p.DateColumn + " >= DATE '" + a.from.Format("2006-01-02") + "' AND " + p.DateColumn + " < DATE '" + a.to.AddDate(0, 0, 1).Format("2006-01-02") + "'"
		if p.Filter != "" {
			filter = "(" + unquote(p.Filter) + ") AND " + filter
		}
		want, ok, err := mem.Tables[strings.ToLower(p.Table)].Aggregate(unquote(p.Expr), filter)
		if err != nil {
			t.Errorf("%s: worked out directly: %v", p.Name, err)
			continue
		}
		var got *float64
		if len(r.Rows) == 1 && len(r.Rows[0]) == 1 {
			got = r.Rows[0][0].Num
		}
		switch {
		case !ok && got == nil:
		case !ok || got == nil:
			t.Errorf("%s %v: %s gave %v, worked out directly %v (ok %v): %s", p.Name, a.filters, f.name, got, want, ok, text)
		case math.Abs(*got-want) > 1e-6*math.Max(1, math.Abs(want)):
			t.Errorf("%s %v: %s gave %v, worked out directly %v: %s", p.Name, a.filters, f.name, *got, want, text)
		}
	}
}

func bracketsToQuotes(s string) string {
	var b strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		switch {
		case !in && s[i] == '[' && i > 0 && s[i-1] != '"' && s[i-1] != ' ' && s[i-1] != '\n' && s[i-1] != ':':
			in = true
			b.WriteString(`\"`)
		case in && s[i] == ']' && i+1 < len(s) && s[i+1] == ']':
			b.WriteByte(']')
			i++
		case in && s[i] == ']':
			in = false
			b.WriteString(`\"`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// unquote turns the dialect's quoted names back to the "" memdb reads.
func unquote(s string) string {
	if !strings.Contains(s, "[") {
		return s
	}
	var b strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		switch {
		case !in && s[i] == '[':
			in = true
			b.WriteByte('"')
		case in && s[i] == ']' && i+1 < len(s) && s[i+1] == ']':
			b.WriteByte(']')
			i++
		case in && s[i] == ']':
			in = false
			b.WriteByte('"')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// TestDiscoveryIntegrationPostgres runs every discovery case on Postgres,
// reading the catalog from pg_class, pg_constraint and pg_views.
func TestDiscoveryIntegrationPostgres(t *testing.T) {
	addr := os.Getenv("COUNTERMARK_TEST_POSTGRES")
	pass := os.Getenv("COUNTERMARK_TEST_POSTGRES_PASSWORD")
	if addr == "" || pass == "" {
		t.Skip("COUNTERMARK_TEST_POSTGRES isn't set")
	}
	ctx := context.Background()
	open := func(db string) *sql.DB {
		u := &url.URL{Scheme: "postgres", User: url.UserPassword("postgres", pass), Host: addr, Path: "/" + db, RawQuery: "sslmode=disable&timezone=UTC"}
		d, err := sql.Open("pgx", u.String())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	admin := open("postgres")
	defer admin.Close()
	waitFor(t, admin)
	for _, c := range discoveryCases(t) {
		t.Run(c.Folder(), func(t *testing.T) {
			name := fmt.Sprintf("cm_edge_%03d", c.ID)
			for _, s := range []string{"DROP DATABASE IF EXISTS " + name, "CREATE DATABASE " + name} {
				if _, err := admin.ExecContext(ctx, s); err != nil {
					t.Fatalf("%s: %v", s, err)
				}
			}
			db := open(name)
			defer db.Close()
			stmts, injected, err := fixtureSQL(pgFlavor, c)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range stmts {
				if _, err := db.ExecContext(ctx, s); err != nil {
					t.Fatalf("%.120s: %v", s, err)
				}
			}
			created := createViews(t, db, pgFlavor, c)
			if _, err := db.ExecContext(ctx, "ANALYZE"); err != nil {
				t.Fatal(err)
			}
			run := sqlm.DB(db, true)
			e := &sqlm.Engine{D: sqlm.Postgres, Run: run}
			cat, err := dbread.Postgres(dbread.Of(sqlm.Postgres))(ctx, e.Execute)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range cat.Defs {
				if d.Kind == "view" && !created[strings.ToLower(d.Name)] {
					t.Errorf("read a view that wasn't created: %s", d.Name)
				}
			}
			fromCase(cat, c, injected, created)
			pr := &dbread.Prober{D: dbread.Of(sqlm.Postgres), Run: e.Execute}
			res, err := discover.Propose(ctx, cat, pr, discover.Options{Quote: sqlm.Postgres.Ident})
			if err != nil {
				t.Fatal(err)
			}
			checkDiscovered(t, c, res, pgFlavor, run)
		})
	}
}

// TestDiscoveryIntegrationSQLServer runs every discovery case on SQL
// Server, reading the catalog from sys.objects, sys.foreign_keys and
// sys.sql_modules.
func TestDiscoveryIntegrationSQLServer(t *testing.T) {
	addr := os.Getenv("COUNTERMARK_TEST_SQLSERVER")
	pass := os.Getenv("COUNTERMARK_TEST_SQLSERVER_PASSWORD")
	if addr == "" || pass == "" {
		t.Skip("COUNTERMARK_TEST_SQLSERVER isn't set")
	}
	ctx := context.Background()
	open := func(db string) *sql.DB {
		u := &url.URL{Scheme: "sqlserver", User: url.UserPassword("sa", pass), Host: addr,
			RawQuery: url.Values{"database": {db}, "TrustServerCertificate": {"true"}}.Encode()}
		c, err := mssql.NewConnector(u.String())
		if err != nil {
			t.Fatal(err)
		}
		return sql.OpenDB(c)
	}
	master := open("master")
	defer master.Close()
	waitFor(t, master)
	for _, c := range discoveryCases(t) {
		t.Run(c.Folder(), func(t *testing.T) {
			name := fmt.Sprintf("cm_edge_%03d", c.ID)
			for _, s := range []string{"IF DB_ID('" + name + "') IS NOT NULL DROP DATABASE " + name, "CREATE DATABASE " + name} {
				if _, err := master.ExecContext(ctx, s); err != nil {
					t.Fatalf("%s: %v", s, err)
				}
			}
			db := open(name)
			defer db.Close()
			stmts, injected, err := fixtureSQL(tsqlFlavor, c)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range stmts {
				if _, err := db.ExecContext(ctx, s); err != nil {
					t.Fatalf("%.120s: %v", s, err)
				}
			}
			created := createViews(t, db, tsqlFlavor, c)
			run := sqlm.DB(db, false)
			e := &sqlm.Engine{D: sqlm.TSQL, Run: run}
			cat, err := dbread.SQLServer(dbread.Of(sqlm.TSQL))(ctx, e.Execute)
			if err != nil {
				t.Fatal(err)
			}
			fromCase(cat, c, injected, created)
			pr := &dbread.Prober{D: dbread.Of(sqlm.TSQL), Run: e.Execute}
			res, err := discover.Propose(ctx, cat, pr, discover.Options{Quote: sqlm.TSQL.Ident})
			if err != nil {
				t.Fatal(err)
			}
			checkDiscovered(t, c, res, tsqlFlavor, run)
		})
	}
}

func waitFor(t *testing.T, db *sql.DB) {
	t.Helper()
	var err error
	for i := 0; i < 30; i++ { // the container may still be starting
		if err = db.PingContext(context.Background()); err == nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatal(err)
}

// createViews creates each view the database takes. A view it refuses,
// like one with an unnamed column on SQL Server, is added from the case.
func createViews(t *testing.T, db *sql.DB, f flavor, c *edgecases.Case) map[string]bool {
	t.Helper()
	created := map[string]bool{}
	for _, v := range viewSQL(f, c) {
		if _, err := db.ExecContext(context.Background(), v.sql); err != nil {
			t.Logf("%s didn't take view %s, so it's added from the case: %v", f.name, v.name, err)
			continue
		}
		created[strings.ToLower(v.name)] = true
	}
	return created
}

// TestDiscoveryIntegrationDuckDB runs every discovery case's prober queries
// on DuckDB. A files source has no keys or views, so the catalog is the
// case's; what this checks is every count discovery asks DuckDB for.
func TestDiscoveryIntegrationDuckDB(t *testing.T) {
	duck := os.Getenv("COUNTERMARK_TEST_DUCKDB")
	if duck == "" {
		t.Skip("COUNTERMARK_TEST_DUCKDB isn't set")
	}
	ctx := context.Background()
	for _, c := range discoveryCases(t) {
		t.Run(c.Folder(), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "case.duckdb")
			stmts, _, err := fixtureSQL(duckFlavor, c)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range viewSQL(duckFlavor, c) {
				for _, td := range c.Tables {
					if td.View && strings.EqualFold(td.Name, v.name) {
						stmts = append(stmts, v.sql)
					}
				}
			}
			if _, err := duckExec(ctx, duck, file, false, strings.Join(stmts, ";\n")+";\n"); err != nil {
				t.Fatal(err)
			}
			run := func(ctx context.Context, text string) (*model.ResultTable, error) {
				q := strings.TrimRight(strings.TrimSpace(text), ";")
				out, err := duckExec(ctx, duck, file, true, "DESCRIBE "+q+";\n"+q+";\n")
				if err != nil {
					return nil, err
				}
				return parseDuckJSON(out)
			}
			cat, _, err := c.Build()
			if err != nil {
				t.Fatal(err)
			}
			e := &sqlm.Engine{D: sqlm.DuckDB, Run: run}
			pr := &dbread.Prober{D: dbread.Of(sqlm.DuckDB), Run: e.Execute}
			res, err := discover.Propose(ctx, cat, pr, discover.Options{Quote: sqlm.DuckDB.Ident})
			if err != nil {
				t.Fatal(err)
			}
			checkDiscovered(t, c, res, duckFlavor, run)
		})
	}
}

// duckExec runs a script on a DuckDB database file, read-only or not.
func duckExec(ctx context.Context, command, file string, readOnly bool, script string) ([]byte, error) {
	args := []string{"-json", "-bail"}
	if readOnly {
		args = append(args, "-readonly")
	}
	cmd := exec.CommandContext(ctx, command, append(args, file)...)
	cmd.Stdin = strings.NewReader(script)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AI_AGENT=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("duckdb: %w: %s", err, strings.TrimSpace(errb.String()+out.String()))
	}
	return out.Bytes(), nil
}

// sqlQuotes turns T-SQL's [name] into "name", leaving string literals alone.
func sqlQuotes(s string) string {
	var b strings.Builder
	inStr, inName := false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case inStr:
			b.WriteByte(ch)
			if ch == '\'' {
				inStr = false
			}
		case inName && ch == ']' && i+1 < len(s) && s[i+1] == ']':
			b.WriteByte(']')
			i++
		case inName && ch == ']':
			inName = false
			b.WriteByte('"')
		case inName && ch == '"':
			b.WriteString(`""`)
		case !inName && ch == '\'':
			inStr = true
			b.WriteByte(ch)
		case !inName && ch == '[':
			inName = true
			b.WriteByte('"')
		default:
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func TestSQLQuotes(t *testing.T) {
	for in, want := range map[string]string{
		`SUM([select])`:              `SUM("select")`,
		`[status] = 'a[b]'`:          `"status" = 'a[b]'`,
		`[a]]b] <> [x"y]`:            `"a]b" <> "x""y"`,
		`COUNT(DISTINCT [Größe])`:    `COUNT(DISTINCT "Größe")`,
		`[o].[region] IN ('N', 'S')`: `"o"."region" IN ('N', 'S')`,
	} {
		if got := sqlQuotes(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// TestDiscoveryBudgetIntegration is the performance budget for discovery:
// 50 tables on Postgres, with keys, views and 5,000 rows each, are read and
// proposed in under 30 seconds, and no query discovery sends loads a whole
// table: every one is a catalog read, an aggregate or a limited read.
func TestDiscoveryBudgetIntegration(t *testing.T) {
	addr := os.Getenv("COUNTERMARK_TEST_POSTGRES")
	pass := os.Getenv("COUNTERMARK_TEST_POSTGRES_PASSWORD")
	if addr == "" || pass == "" {
		t.Skip("COUNTERMARK_TEST_POSTGRES isn't set")
	}
	ctx := context.Background()
	open := func(db string) *sql.DB {
		u := &url.URL{Scheme: "postgres", User: url.UserPassword("postgres", pass), Host: addr, Path: "/" + db, RawQuery: "sslmode=disable&timezone=UTC"}
		d, err := sql.Open("pgx", u.String())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	admin := open("postgres")
	defer admin.Close()
	waitFor(t, admin)
	for _, s := range []string{"DROP DATABASE IF EXISTS cm_budget", "CREATE DATABASE cm_budget"} {
		if _, err := admin.ExecContext(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	db := open("cm_budget")
	defer db.Close()
	const tables, views = 50, 9 // a view on every fifth table
	setup := []string{"CREATE SCHEMA shop", `CREATE TABLE shop.customers (id int PRIMARY KEY, region text, segment text)`,
		`INSERT INTO shop.customers SELECT g, (ARRAY['North','South','East','West'])[1 + g % 4], (ARRAY['Retail','Business'])[1 + g % 2] FROM generate_series(1, 500) g`}
	for i := 1; i < tables; i++ {
		tn := fmt.Sprintf("shop.t%02d", i)
		setup = append(setup,
			fmt.Sprintf(`CREATE TABLE %s (id int PRIMARY KEY, customer_id int REFERENCES shop.customers(id), order_date date, status text, amount numeric(12,2), qty int)`, tn),
			fmt.Sprintf(`INSERT INTO %s SELECT g, 1 + g %% 500, DATE '2024-01-01' + (g %% 700), (ARRAY['shipped','returned','open'])[1 + g %% 3], (g %% 97) * 1.5, 1 + g %% 5 FROM generate_series(1, 5000) g`, tn))
		if i%5 == 0 {
			setup = append(setup, fmt.Sprintf(`CREATE VIEW shop.v%02d AS SELECT status, SUM(amount) AS revenue FROM %s WHERE status <> 'returned' GROUP BY status`, i, tn))
		}
	}
	setup = append(setup, "ANALYZE")
	for _, s := range setup {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatalf("%.100s: %v", s, err)
		}
	}

	bounded := regexp.MustCompile(`(?i)\b(LIMIT|COUNT\(|MIN\(|MAX\(|SUM\(|EXISTS|pg_|information_schema)`)
	var sent []string
	run := sqlm.DB(db, true)
	e := &sqlm.Engine{D: sqlm.Postgres, Run: run}
	exec := func(ctx context.Context, q string) (*model.ResultTable, error) {
		sent = append(sent, q)
		return e.Execute(ctx, q)
	}
	start := time.Now()
	cat, err := dbread.Postgres(dbread.Of(sqlm.Postgres))(ctx, exec)
	if err != nil {
		t.Fatal(err)
	}
	pr := &dbread.Prober{D: dbread.Of(sqlm.Postgres), Run: exec}
	res, err := discover.Propose(ctx, cat, pr, discover.Options{Quote: sqlm.Postgres.Ident})
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("discovery on %d tables: %v, %d queries, %d proposals", len(cat.Tables), took.Round(time.Millisecond), len(sent), len(res.Proposals))
	if len(cat.Tables) != tables+views {
		t.Errorf("read %d tables and views, want %d", len(cat.Tables), tables+views)
	}
	if took > 30*time.Second {
		t.Errorf("discovery on %d tables took %v; the budget is 30 seconds", tables, took)
	}
	for _, q := range sent {
		if !bounded.MatchString(q) {
			t.Errorf("a query could load a whole table: %s", q)
		}
	}
	if len(res.Proposals) < tables {
		t.Errorf("only %d proposals from %d tables", len(res.Proposals), tables)
	}
}
