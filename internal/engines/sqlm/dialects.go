// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlm

import (
	"strings"
	"time"
)

func quoteParts(name string, q func(string) string, trim string) string {
	parts := strings.Split(name, ".")
	for i, p := range parts {
		parts[i] = q(strings.Trim(p, trim))
	}
	return strings.Join(parts, ".")
}

func tsqlIdent(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" }

func ansiIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func plainLit(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }

// TSQL is SQL Server and Azure SQL.
var TSQL = Dialect{
	Name:     "tsql",
	Ident:    tsqlIdent,
	Table:    func(n string) string { return quoteParts(n, tsqlIdent, "[]") },
	Lit:      func(v string) string { return "N" + plainLit(v) },
	Date:     func(t time.Time) string { return "'" + t.Format("2006-01-02") + "'" },
	Float:    "float",
	TopFirst: true,
	Count:    "COUNT_BIG(*)",
}

// Postgres is PostgreSQL.
var Postgres = Dialect{
	Name:      "postgres",
	Ident:     ansiIdent,
	Table:     func(n string) string { return quoteParts(n, ansiIdent, `"`) },
	Lit:       plainLit,
	Date:      func(t time.Time) string { return "DATE '" + t.Format("2006-01-02") + "'" },
	Float:     "DOUBLE PRECISION",
	NullsLast: " NULLS LAST",
	Count:     "COUNT(*)",
	Text:      func(c string) string { return "CAST(" + c + " AS TEXT)" },
}

// DuckDB is DuckDB, for files.
var DuckDB = Dialect{
	Name:      "duckdb",
	Ident:     ansiIdent,
	Table:     func(n string) string { return quoteParts(n, ansiIdent, `"`) },
	Lit:       plainLit,
	Date:      func(t time.Time) string { return "DATE '" + t.Format("2006-01-02") + "'" },
	Float:     "DOUBLE",
	NullsLast: " NULLS LAST",
	Count:     "COUNT(*)",
	Text:      func(c string) string { return "CAST(" + c + " AS VARCHAR)" },
}

func bqIdent(s string) string { return "`" + strings.ReplaceAll(s, "`", "") + "`" }

// BigQuery is Google BigQuery standard SQL. A table is written whole in one
// pair of backticks: `project.dataset.table`.
var BigQuery = Dialect{
	Name:  "bigquery",
	Ident: bqIdent,
	Table: func(n string) string { return bqIdent(n) },
	Lit: func(v string) string {
		return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`, "\n", `\n`).Replace(v) + "'"
	},
	// A string, so it compares with DATE, DATETIME and TIMESTAMP columns.
	Date:      func(t time.Time) string { return "'" + t.Format("2006-01-02") + "'" },
	Float:     "FLOAT64",
	NullsLast: " NULLS LAST",
	Count:     "COUNT(*)",
	Text:      func(c string) string { return "CAST(" + c + " AS STRING)" },
}
