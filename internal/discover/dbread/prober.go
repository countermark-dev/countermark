// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package dbread reads what discovery needs from a real database: the
// catalog (tables, columns, keys, views, routines and, where the sign-in can
// already read it, query history) and the answers to the prober's
// questions. Every query is one SELECT sent through the source's read-only
// guard; none reads a whole table back.
package dbread

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

// Exec runs one query through the source's read-only guard.
type Exec func(ctx context.Context, sql string) (*model.ResultTable, error)

// Dialect is how one database writes the prober's queries.
type Dialect struct {
	Name     string              // "tsql", "postgres", "bigquery", "duckdb"
	Table    func(string) string // a table name, quoted, or the file it reads
	Ident    func(string) string // one column name, quoted
	TopFirst bool                // SELECT TOP (n) instead of LIMIT n
	Text     string              // the type for CAST(x AS ...) to text
	Count    string              // COUNT(*) or COUNT_BIG(*)
	// Part writes the month or day of a date column.
	Part func(part, col string) string
}

// Prober answers discovery's questions with one aggregate query each.
type Prober struct {
	D   Dialect
	Run Exec
	// Queries counts what was sent, for the summary.
	Queries int
}

var _ discover.Prober = (*Prober)(nil)

func (p *Prober) limit(sel string, n int) string {
	if p.D.TopFirst {
		// T-SQL wants SELECT DISTINCT TOP (n), never SELECT TOP (n) DISTINCT.
		head := "SELECT "
		if strings.HasPrefix(sel, "SELECT DISTINCT ") {
			head = "SELECT DISTINCT "
		}
		return head + fmt.Sprintf("TOP (%d) ", n) + strings.TrimPrefix(sel, head)
	}
	return fmt.Sprintf("%s LIMIT %d", sel, n)
}

func (p *Prober) one(ctx context.Context, sql string) ([]model.Value, error) {
	p.Queries++
	t, err := p.Run(ctx, sql)
	if err != nil {
		return nil, err
	}
	if len(t.Rows) != 1 {
		return nil, fmt.Errorf("expected one row, got %d", len(t.Rows))
	}
	return t.Rows[0], nil
}

func num(v model.Value) float64 {
	if v.Num == nil {
		return 0
	}
	return *v.Num
}

func (p *Prober) cols(cols []string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = p.D.Ident(c)
	}
	return out
}

// NonNull counts each column's values in one pass, keyed by lower-case name.
func (p *Prober) NonNull(ctx context.Context, t *discover.Table, cols []string) (map[string]float64, error) {
	if len(cols) == 0 {
		return map[string]float64{}, nil
	}
	parts := []string{p.D.Count + " AS countermark_n"}
	for i, c := range cols {
		parts = append(parts, fmt.Sprintf("COUNT(%s) AS countermark_c%d", p.D.Ident(c), i))
	}
	row, err := p.one(ctx, "SELECT "+strings.Join(parts, ", ")+" FROM "+p.D.Table(t.Name))
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	n := num(row[0])
	for i, c := range cols {
		if n > 0 {
			out[strings.ToLower(c)] = num(row[i+1]) / n
		}
	}
	return out, nil
}

func (p *Prober) distinct(ctx context.Context, t *discover.Table, expr, col string, limit int) (int64, error) {
	inner := p.limit("SELECT DISTINCT "+expr+" AS countermark_d FROM "+p.D.Table(t.Name)+" WHERE "+p.D.Ident(col)+" IS NOT NULL", limit+1)
	row, err := p.one(ctx, "SELECT "+p.D.Count+" AS countermark_n FROM ("+inner+") x")
	if err != nil {
		return 0, err
	}
	return int64(num(row[0])), nil
}

// Distinct stops counting at limit+1.
func (p *Prober) Distinct(ctx context.Context, t *discover.Table, col string, limit int) (int64, error) {
	return p.distinct(ctx, t, p.D.Ident(col), col, limit)
}

// DistinctFolded counts after lower-casing and trimming.
func (p *Prober) DistinctFolded(ctx context.Context, t *discover.Table, col string, limit int) (int64, error) {
	return p.distinct(ctx, t, "LOWER(TRIM(CAST("+p.D.Ident(col)+" AS "+p.D.Text+")))", col, limit)
}

// Unique looks for one repeated key; finding none means unique.
func (p *Prober) Unique(ctx context.Context, t *discover.Table, cols []string, filter string) (bool, error) {
	if len(cols) == 0 {
		return false, errors.New("no columns")
	}
	c := strings.Join(p.cols(cols), ", ")
	where := ""
	if filter != "" {
		where = " WHERE " + filter
	}
	inner := p.limit("SELECT "+c+" FROM "+p.D.Table(t.Name)+where+" GROUP BY "+c+" HAVING "+p.D.Count+" > 1", 1)
	row, err := p.one(ctx, "SELECT "+p.D.Count+" AS countermark_n FROM ("+inner+") x")
	if err != nil {
		return false, err
	}
	return num(row[0]) == 0, nil
}

// Included looks for one child value missing from the parent.
func (p *Prober) Included(ctx context.Context, child *discover.Table, cols []string, parent *discover.Table, pcols []string) (bool, error) {
	if len(cols) == 0 || len(cols) != len(pcols) {
		return false, errors.New("the key columns don't pair up")
	}
	var notNull, match []string
	for i := range cols {
		notNull = append(notNull, "c."+p.D.Ident(cols[i])+" IS NOT NULL")
		match = append(match, "p."+p.D.Ident(pcols[i])+" = c."+p.D.Ident(cols[i]))
	}
	inner := p.limit("SELECT 1 AS countermark_m FROM "+p.D.Table(child.Name)+" c WHERE "+strings.Join(notNull, " AND ")+
		" AND NOT EXISTS (SELECT 1 FROM "+p.D.Table(parent.Name)+" p WHERE "+strings.Join(match, " AND ")+")", 1)
	row, err := p.one(ctx, "SELECT "+p.D.Count+" AS countermark_n FROM ("+inner+") x")
	if err != nil {
		return false, err
	}
	return num(row[0]) == 0, nil
}

// FirstPeriod reads the months and days where col is 1.
func (p *Prober) FirstPeriod(ctx context.Context, t *discover.Table, date, col string) (int, int, int, int, error) {
	m, d := p.D.Part("month", p.D.Ident(date)), p.D.Part("day", p.D.Ident(date))
	row, err := p.one(ctx, fmt.Sprintf("SELECT MIN(%s) AS countermark_a, MAX(%s) AS countermark_b, MIN(%s) AS countermark_c, MAX(%s) AS countermark_d FROM %s WHERE %s = 1",
		m, m, d, d, p.D.Table(t.Name), p.D.Ident(col)))
	if err != nil {
		return 0, 0, 0, 0, err
	}
	return int(num(row[0])), int(num(row[1])), int(num(row[2])), int(num(row[3])), nil
}

func (p *Prober) cal() retailcal.Dialect {
	return retailcal.Dialect{Ident: p.D.Ident, Table: p.D.Table, Count: p.D.Count, TopFirst: p.D.TopFirst}
}

// CalendarRows reads a calendar's shape in one grouped SELECT.
func (p *Prober) CalendarRows(ctx context.Context, t *discover.Table, s retailcal.Spec) ([]retailcal.Row, error) {
	s.Table = t.Name
	p.Queries++
	res, err := p.Run(ctx, retailcal.Query(p.cal(), s))
	if err != nil {
		return nil, err
	}
	return retailcal.ParseRows(s, res)
}

// Missing counts the days with no calendar row in one SELECT, and lists
// the first n in another when there are some.
func (p *Prober) Missing(ctx context.Context, t *discover.Table, date string, s retailcal.Spec, n int) (int64, []time.Time, error) {
	row, err := p.one(ctx, retailcal.MissingCount(p.cal(), t.Name, date, s))
	if err != nil {
		return 0, nil, err
	}
	count := int64(num(row[0]))
	if count == 0 {
		return 0, nil, nil
	}
	p.Queries++
	res, err := p.Run(ctx, retailcal.MissingList(p.cal(), t.Name, date, s, n))
	if err != nil {
		return 0, nil, err
	}
	first, err := retailcal.ParseList(res)
	return count, first, err
}

// KindOf sorts a database type into the kinds discovery cares about, and
// says whether a time carries its time zone.
func KindOf(typ string) (discover.Kind, bool) {
	t := strings.ToLower(strings.TrimSpace(typ))
	if i := strings.IndexAny(t, "(<"); i > 0 {
		t = strings.TrimSpace(t[:i])
	}
	switch t {
	case "int", "integer", "bigint", "smallint", "tinyint", "int2", "int4", "int8", "int64", "hugeint", "ubigint", "uinteger",
		"usmallint", "utinyint", "decimal", "numeric", "bignumeric", "float", "float4", "float8", "float64", "real", "double",
		"double precision", "money", "smallmoney":
		return discover.KindNumber, false
	case "date", "datetime", "datetime2", "smalldatetime", "timestamp", "timestamp without time zone", "timestamp_ns",
		"timestamp_ms", "timestamp_s":
		return discover.KindDate, false
	case "timestamptz", "timestamp with time zone", "datetimeoffset":
		return discover.KindDate, true
	case "bit", "bool", "boolean":
		return discover.KindBool, false
	case "char", "varchar", "nchar", "nvarchar", "text", "ntext", "string", "character", "character varying", "citext",
		"bpchar", "name":
		return discover.KindText, false
	}
	return discover.KindOther, false
}

// column makes a catalog column from a name and a database type.
func column(name, typ string) discover.Column {
	k, z := KindOf(typ)
	return discover.Column{Name: name, Type: typ, Kind: k, Zoned: z}
}

// text reads a cell as text, numbers included.
func text(v model.Value) string {
	if v.Text != "" || v.Num == nil {
		return v.Text
	}
	return model.FormatPlain(*v.Num)
}

// Of makes the prober's dialect from the engine's, so discovery quotes
// names and tables exactly as the measures it writes will be compiled.
func Of(d sqlm.Dialect) Dialect {
	out := Dialect{Name: d.Name, Table: d.Table, Ident: d.Ident, TopFirst: d.TopFirst, Count: d.Count}
	switch d.Name {
	case "tsql":
		out.Text = "nvarchar(4000)"
		out.Part = func(part, col string) string { return strings.ToUpper(part) + "(" + col + ")" }
	case "bigquery":
		out.Text = "STRING"
		out.Part = func(part, col string) string { return "EXTRACT(" + strings.ToUpper(part) + " FROM " + col + ")" }
	case "duckdb":
		out.Text = "VARCHAR"
		out.Part = func(part, col string) string { return "EXTRACT(" + strings.ToUpper(part) + " FROM " + col + ")" }
	default:
		out.Text = "text"
		out.Part = func(part, col string) string { return "EXTRACT(" + strings.ToUpper(part) + " FROM " + col + ")" }
	}
	if out.Count == "" {
		out.Count = "COUNT(*)"
	}
	return out
}
