// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"github.com/countermark-dev/countermark/internal/engines/tsql"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// The SQL analytics endpoint of a lakehouse, and a warehouse, speak TDS on
// port 1433 with Entra tokens only (Fabric docs, "Connectivity to data
// warehousing": SQL authentication isn't supported). The server tells the
// client which resource to get a token for during login; the driver passes it
// to the token callback, which asks for "<resource>/.default". The database
// is the lakehouse or warehouse name: without it the login lands in master.

// Runner runs one T-SQL query and returns its rows.
type Runner interface {
	Query(ctx context.Context, text string) (*model.ResultTable, error)
	Close() error
}

// OpenSQL connects to a Fabric SQL endpoint with Entra tokens.
func OpenSQL(host, database string, tokens entra.Tokens) (Runner, error) {
	dsn := fmt.Sprintf("sqlserver://%s:1433?database=%s&encrypt=true&app+name=countermark",
		host, urlEscape(database))
	cfg, err := msdsn.Parse(dsn)
	if err != nil {
		return nil, err
	}
	conn, err := mssql.NewActiveDirectoryTokenConnector(cfg, mssql.FedAuthADALWorkflowPassword,
		func(ctx context.Context, spn, _ string) (string, error) {
			scope := spn
			if !strings.HasSuffix(scope, "/.default") {
				scope += "/.default"
			}
			return tokens.Token(ctx, scope)
		})
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(conn)
	db.SetMaxOpenConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	return &dbRunner{db: db}, nil
}

func urlEscape(s string) string {
	return strings.NewReplacer("%", "%25", " ", "%20", "&", "%26", "?", "%3F", "#", "%23", "+", "%2B").Replace(s)
}

type dbRunner struct{ db *sql.DB }

func (r *dbRunner) Close() error { return r.db.Close() }

func (r *dbRunner) Query(ctx context.Context, text string) (*model.ResultTable, error) {
	if err := readonly.Check(text); err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, text)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	t := &model.ResultTable{Columns: cols}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make([]model.Value, len(cols))
		for i, v := range vals {
			row[i] = sqlValue(v)
		}
		t.Rows = append(t.Rows, row)
		if len(t.Rows) > 100000 {
			return nil, fmt.Errorf("the query returned more than 100,000 rows")
		}
	}
	return t, rows.Err()
}

func sqlValue(v any) model.Value {
	f := func(x float64) model.Value { return model.Value{Num: &x} }
	switch x := v.(type) {
	case nil:
		return model.Value{}
	case int64:
		return f(float64(x))
	case int32:
		return f(float64(x))
	case int16:
		return f(float64(x))
	case uint8:
		return f(float64(x))
	case float64:
		return f(x)
	case float32:
		return f(float64(x))
	case bool:
		if x {
			return model.Value{Text: "true"}
		}
		return model.Value{Text: "false"}
	case time.Time:
		return model.Value{Text: x.Format("2006-01-02T15:04:05")}
	case []byte:
		// decimal and money come back as text bytes
		var n float64
		if _, err := fmt.Sscan(string(x), &n); err == nil {
			return f(n)
		}
		return model.Value{Text: string(x)}
	case string:
		return model.Value{Text: x}
	}
	return model.Value{Text: fmt.Sprint(v)}
}

// SQLEngine runs T-SQL on one lakehouse or warehouse.
type SQLEngine struct {
	Name   string
	Runner Runner

	ws   string
	item Item

	once    sync.Once
	numeric map[string]bool
	tables  []model.Table
	err     error
}

// Dialect is "tsql".
func (e *SQLEngine) Dialect() string { return "tsql" }

// Compile writes a table query as T-SQL.
func (e *SQLEngine) Compile(q model.Query) (string, error) {
	return tsql.Compile(q, tsql.Options{Numeric: e.numeric})
}

// Execute runs one query.
func (e *SQLEngine) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	return e.Runner.Query(ctx, text)
}

// SampleValues lists up to n values of a column.
func (e *SQLEngine) SampleValues(ctx context.Context, d model.Dimension, n int) ([]string, error) {
	c := tsql.Ident(d.Column)
	t, err := e.Runner.Query(ctx, fmt.Sprintf("SELECT DISTINCT TOP (%d) %s FROM %s WHERE %s IS NOT NULL ORDER BY %s", n, c, tsql.Table(d.Table), c, c))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range t.Rows {
		if len(r) > 0 && r[0].Text != "" {
			out = append(out, r[0].Text)
		} else if len(r) > 0 && r[0].Num != nil {
			out = append(out, model.FormatPlain(*r[0].Num))
		}
	}
	return out, nil
}

var numericTypes = map[string]bool{"int": true, "bigint": true, "smallint": true, "tinyint": true, "decimal": true,
	"numeric": true, "float": true, "real": true, "money": true, "smallmoney": true}

// Tables lists the user tables and their columns.
func (e *SQLEngine) Tables(ctx context.Context) ([]model.Table, error) {
	e.once.Do(func() {
		t, err := e.Runner.Query(ctx, `SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE
FROM INFORMATION_SCHEMA.COLUMNS c
JOIN INFORMATION_SCHEMA.TABLES t ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME
WHERE t.TABLE_TYPE = 'BASE TABLE' AND c.TABLE_SCHEMA NOT IN ('sys', 'INFORMATION_SCHEMA', 'queryinsights')
ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION`)
		if err != nil {
			e.err = err
			return
		}
		e.numeric = map[string]bool{}
		idx := map[string]int{}
		for _, r := range t.Rows {
			if len(r) < 4 {
				continue
			}
			schema, table, col, typ := r[0].Text, r[1].Text, r[2].Text, strings.ToLower(r[3].Text)
			name := table
			if !strings.EqualFold(schema, "dbo") {
				name = schema + "." + table
			}
			i, ok := idx[name]
			if !ok {
				i = len(e.tables)
				idx[name] = i
				e.tables = append(e.tables, model.Table{Name: name})
			}
			num := numericTypes[typ] && !looksLikeKey(col)
			if numericTypes[typ] {
				e.numeric[name+"["+col+"]"] = true
			}
			e.tables[i].Columns = append(e.tables[i].Columns, model.Column{Name: col, Numeric: num, Key: looksLikeKey(col)})
		}
	})
	return e.tables, e.err
}
