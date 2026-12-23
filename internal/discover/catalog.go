// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package discover proposes measures from what a database already says
// about itself: its tables, keys and columns, the views and routines people
// wrote, and the queries people ran. No language model is involved. Every
// proposal is computed from the database, carries its evidence, and is
// declined with a reason when the evidence isn't enough.
package discover

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/retailcal"
)

// Kind is what a column holds, as far as discovery cares.
type Kind string

const (
	KindNumber Kind = "number"
	KindText   Kind = "text"
	KindDate   Kind = "date" // a date, or a time with a date
	KindBool   Kind = "bool"
	KindOther  Kind = "other"
)

// Column is one column of a table or view.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"` // as the database names it
	Kind Kind   `json:"kind"`
	// Zoned is set for times with a time zone, compared in the session's
	// time zone.
	Zoned bool `json:"zoned,omitempty"`
}

// FK is a foreign key from a table to another.
type FK struct {
	Cols    []string `json:"cols" yaml:"cols"`
	Ref     string   `json:"ref" yaml:"ref"`
	RefCols []string `json:"ref_cols" yaml:"ref_cols"`
	// Inferred is set for a key found by name and a full value check, not
	// declared in the database.
	Inferred bool `json:"inferred,omitempty" yaml:"inferred"`
}

// Table is one table or view.
type Table struct {
	Name    string   `json:"name"` // schema.table, as the source's measures name it
	Rows    int64    `json:"rows"`
	Columns []Column `json:"columns"`
	PK      []string `json:"pk,omitempty"`
	FKs     []FK     `json:"fks,omitempty"`
	View    bool     `json:"view,omitempty"`
	// Uncounted says why the rows weren't counted, when they weren't. Rows
	// is 0 then, which doesn't mean the table is empty.
	Uncounted string `json:"uncounted,omitempty"`
}

// Col finds a column by name, ignoring case.
func (t *Table) Col(name string) (Column, bool) {
	for _, c := range t.Columns {
		if strings.EqualFold(c.Name, name) {
			return c, true
		}
	}
	return Column{}, false
}

// Short is the table's last name part.
func (t *Table) Short() string {
	if i := strings.LastIndex(t.Name, "."); i >= 0 {
		return t.Name[i+1:]
	}
	return t.Name
}

// Def is a view or routine definition, or a query from history.
type Def struct {
	Kind string `json:"kind"` // "view", "routine", "history" or "example"
	Name string `json:"name"` // the view or routine; for an example, its question; for history, empty
	SQL  string `json:"sql"`
	Runs int64  `json:"runs,omitempty"` // for history: how many times it ran
	// Lang is "kql" for a KQL function, materialized view or query, whose
	// text is one KQL query. Empty is SQL.
	Lang string `json:"lang,omitempty"`
}

// Catalog is everything discovery read.
type Catalog struct {
	Tables []Table `json:"tables"`
	Defs   []Def   `json:"defs"`
	// Unread names what the sign-in couldn't read, and what it would add:
	// "Query Store: the queries people ran would add evidence".
	Unread []string `json:"unread,omitempty"`
	// Denied counts tables listed but not readable.
	Denied []string `json:"denied,omitempty"`
}

// Table finds a table by its full name, or by its last part when only one
// table has it.
func (c *Catalog) Table(name string) *Table {
	n := strings.ToLower(strings.Trim(name, " "))
	for i := range c.Tables {
		if strings.ToLower(c.Tables[i].Name) == n {
			return &c.Tables[i]
		}
	}
	var found *Table
	for i := range c.Tables {
		t := &c.Tables[i]
		if strings.HasSuffix(strings.ToLower(t.Name), "."+n) || strings.EqualFold(t.Short(), n) {
			if found != nil {
				return nil // the same name in two schemas: don't guess
			}
			found = t
		}
	}
	return found
}

// Sort puts the catalog in one order, so discovery's output never depends
// on the order the database listed things in.
func (c *Catalog) Sort() {
	sort.Slice(c.Tables, func(i, j int) bool { return strings.ToLower(c.Tables[i].Name) < strings.ToLower(c.Tables[j].Name) })
	sort.SliceStable(c.Defs, func(i, j int) bool {
		a, b := c.Defs[i], c.Defs[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.SQL < b.SQL
	})
	sort.Strings(c.Unread)
	sort.Strings(c.Denied)
}

// Prober answers the questions the rules ask of the data. Every answer is
// one aggregate query, so no step reads a whole table into memory.
type Prober interface {
	// NonNull gives the share of rows where each column has a value,
	// keyed by the column's name in lower case, since names match without
	// case everywhere in discovery.
	NonNull(ctx context.Context, t *Table, cols []string) (map[string]float64, error)
	// Distinct counts a column's distinct non-null values, stopping at
	// limit+1, so a large table costs no more than a small one.
	Distinct(ctx context.Context, t *Table, col string, limit int) (int64, error)
	// DistinctFolded is Distinct after lower-casing and trimming.
	DistinctFolded(ctx context.Context, t *Table, col string, limit int) (int64, error)
	// Unique says whether cols identify one row each, where filter holds.
	Unique(ctx context.Context, t *Table, cols []string, filter string) (bool, error)
	// Included says whether every non-null value of child's cols appears in
	// parent's cols.
	Included(ctx context.Context, child *Table, cols []string, parent *Table, pcols []string) (bool, error)
	// FirstPeriod gives the smallest and largest calendar month and day of
	// date where col = 1.
	FirstPeriod(ctx context.Context, t *Table, date, col string) (minMonth, maxMonth, minDay, maxDay int, err error)
	// CalendarRows reads a calendar table's shape, as retailcal.Query
	// does: one row per fiscal year, quarter, period and week.
	CalendarRows(ctx context.Context, t *Table, s retailcal.Spec) ([]retailcal.Row, error)
	// Missing counts the days of date in t that have no row in the
	// calendar, and lists the first n of them.
	Missing(ctx context.Context, t *Table, date string, s retailcal.Spec, n int) (int64, []time.Time, error)
}
