// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package dbread

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/model"
)

// RowCap is where an exact row count stops when the database keeps no
// estimate: counting further adds nothing the rules use.
const RowCap = 1_000_000

// HistoryCap is the most queries read from history, most-run first.
const HistoryCap = 5000

// builder collects a catalog from the rows of several catalog queries.
type builder struct {
	cat    discover.Catalog
	byName map[string]int
}

func newBuilder() *builder { return &builder{byName: map[string]int{}} }

func (b *builder) table(name string) *discover.Table {
	if i, ok := b.byName[strings.ToLower(name)]; ok {
		return &b.cat.Tables[i]
	}
	return nil
}

func (b *builder) add(name string, view bool, rows int64) {
	if b.table(name) != nil {
		return
	}
	b.byName[strings.ToLower(name)] = len(b.cat.Tables)
	b.cat.Tables = append(b.cat.Tables, discover.Table{Name: name, View: view, Rows: rows})
}

func (b *builder) column(table, name, typ string) {
	if t := b.table(table); t != nil {
		t.Columns = append(t.Columns, column(name, typ))
	}
}

// done drops tables with no readable columns, and sorts.
func (b *builder) done() *discover.Catalog {
	kept := b.cat.Tables[:0]
	for _, t := range b.cat.Tables {
		if len(t.Columns) > 0 {
			kept = append(kept, t)
		}
	}
	b.cat.Tables = kept
	b.cat.Sort()
	return &b.cat
}

// countMissing counts the rows of every table with no estimate, up to
// RowCap, with one capped query each.
func countMissing(ctx context.Context, run Exec, d Dialect, b *builder) {
	for i := range b.cat.Tables {
		t := &b.cat.Tables[i]
		if t.Rows > 0 || len(t.Columns) == 0 {
			continue
		}
		inner := "SELECT 1 AS x FROM " + d.Table(t.Name)
		if d.TopFirst {
			inner = fmt.Sprintf("SELECT TOP (%d) 1 AS x FROM %s", RowCap+1, d.Table(t.Name))
		} else {
			inner += fmt.Sprintf(" LIMIT %d", RowCap+1)
		}
		r, err := run(ctx, "SELECT "+d.Count+" AS countermark_n FROM ("+inner+") c")
		if err != nil || len(r.Rows) != 1 {
			b.cat.Denied = append(b.cat.Denied, t.Name)
			t.Columns = nil
			continue
		}
		t.Rows = int64(num(r.Rows[0][0]))
	}
}

// keys turns rows of (kind, schema, table, columns, ref schema, ref table,
// ref columns), columns joined by commas, into keys.
func (b *builder) keys(rows [][]model.Value, schemaless bool) {
	for _, r := range rows {
		if len(r) < 7 {
			continue
		}
		name := func(s, t string) string {
			if schemaless || s == "" {
				return t
			}
			return s + "." + t
		}
		t := b.table(name(text(r[1]), text(r[2])))
		if t == nil {
			continue
		}
		cols := splitCols(text(r[3]))
		switch strings.ToLower(text(r[0])) {
		case "p", "primary key":
			t.PK = cols
		case "f", "foreign key":
			ref := b.table(name(text(r[4]), text(r[5])))
			rc := splitCols(text(r[6]))
			if ref == nil || len(rc) != len(cols) || len(cols) == 0 {
				continue
			}
			t.FKs = append(t.FKs, discover.FK{Cols: cols, Ref: ref.Name, RefCols: rc})
		}
	}
}

func splitCols(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// tsqlParams is the parameter list Query Store puts before a statement:
// (@P1 int,@P2 nvarchar(10))SELECT ...
var tsqlParams = regexp.MustCompile(`^\s*\((@[^()]*(\([^()]*\))?[^()]*)*\)\s*`)

// Reader reads the catalog of one database.
type Reader func(ctx context.Context, run Exec) (*discover.Catalog, error)

func rows(ctx context.Context, run Exec, sql string) ([][]model.Value, error) {
	t, err := run(ctx, sql)
	if err != nil {
		return nil, err
	}
	return t.Rows, nil
}

// Postgres reads a Postgres database: pg_class for tables, views and row
// estimates, information_schema for columns, pg_constraint for keys,
// pg_views and pg_proc for definitions, and pg_stat_statements when the
// sign-in can read it.
func Postgres(d Dialect) Reader {
	return func(ctx context.Context, run Exec) (*discover.Catalog, error) {
		b := newBuilder()
		const skip = `NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp%'`
		ts, err := rows(ctx, run, `SELECT n.nspname AS s, c.relname AS t, c.relkind AS k, CAST(c.reltuples AS bigint) AS r,
  has_table_privilege(c.oid, 'SELECT') AS ok
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'v', 'm', 'p') AND n.nspname `+skip+` AND NOT c.relispartition`)
		if err != nil {
			return nil, err
		}
		for _, r := range ts {
			name := text(r[0]) + "." + text(r[1])
			if !truthy(r[4]) {
				b.cat.Denied = append(b.cat.Denied, name)
				continue
			}
			k := text(r[2])
			b.add(name, k == "v" || k == "m", max(int64(num(r[3])), 0))
		}
		cs, err := rows(ctx, run, `SELECT table_schema, table_name, column_name, data_type FROM information_schema.columns
WHERE table_schema NOT IN ('pg_catalog', 'information_schema') ORDER BY table_schema, table_name, ordinal_position`)
		if err != nil {
			return nil, err
		}
		for _, r := range cs {
			b.column(text(r[0])+"."+text(r[1]), text(r[2]), text(r[3]))
		}
		ks, err := rows(ctx, run, `SELECT con.contype, n.nspname, cl.relname,
  (SELECT string_agg(a.attname, ',' ORDER BY k.o) FROM unnest(con.conkey) WITH ORDINALITY AS k(n, o)
     JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.n),
  fn.nspname, fc.relname,
  (SELECT string_agg(a.attname, ',' ORDER BY k.o) FROM unnest(con.confkey) WITH ORDINALITY AS k(n, o)
     JOIN pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = k.n)
FROM pg_constraint con
JOIN pg_class cl ON cl.oid = con.conrelid JOIN pg_namespace n ON n.oid = cl.relnamespace
LEFT JOIN pg_class fc ON fc.oid = con.confrelid LEFT JOIN pg_namespace fn ON fn.oid = fc.relnamespace
WHERE con.contype IN ('p', 'f') AND n.nspname `+skip)
		if err != nil {
			return nil, err
		}
		b.keys(ks, false)
		countMissing(ctx, run, d, b)

		vs, err := rows(ctx, run, `SELECT schemaname, viewname, definition FROM pg_views WHERE schemaname NOT IN ('pg_catalog', 'information_schema')
UNION ALL SELECT schemaname, matviewname, definition FROM pg_matviews WHERE schemaname NOT IN ('pg_catalog', 'information_schema')`)
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "view definitions: reading pg_views would add the views your team wrote")
		}
		for _, r := range vs {
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "view", Name: text(r[0]) + "." + text(r[1]), SQL: text(r[2])})
		}
		ps, err := rows(ctx, run, `SELECT n.nspname, p.proname, p.prosrc FROM pg_proc p
JOIN pg_namespace n ON n.oid = p.pronamespace JOIN pg_language l ON l.oid = p.prolang
WHERE n.nspname `+skip+` AND p.prokind IN ('f', 'p') AND l.lanname IN ('sql', 'plpgsql')`)
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "routines: reading pg_proc would add the functions your team wrote")
		}
		for _, r := range ps {
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "routine", Name: text(r[0]) + "." + text(r[1]), SQL: text(r[2])})
		}
		hs, err := rows(ctx, run, fmt.Sprintf(`SELECT query, calls FROM pg_stat_statements
WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database()) ORDER BY calls DESC LIMIT %d`, HistoryCap))
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "pg_stat_statements: with the extension on and pg_read_all_stats, the queries people ran would add evidence")
		}
		hidden := 0
		for _, r := range hs {
			q := text(r[0])
			if strings.HasPrefix(q, "<insufficient privilege>") {
				hidden++
				continue
			}
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "history", SQL: q, Runs: int64(num(r[1]))})
		}
		if hidden > 0 {
			b.cat.Unread = append(b.cat.Unread, fmt.Sprintf("pg_stat_statements: %d queries by other users are hidden; pg_read_all_stats would add them", hidden))
		}
		return b.done(), nil
	}
}

// SQLServer reads SQL Server or Azure SQL: sys.objects and sys.partitions
// for tables, views and row counts, INFORMATION_SCHEMA for columns, sys
// keys, sys.sql_modules for definitions, and Query Store when the sign-in
// can read it.
func SQLServer(d Dialect) Reader {
	return func(ctx context.Context, run Exec) (*discover.Catalog, error) {
		b := newBuilder()
		ts, err := rows(ctx, run, `SELECT s.name AS s, o.name AS t, o.type AS k,
  (SELECT SUM(p.rows) FROM sys.partitions p WHERE p.object_id = o.object_id AND p.index_id IN (0, 1)) AS r,
  HAS_PERMS_BY_NAME(QUOTENAME(s.name) + '.' + QUOTENAME(o.name), 'OBJECT', 'SELECT') AS ok
FROM sys.objects o JOIN sys.schemas s ON s.schema_id = o.schema_id
WHERE o.type IN ('U', 'V') AND o.is_ms_shipped = 0`)
		if err != nil {
			return nil, err
		}
		for _, r := range ts {
			name := text(r[0]) + "." + text(r[1])
			if !truthy(r[4]) {
				b.cat.Denied = append(b.cat.Denied, name)
				continue
			}
			b.add(name, strings.TrimSpace(text(r[2])) == "V", int64(num(r[3])))
		}
		cs, err := rows(ctx, run, `SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, DATA_TYPE FROM INFORMATION_SCHEMA.COLUMNS
ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION`)
		if err != nil {
			return nil, err
		}
		for _, r := range cs {
			b.column(text(r[0])+"."+text(r[1]), text(r[2]), text(r[3]))
		}
		ks, err := rows(ctx, run, sqlServerKeys)
		if err != nil {
			// Fabric SQL endpoints and warehouses have no FOR XML; they
			// have STRING_AGG, as Azure SQL and SQL Server 2017 on do.
			ks, err = rows(ctx, run, sqlServerKeysAgg)
		}
		if err != nil {
			ks = nil
			b.cat.Unread = append(b.cat.Unread, "keys: the primary and foreign keys couldn't be read, so joins are guessed from column names")
		}
		b.keys(ks, false)
		countMissing(ctx, run, d, b)

		ms, err := rows(ctx, run, `SELECT s.name, o.name, o.type, m.definition FROM sys.objects o
JOIN sys.schemas s ON s.schema_id = o.schema_id LEFT JOIN sys.sql_modules m ON m.object_id = o.object_id
WHERE o.type IN ('V', 'P', 'FN', 'IF', 'TF') AND o.is_ms_shipped = 0`)
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "view and routine definitions: VIEW DEFINITION would add the views and procedures your team wrote")
		}
		hidden := 0
		for _, r := range ms {
			def := text(r[3])
			if def == "" {
				hidden++
				continue
			}
			kind := "routine"
			if strings.TrimSpace(text(r[2])) == "V" {
				kind = "view"
			}
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: kind, Name: text(r[0]) + "." + text(r[1]), SQL: def})
		}
		if hidden > 0 {
			b.cat.Unread = append(b.cat.Unread, fmt.Sprintf("%d view or routine definitions are hidden or encrypted; VIEW DEFINITION would add them", hidden))
		}
		hs, err := rows(ctx, run, fmt.Sprintf(`SELECT TOP (%d) qt.query_sql_text, SUM(rs.count_executions) AS runs
FROM sys.query_store_query_text qt
JOIN sys.query_store_query q ON q.query_text_id = qt.query_text_id
JOIN sys.query_store_plan p ON p.query_id = q.query_id
JOIN sys.query_store_runtime_stats rs ON rs.plan_id = p.plan_id
GROUP BY qt.query_sql_text ORDER BY runs DESC`, HistoryCap))
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "Query Store: VIEW DATABASE STATE would add the queries people ran as evidence")
		}
		for _, r := range hs {
			q := tsqlParams.ReplaceAllString(text(r[0]), "")
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "history", SQL: q, Runs: int64(num(r[1]))})
		}
		if len(hs) == 0 {
			// Fabric warehouses and lakehouse SQL endpoints keep 30 days of
			// queries in query insights instead.
			qi, qerr := rows(ctx, run, fmt.Sprintf(`SELECT TOP (%d) last_run_command, number_of_runs
FROM queryinsights.frequently_run_queries WHERE number_of_successful_runs > 0 ORDER BY number_of_runs DESC`, HistoryCap))
			if qerr == nil {
				if err != nil && len(b.cat.Unread) > 0 && strings.HasPrefix(b.cat.Unread[len(b.cat.Unread)-1], "Query Store:") {
					b.cat.Unread = b.cat.Unread[:len(b.cat.Unread)-1]
				}
				for _, r := range qi {
					b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "history", SQL: text(r[0]), Runs: int64(num(r[1]))})
				}
			} else if insightsDenied(qerr) {
				b.cat.Unread = append(b.cat.Unread, "query insights: Contributor on the workspace would add the queries people ran in the last 30 days as evidence")
			}
		}
		return b.done(), nil
	}
}

// BigQuery reads one dataset: INFORMATION_SCHEMA for tables, columns,
// keys, views and routines, __TABLES__ for row counts, and JOBS_BY_USER
// for the sign-in's own query history. Every query goes through the dry
// run and maximum_bytes_billed. dataset is project.dataset; region is the
// dataset's location, like US or EU.
func BigQuery(dataset, region string) Reader {
	return func(ctx context.Context, run Exec) (*discover.Catalog, error) {
		b := newBuilder()
		ds := "`" + strings.ReplaceAll(dataset, "`", "") + "`"
		short := dataset
		if i := strings.LastIndex(short, "."); i >= 0 {
			short = short[i+1:]
		}
		name := func(t string) string { return short + "." + t }
		ts, err := rows(ctx, run, "SELECT table_name, table_type FROM "+strings.TrimSuffix(ds, "`")+".INFORMATION_SCHEMA.TABLES`")
		if err != nil {
			return nil, err
		}
		for _, r := range ts {
			typ := strings.ToUpper(text(r[1]))
			b.add(name(text(r[0])), typ == "VIEW" || typ == "MATERIALIZED VIEW", 0)
		}
		if cnt, err := rows(ctx, run, "SELECT table_id, row_count FROM "+strings.TrimSuffix(ds, "`")+".__TABLES__`"); err == nil {
			for _, r := range cnt {
				if t := b.table(name(text(r[0]))); t != nil {
					t.Rows = int64(num(r[1]))
				}
			}
		} else {
			b.cat.Unread = append(b.cat.Unread, "row counts: reading __TABLES__ would size each table without a query")
		}
		cs, err := rows(ctx, run, "SELECT table_name, column_name, data_type FROM "+strings.TrimSuffix(ds, "`")+
			".INFORMATION_SCHEMA.COLUMNS` ORDER BY table_name, ordinal_position")
		if err != nil {
			return nil, err
		}
		for _, r := range cs {
			b.column(name(text(r[0])), text(r[1]), text(r[2]))
		}
		bigQueryKeys(ctx, run, strings.TrimSuffix(ds, "`"), b, name)

		vs, err := rows(ctx, run, "SELECT table_name, view_definition FROM "+strings.TrimSuffix(ds, "`")+".INFORMATION_SCHEMA.VIEWS`")
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "view definitions: reading INFORMATION_SCHEMA.VIEWS would add the views your team wrote")
		}
		for _, r := range vs {
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "view", Name: name(text(r[0])), SQL: text(r[1])})
		}
		ps, err := rows(ctx, run, "SELECT routine_name, routine_definition FROM "+strings.TrimSuffix(ds, "`")+
			".INFORMATION_SCHEMA.ROUTINES` WHERE routine_body = 'SQL'")
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "routines: reading INFORMATION_SCHEMA.ROUTINES would add the functions your team wrote")
		}
		for _, r := range ps {
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "routine", Name: name(text(r[0])), SQL: text(r[1])})
		}
		if region == "" {
			region = "us"
		}
		hs, err := rows(ctx, run, fmt.Sprintf("SELECT query, COUNT(*) AS runs FROM `region-%s`.INFORMATION_SCHEMA.JOBS_BY_USER "+
			"WHERE creation_time > TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL 30 DAY) AND job_type = 'QUERY' AND statement_type = 'SELECT' "+
			"AND state = 'DONE' AND error_result IS NULL "+
			"AND NOT EXISTS (SELECT 1 FROM UNNEST(labels) l WHERE l.key = 'source' AND l.value = 'countermark') "+
			"GROUP BY query ORDER BY runs DESC LIMIT %d", strings.ToLower(strings.ReplaceAll(region, "`", "")), HistoryCap))
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "JOBS_BY_USER: reading your own recent queries would add evidence")
		}
		for _, r := range hs {
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "history", SQL: text(r[0]), Runs: int64(num(r[1]))})
		}
		return b.done(), nil
	}
}

// bigQueryKeys reads declared (unenforced) primary and foreign keys.
func bigQueryKeys(ctx context.Context, run Exec, ds string, b *builder, name func(string) string) {
	kcu, err := rows(ctx, run, "SELECT k.constraint_name, k.table_name, k.column_name, t.constraint_type, k.ordinal_position, "+
		"k.position_in_unique_constraint FROM "+ds+".INFORMATION_SCHEMA.KEY_COLUMN_USAGE` k JOIN "+ds+
		".INFORMATION_SCHEMA.TABLE_CONSTRAINTS` t ON t.constraint_name = k.constraint_name ORDER BY k.constraint_name, k.ordinal_position")
	if err != nil {
		b.cat.Unread = append(b.cat.Unread, "keys: reading INFORMATION_SCHEMA.KEY_COLUMN_USAGE would add declared keys")
		return
	}
	ccu, err := rows(ctx, run, "SELECT constraint_name, table_name FROM "+ds+".INFORMATION_SCHEMA.CONSTRAINT_COLUMN_USAGE`")
	if err != nil {
		return
	}
	refOf := map[string]string{}
	for _, r := range ccu {
		refOf[text(r[0])] = text(r[1])
	}
	type fk struct {
		table string
		cols  []string
		pos   []int
	}
	fks := map[string]*fk{}
	var order []string
	for _, r := range kcu {
		cn, tn, col, typ := text(r[0]), text(r[1]), text(r[2]), strings.ToUpper(text(r[3]))
		switch typ {
		case "PRIMARY KEY":
			if t := b.table(name(tn)); t != nil {
				t.PK = append(t.PK, col)
			}
		case "FOREIGN KEY":
			f := fks[cn]
			if f == nil {
				f = &fk{table: tn}
				fks[cn] = f
				order = append(order, cn)
			}
			f.cols = append(f.cols, col)
			f.pos = append(f.pos, int(num(r[5])))
		}
	}
	for _, cn := range order {
		f := fks[cn]
		t, ref := b.table(name(f.table)), b.table(name(refOf[cn]))
		if t == nil || ref == nil || len(ref.PK) == 0 {
			continue
		}
		var rc []string
		for _, p := range f.pos {
			if p < 1 || p > len(ref.PK) {
				rc = nil
				break
			}
			rc = append(rc, ref.PK[p-1])
		}
		if len(rc) == len(f.cols) {
			t.FKs = append(t.FKs, discover.FK{Cols: f.cols, Ref: ref.Name, RefCols: rc})
		}
	}
}

// File is one table of a files source, with the columns DuckDB described.
type File struct {
	Name    string
	Columns [][2]string // name, type
}

// Files reads a files source: the tables listed in countermark.yaml, with
// their columns and capped row counts. Files have no keys, views or
// history, so every proposal from them is grade C.
func Files(d Dialect, files []File) Reader {
	return func(ctx context.Context, run Exec) (*discover.Catalog, error) {
		b := newBuilder()
		for _, f := range files {
			b.add(f.Name, false, 0)
			for _, c := range f.Columns {
				b.column(f.Name, c[0], c[1])
			}
		}
		countMissing(ctx, run, d, b)
		b.cat.Unread = append(b.cat.Unread, "files have no views, keys or query history, so every proposal is from the schema only")
		return b.done(), nil
	}
}

func truthy(v model.Value) bool {
	if v.Num != nil {
		return *v.Num != 0
	}
	switch strings.ToLower(v.Text) {
	case "true", "t", "1", "yes":
		return true
	}
	return false
}

// sqlServerKeys reads primary and foreign keys, one row per key, with its
// columns joined by commas.
const sqlServerKeys = `SELECT 'p', s.name, t.name,
  STUFF((SELECT ',' + c.name FROM sys.index_columns ic JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
    WHERE ic.object_id = i.object_id AND ic.index_id = i.index_id ORDER BY ic.key_ordinal FOR XML PATH('')), 1, 1, ''),
  '', '', ''
FROM sys.indexes i JOIN sys.objects t ON t.object_id = i.object_id JOIN sys.schemas s ON s.schema_id = t.schema_id
WHERE i.is_primary_key = 1 AND t.is_ms_shipped = 0
UNION ALL
SELECT 'f', s.name, t.name,
  STUFF((SELECT ',' + c.name FROM sys.foreign_key_columns k JOIN sys.columns c ON c.object_id = k.parent_object_id AND c.column_id = k.parent_column_id
    WHERE k.constraint_object_id = fk.object_id ORDER BY k.constraint_column_id FOR XML PATH('')), 1, 1, ''),
  rs.name, rt.name,
  STUFF((SELECT ',' + c.name FROM sys.foreign_key_columns k JOIN sys.columns c ON c.object_id = k.referenced_object_id AND c.column_id = k.referenced_column_id
    WHERE k.constraint_object_id = fk.object_id ORDER BY k.constraint_column_id FOR XML PATH('')), 1, 1, '')
FROM sys.foreign_keys fk JOIN sys.objects t ON t.object_id = fk.parent_object_id JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.objects rt ON rt.object_id = fk.referenced_object_id JOIN sys.schemas rs ON rs.schema_id = rt.schema_id`

// sqlServerKeysAgg is sqlServerKeys with STRING_AGG in place of FOR XML,
// for Fabric SQL endpoints and warehouses.
const sqlServerKeysAgg = `SELECT 'p', s.name, t.name,
  (SELECT STRING_AGG(c.name, ',') WITHIN GROUP (ORDER BY ic.key_ordinal) FROM sys.index_columns ic JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
    WHERE ic.object_id = i.object_id AND ic.index_id = i.index_id),
  '', '', ''
FROM sys.indexes i JOIN sys.objects t ON t.object_id = i.object_id JOIN sys.schemas s ON s.schema_id = t.schema_id
WHERE i.is_primary_key = 1 AND t.is_ms_shipped = 0
UNION ALL
SELECT 'f', s.name, t.name,
  (SELECT STRING_AGG(c.name, ',') WITHIN GROUP (ORDER BY k.constraint_column_id) FROM sys.foreign_key_columns k JOIN sys.columns c ON c.object_id = k.parent_object_id AND c.column_id = k.parent_column_id
    WHERE k.constraint_object_id = fk.object_id),
  rs.name, rt.name,
  (SELECT STRING_AGG(c.name, ',') WITHIN GROUP (ORDER BY k.constraint_column_id) FROM sys.foreign_key_columns k JOIN sys.columns c ON c.object_id = k.referenced_object_id AND c.column_id = k.referenced_column_id
    WHERE k.constraint_object_id = fk.object_id)
FROM sys.foreign_keys fk JOIN sys.objects t ON t.object_id = fk.parent_object_id JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.objects rt ON rt.object_id = fk.referenced_object_id JOIN sys.schemas rs ON rs.schema_id = rt.schema_id`

// insightsDenied reports whether query insights exists but the sign-in may
// not read it. On a database that has none, there's nothing to say.
func insightsDenied(err error) bool {
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "invalid object name") || strings.Contains(low, "invalid schema") {
		return false
	}
	return strings.Contains(low, "permission") || strings.Contains(low, "denied")
}
