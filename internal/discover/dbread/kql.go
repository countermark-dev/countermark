// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package dbread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/engines/kql"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// AppName is the application name Countermark sends with every KQL
// request (kusto.AppName); queries under it in history are its own.
const AppName = "countermark"

// Metadata is what discovery reads of a Log Analytics workspace. dbread
// can't reach the network, so the caller fetches it.
type Metadata struct {
	Tables    []MetaTable
	Functions []MetaFunction
}

// MetaTable is one table of a workspace.
type MetaTable struct {
	Name    string
	Columns []MetaColumn
}

// MetaColumn is one column, with its KQL type.
type MetaColumn struct{ Name, Type string }

// MetaFunction is one saved function: its body, and its parameters if any.
type MetaFunction struct{ Name, Body, Parameters string }

// Show sends one .show command that readonly.CheckKQLShow allows.
type Show func(ctx context.Context, cmd string) (*model.ResultTable, error)

// KQLDialect is the dialect KQL discovery quotes names with.
var KQLDialect = Dialect{Name: "kql", Table: kql.Table, Ident: kql.Ident}

// KQLKind sorts a KQL type, as a schema or Log Analytics names it, into the
// kinds discovery cares about.
func KQLKind(typ string) discover.Kind {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(typ), "System.")) {
	case "int", "long", "real", "double", "decimal", "int32", "int64", "sbyte", "single", "sqldecimal":
		return discover.KindNumber
	case "datetime", "date":
		return discover.KindDate
	case "bool", "boolean":
		return discover.KindBool
	case "string":
		return discover.KindText
	}
	return discover.KindOther
}

func kqlColumn(name, typ string) discover.Column {
	return discover.Column{Name: name, Type: typ, Kind: KQLKind(typ)}
}

// kqlSchema is the part of .show database schema as json discovery reads.
type kqlSchema struct {
	Databases map[string]struct {
		Tables            map[string]kqlSchemaTable `json:"Tables"`
		MaterializedViews map[string]kqlSchemaTable `json:"MaterializedViews"`
	} `json:"Databases"`
}

type kqlSchemaTable struct {
	Name           string `json:"Name"`
	OrderedColumns []struct {
		Name    string `json:"Name"`
		Type    string `json:"Type"`
		CslType string `json:"CslType"`
	} `json:"OrderedColumns"`
}

func cell(t *model.ResultTable, row []model.Value, col string) string {
	for i, c := range t.Columns {
		if strings.EqualFold(c, col) && i < len(row) {
			return text(row[i])
		}
	}
	return ""
}

// Kusto reads one Kusto database: .show database schema as json for tables,
// materialized views and columns, a count of each table's rows, .show
// functions and .show materialized-views for definitions, and .show
// queries, which shows the sign-in its own recent queries unless it is a
// database admin. Kusto declares no keys: discovery finds them by name and
// checks every value. Nothing else is sent.
func Kusto(database string, show Show) Reader {
	return func(ctx context.Context, run Exec) (*discover.Catalog, error) {
		b := newBuilder()
		cmd, err := readonly.KQLSchemaCommand(database)
		if err != nil {
			return nil, err
		}
		st, err := show(ctx, cmd)
		if err != nil {
			return nil, err
		}
		ts, err := KustoSchema(st)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			b.add(t.Name, t.View, 0)
			b.table(t.Name).Columns = t.Columns
		}
		for i := range b.cat.Tables {
			t := &b.cat.Tables[i]
			r, err := run(ctx, kql.Table(t.Name)+" | count | project countermark_n = Count")
			if err != nil || len(r.Rows) != 1 || len(r.Rows[0]) != 1 {
				b.cat.Denied = append(b.cat.Denied, t.Name)
				t.Columns = nil
				continue
			}
			t.Rows = int64(num(r.Rows[0][0]))
		}

		fs, err := show(ctx, ".show functions")
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "stored functions: reading .show functions would add the functions your team wrote")
		} else {
			withParams := 0
			for _, r := range fs.Rows {
				if p := strings.TrimSpace(cell(fs, r, "Parameters")); p != "" && p != "()" {
					withParams++
					continue
				}
				b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "routine", Lang: "kql", Name: cell(fs, r, "Name"), SQL: kqlBody(cell(fs, r, "Body"))})
			}
			if withParams > 0 {
				b.cat.Unread = append(b.cat.Unread, fmt.Sprintf("%d stored functions take parameters, so what they return depends on the caller; they're not read", withParams))
			}
		}
		mv, err := show(ctx, ".show materialized-views")
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, "materialized views: reading .show materialized-views would add the views your team wrote")
		} else {
			for _, r := range mv.Rows {
				b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "view", Lang: "kql", Name: cell(mv, r, "Name"),
					SQL: mvQuery(cell(mv, r, "SourceTable"), cell(mv, r, "Query"))})
			}
		}
		hs, err := show(ctx, ".show queries")
		if err != nil {
			b.cat.Unread = append(b.cat.Unread, ".show queries: the queries people ran would add evidence; every user sees their own, and a database admin sees everyone's")
		} else {
			b.cat.Defs = append(b.cat.Defs, kqlHistory(hs, database)...)
		}
		return b.done(), nil
	}
}

// mvQuery is a materialized view's query, which names its source table,
// as in T | summarize count() by bin(Timestamp, 1d). A query that starts
// at the pipe gets its source put back in front.
func mvQuery(source, q string) string {
	q = kqlBody(q)
	if strings.HasPrefix(q, "|") {
		return source + " " + q
	}
	return q
}

// KustoSchema reads the answer to .show database schema as json: the
// tables and materialized views, with their columns in order.
func KustoSchema(st *model.ResultTable) ([]discover.Table, error) {
	if len(st.Rows) != 1 || len(st.Rows[0]) == 0 {
		return nil, errors.New("the database schema came back empty")
	}
	var sch kqlSchema
	if err := json.Unmarshal([]byte(text(st.Rows[0][0])), &sch); err != nil {
		return nil, fmt.Errorf("the database schema can't be read: %w", err)
	}
	var out []discover.Table
	add := func(ts map[string]kqlSchemaTable, view bool) {
		names := make([]string, 0, len(ts))
		for n := range ts {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			t := ts[n]
			tb := discover.Table{Name: t.Name, View: view}
			if tb.Name == "" {
				tb.Name = n
			}
			for _, c := range t.OrderedColumns {
				typ := c.CslType
				if typ == "" {
					typ = c.Type
				}
				tb.Columns = append(tb.Columns, kqlColumn(c.Name, typ))
			}
			out = append(out, tb)
		}
	}
	for _, db := range sch.Databases {
		add(db.Tables, false)
		add(db.MaterializedViews, true)
	}
	return out, nil
}

// kqlBody takes the braces off a stored function's body.
func kqlBody(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// kqlHistory turns .show queries rows into history: completed queries on
// this database, each text once with how often it ran, most-run first.
// Countermark's own queries are left out.
func kqlHistory(t *model.ResultTable, database string) []discover.Def {
	runs := map[string]int64{}
	for _, r := range t.Rows {
		if db := cell(t, r, "Database"); db != "" && !strings.EqualFold(db, database) {
			continue
		}
		if s := cell(t, r, "State"); s != "" && !strings.EqualFold(s, "Completed") {
			continue
		}
		if strings.EqualFold(cell(t, r, "Application"), AppName) {
			continue
		}
		q := strings.TrimSpace(cell(t, r, "Text"))
		if q == "" || strings.HasPrefix(q, ".") {
			continue
		}
		runs[q]++
	}
	out := make([]discover.Def, 0, len(runs))
	for q, n := range runs {
		out = append(out, discover.Def{Kind: "history", Lang: "kql", SQL: q, Runs: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Runs != out[j].Runs {
			return out[i].Runs > out[j].Runs
		}
		return out[i].SQL < out[j].SQL
	})
	if len(out) > HistoryCap {
		out = out[:HistoryCap]
	}
	return out
}

// KQLHistoryPatterns reads .show queries rows into patterns, for a reader
// of history that doesn't need a whole catalog. Queries outside what
// Countermark reads with certainty are counted, not guessed at.
func KQLHistoryPatterns(t *model.ResultTable, database string) (patterns []discover.Pattern, skipped int) {
	for _, d := range kqlHistory(t, database) {
		ps, err := discover.KQLPatterns(d.SQL, d.Runs, kql.Ident)
		if err != nil {
			skipped++
			continue
		}
		patterns = append(patterns, ps...)
	}
	return patterns, skipped
}

// laCountAll is the most tables a workspace may have for every one to be
// counted; past it, only the tables saved functions name are.
const laCountAll = 50

// laSystemColumn reports whether Log Analytics adds the column to every
// table itself: TenantId, Type, and the columns whose names start with an
// underscore, like _BilledSize, _IsBillable, _ResourceId and
// _SubscriptionId. They describe the record, not the business, so
// discovery neither proposes measures on them nor groups by them.
func laSystemColumn(name string) bool {
	return strings.HasPrefix(name, "_") || name == "TenantId" || name == "Type"
}

// LogAnalytics reads one Log Analytics workspace from its metadata: tables,
// columns and saved functions, and counts the rows of the tables discovery
// may propose on: every table in a small workspace, or in a large one the
// tables saved functions name and every custom table (_CL). A table that
// isn't counted says why, so it isn't taken for an empty one. A workspace
// keeps no query history Countermark can read.
func LogAnalytics(meta func(ctx context.Context) (*Metadata, error)) Reader {
	return func(ctx context.Context, run Exec) (*discover.Catalog, error) {
		m, err := meta(ctx)
		if err != nil {
			return nil, err
		}
		b := newBuilder()
		for _, t := range m.Tables {
			b.add(t.Name, false, 0)
			tb := b.table(t.Name)
			for _, c := range t.Columns {
				if laSystemColumn(c.Name) {
					continue
				}
				tb.Columns = append(tb.Columns, kqlColumn(c.Name, c.Type))
			}
		}
		withParams := 0
		for _, f := range m.Functions {
			if p := strings.TrimSpace(f.Parameters); p != "" && p != "()" {
				withParams++
				continue
			}
			b.cat.Defs = append(b.cat.Defs, discover.Def{Kind: "routine", Lang: "kql", Name: f.Name, SQL: kqlBody(f.Body)})
		}
		if withParams > 0 {
			b.cat.Unread = append(b.cat.Unread, fmt.Sprintf("%d saved functions take parameters, so what they return depends on the caller; they're not read", withParams))
		}
		skipped := 0
		for i := range b.cat.Tables {
			t := &b.cat.Tables[i]
			if len(b.cat.Tables) > laCountAll && !namedIn(t.Name, b.cat.Defs) && !laCustomTable(t.Name) {
				skipped++
				t.Uncounted = fmt.Sprintf("the workspace has more than %d tables, and no saved function names it. To use it, name it in a measure, or add the source tables: %s", laCountAll, t.Name)
				continue
			}
			r, err := run(ctx, kql.Table(t.Name)+" | count | project countermark_n = Count")
			if err != nil || len(r.Rows) != 1 || len(r.Rows[0]) != 1 {
				b.cat.Denied = append(b.cat.Denied, t.Name)
				t.Columns = nil
				continue
			}
			t.Rows = int64(num(r.Rows[0][0]))
		}
		if skipped > 0 {
			b.cat.Unread = append(b.cat.Unread, fmt.Sprintf("row counts: %d tables that no saved function names weren't counted, so nothing is proposed on them; name one in a measure to use it. Custom tables (_CL) are always counted", skipped))
		}
		b.cat.Unread = append(b.cat.Unread, "query history: Log Analytics keeps no history Countermark can read, so proposals come from tables and saved functions only")
		return b.done(), nil
	}
}

// laCustomTable reports whether a Log Analytics table is a custom one, which
// ends in _CL. A workspace has few, and they're the likely data.
func laCustomTable(name string) bool { return strings.HasSuffix(strings.ToUpper(name), "_CL") }

// namedIn reports whether a definition names the table, as a whole word.
func namedIn(table string, defs []discover.Def) bool {
	for _, d := range defs {
		for _, w := range strings.FieldsFunc(d.SQL, func(r rune) bool {
			return !(r == '_' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z')
		}) {
			if strings.EqualFold(w, table) {
				return true
			}
		}
	}
	return false
}
