// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package memdb is a small in-memory database for discovery's tests: it
// holds a fixture's rows and answers the prober's questions by counting
// them, so the rules can be tested without a server. CI runs the same
// fixtures on Postgres, SQL Server and DuckDB and checks they agree.
package memdb

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/sqlparse"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

// Value is one cell: nil, float64, string, bool or time.Time.
type Value any

// Table is a table and its rows, each row in column order.
type Table struct {
	discover.Table
	Data [][]Value
}

// DB is a set of tables.
type DB struct{ Tables map[string]*Table }

func (db *DB) table(t *discover.Table) (*Table, error) {
	m, ok := db.Tables[strings.ToLower(t.Name)]
	if !ok {
		return nil, fmt.Errorf("no table %s", t.Name)
	}
	return m, nil
}

func (m *Table) idx(col string) (int, error) {
	for i, c := range m.Columns {
		if strings.EqualFold(c.Name, col) {
			return i, nil
		}
	}
	return 0, fmt.Errorf("no column %s in %s", col, m.Name)
}

func key(v Value) string {
	switch x := v.(type) {
	case nil:
		return "\x00null"
	case time.Time:
		return x.Format(time.RFC3339Nano)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// NonNull implements discover.Prober.
func (db *DB) NonNull(_ context.Context, t *discover.Table, cols []string) (map[string]float64, error) {
	m, err := db.table(t)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, c := range cols {
		i, err := m.idx(c)
		if err != nil {
			return nil, err
		}
		n := 0
		for _, r := range m.Data {
			if r[i] != nil {
				n++
			}
		}
		if len(m.Data) > 0 {
			out[strings.ToLower(c)] = float64(n) / float64(len(m.Data))
		} else {
			out[strings.ToLower(c)] = 0
		}
	}
	return out, nil
}

func (db *DB) distinct(t *discover.Table, col string, limit int, fold bool) (int64, error) {
	m, err := db.table(t)
	if err != nil {
		return 0, err
	}
	i, err := m.idx(col)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, r := range m.Data {
		if r[i] == nil {
			continue
		}
		k := key(r[i])
		if fold {
			k = strings.ToLower(strings.TrimSpace(k))
		}
		seen[k] = true
		if len(seen) > limit {
			break
		}
	}
	return int64(len(seen)), nil
}

// Distinct implements discover.Prober.
func (db *DB) Distinct(_ context.Context, t *discover.Table, col string, limit int) (int64, error) {
	return db.distinct(t, col, limit, false)
}

// DistinctFolded implements discover.Prober.
func (db *DB) DistinctFolded(_ context.Context, t *discover.Table, col string, limit int) (int64, error) {
	return db.distinct(t, col, limit, true)
}

// Unique implements discover.Prober.
func (db *DB) Unique(_ context.Context, t *discover.Table, cols []string, filter string) (bool, error) {
	m, err := db.table(t)
	if err != nil {
		return false, err
	}
	var where sqlparse.Expr
	if filter != "" {
		s, err := sqlparse.Parse("SELECT 1 FROM t WHERE " + filter)
		if err != nil {
			return false, err
		}
		where = s.Where
	}
	seen := map[string]bool{}
	for _, r := range m.Data {
		if where != nil {
			ok, err := m.Eval(where, r)
			if err != nil {
				return false, err
			}
			if ok != true {
				continue
			}
		}
		var parts []string
		for _, c := range cols {
			i, err := m.idx(c)
			if err != nil {
				return false, err
			}
			parts = append(parts, key(r[i]))
		}
		k := strings.Join(parts, "\x01")
		if seen[k] {
			return false, nil
		}
		seen[k] = true
	}
	return true, nil
}

// Included implements discover.Prober.
func (db *DB) Included(_ context.Context, child *discover.Table, cols []string, parent *discover.Table, pcols []string) (bool, error) {
	c, err := db.table(child)
	if err != nil {
		return false, err
	}
	p, err := db.table(parent)
	if err != nil {
		return false, err
	}
	have := map[string]bool{}
	for _, r := range p.Data {
		var parts []string
		for _, col := range pcols {
			i, err := p.idx(col)
			if err != nil {
				return false, err
			}
			parts = append(parts, key(r[i]))
		}
		have[strings.Join(parts, "\x01")] = true
	}
	for _, r := range c.Data {
		var parts []string
		null := false
		for _, col := range cols {
			i, err := c.idx(col)
			if err != nil {
				return false, err
			}
			if r[i] == nil {
				null = true
			}
			parts = append(parts, key(r[i]))
		}
		if !null && !have[strings.Join(parts, "\x01")] {
			return false, nil
		}
	}
	return true, nil
}

// FirstPeriod implements discover.Prober.
func (db *DB) FirstPeriod(_ context.Context, t *discover.Table, date, col string) (int, int, int, int, error) {
	m, err := db.table(t)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	di, err := m.idx(date)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	ci, err := m.idx(col)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	minM, maxM, minD, maxD := 0, 0, 0, 0
	for _, r := range m.Data {
		if f, ok := r[ci].(float64); !ok || f != 1 {
			continue
		}
		d, ok := r[di].(time.Time)
		if !ok {
			continue
		}
		mo, dy := int(d.Month()), d.Day()
		if minM == 0 || mo < minM {
			minM = mo
		}
		if mo > maxM {
			maxM = mo
		}
		if minD == 0 || dy < minD {
			minD = dy
		}
		if dy > maxD {
			maxD = dy
		}
	}
	return minM, maxM, minD, maxD, nil
}

func dayOf(v Value) (time.Time, bool) {
	t, ok := v.(time.Time)
	if !ok {
		return time.Time{}, false
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), true
}

// CalendarRows implements discover.Prober.
func (db *DB) CalendarRows(_ context.Context, t *discover.Table, s retailcal.Spec) ([]retailcal.Row, error) {
	m, err := db.table(t)
	if err != nil {
		return nil, err
	}
	di, err := m.idx(s.Date)
	if err != nil {
		return nil, err
	}
	idx := []int{-1, -1, -1, -1}
	for i, c := range []string{s.Year, s.Quarter, s.Period, s.Week} {
		if c == "" {
			continue
		}
		if idx[i], err = m.idx(c); err != nil {
			return nil, err
		}
	}
	type group struct {
		row  retailcal.Row
		days map[time.Time]bool
	}
	groups := map[[4]int]*group{}
	var keys [][4]int
	for _, r := range m.Data {
		var k [4]int
		for i, j := range idx {
			if j < 0 {
				continue
			}
			if f, ok := r[j].(float64); ok {
				k[i] = int(f)
			}
		}
		g, ok := groups[k]
		if !ok {
			g = &group{row: retailcal.Row{Year: k[0], Quarter: k[1], Period: k[2], Week: k[3]}, days: map[time.Time]bool{}}
			groups[k] = g
			keys = append(keys, k)
		}
		g.row.Rows++
		d, ok := dayOf(r[di])
		if !ok {
			continue
		}
		g.days[d] = true
		if g.row.First.IsZero() || d.Before(g.row.First) {
			g.row.First = d
		}
		if d.After(g.row.Last) {
			g.row.Last = d
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		for x := 0; x < 4; x++ {
			if keys[i][x] != keys[j][x] {
				return keys[i][x] < keys[j][x]
			}
		}
		return false
	})
	var out []retailcal.Row
	for _, k := range keys {
		g := groups[k]
		g.row.Days = int64(len(g.days))
		out = append(out, g.row)
	}
	return out, nil
}

// Missing implements discover.Prober.
func (db *DB) Missing(_ context.Context, t *discover.Table, date string, s retailcal.Spec, n int) (int64, []time.Time, error) {
	m, err := db.table(t)
	if err != nil {
		return 0, nil, err
	}
	c, err := db.table(&discover.Table{Name: s.Table})
	if err != nil {
		return 0, nil, err
	}
	di, err := m.idx(date)
	if err != nil {
		return 0, nil, err
	}
	ci, err := c.idx(s.Date)
	if err != nil {
		return 0, nil, err
	}
	have := map[time.Time]bool{}
	for _, r := range c.Data {
		if d, ok := dayOf(r[ci]); ok {
			have[d] = true
		}
	}
	missing := map[time.Time]bool{}
	for _, r := range m.Data {
		if d, ok := dayOf(r[di]); ok && !have[d] {
			missing[d] = true
		}
	}
	var days []time.Time
	for d := range missing {
		days = append(days, d)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Before(days[j]) })
	if len(days) > n {
		return int64(len(missing)), days[:n], nil
	}
	return int64(len(missing)), days, nil
}

// Eval works out a condition on one row: true, false or nil (unknown).
func (m *Table) Eval(e sqlparse.Expr, r []Value) (any, error) {
	switch x := e.(type) {
	case sqlparse.Col:
		i, err := m.idx(x.Name)
		if err != nil {
			return nil, err
		}
		return r[i], nil
	case sqlparse.Lit:
		switch x.Kind {
		case "number":
			return strconv.ParseFloat(x.Text, 64)
		case "string":
			return x.Text, nil
		case "null":
			return nil, nil
		case "bool":
			return x.Text == "TRUE", nil
		case "date":
			return time.Parse("2006-01-02", x.Text)
		}
		return nil, fmt.Errorf("can't evaluate %s", x)
	case sqlparse.Not:
		v, err := m.Eval(x.X, r)
		if err != nil || v == nil {
			return nil, err
		}
		return !(v == true), nil
	case sqlparse.IsNull:
		v, err := m.Eval(x.X, r)
		if err != nil {
			return nil, err
		}
		return (v == nil) != x.Not, nil
	case sqlparse.In:
		v, err := m.Eval(x.X, r)
		if err != nil || v == nil {
			return nil, err
		}
		hit := false
		for _, it := range x.List {
			w, err := m.Eval(it, r)
			if err != nil {
				return nil, err
			}
			if c, ok := compare(v, w); ok && c == 0 {
				hit = true
			}
		}
		return hit != x.Not, nil
	case sqlparse.Bin:
		switch x.Op {
		case "AND", "OR":
			l, err := m.Eval(x.L, r)
			if err != nil {
				return nil, err
			}
			rr, err := m.Eval(x.R, r)
			if err != nil {
				return nil, err
			}
			if x.Op == "AND" {
				if l == false || rr == false {
					return false, nil
				}
				if l == nil || rr == nil {
					return nil, nil
				}
				return true, nil
			}
			if l == true || rr == true {
				return true, nil
			}
			if l == nil || rr == nil {
				return nil, nil
			}
			return false, nil
		case "=", "<>", "<", ">", "<=", ">=":
			l, err := m.Eval(x.L, r)
			if err != nil {
				return nil, err
			}
			rr, err := m.Eval(x.R, r)
			if err != nil {
				return nil, err
			}
			if l == nil || rr == nil {
				return nil, nil
			}
			c, ok := compare(l, rr)
			if !ok {
				return nil, fmt.Errorf("can't compare %v and %v", l, rr)
			}
			switch x.Op {
			case "=":
				return c == 0, nil
			case "<>":
				return c != 0, nil
			case "<":
				return c < 0, nil
			case ">":
				return c > 0, nil
			case "<=":
				return c <= 0, nil
			}
			return c >= 0, nil
		case "+", "-", "*", "/":
			l, err := m.Eval(x.L, r)
			if err != nil {
				return nil, err
			}
			rr, err := m.Eval(x.R, r)
			if err != nil {
				return nil, err
			}
			a, aok := l.(float64)
			b, bok := rr.(float64)
			if !aok || !bok {
				return nil, nil
			}
			switch x.Op {
			case "+":
				return a + b, nil
			case "-":
				return a - b, nil
			case "*":
				return a * b, nil
			}
			if b == 0 {
				return nil, nil
			}
			return a / b, nil
		}
	}
	return nil, fmt.Errorf("can't evaluate %s", e)
}

func compare(a, b any) (int, bool) {
	switch x := a.(type) {
	case float64:
		switch y := b.(type) {
		case float64:
			return cmp3(x < y, x > y), true
		case bool:
			return compare(x, boolNum(y))
		}
	case bool:
		switch y := b.(type) {
		case bool:
			return cmp3(!x && y, x && !y), true
		case float64:
			return compare(boolNum(x), y)
		}
	case string:
		if y, ok := b.(string); ok {
			return cmp3(x < y, x > y), true
		}
	case time.Time:
		switch y := b.(type) {
		case time.Time:
			return cmp3(x.Before(y), x.After(y)), true
		case string:
			t, err := time.Parse("2006-01-02", y)
			if err == nil {
				return compare(x, t)
			}
		}
	}
	return 0, false
}

func boolNum(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func cmp3(less, more bool) int {
	switch {
	case less:
		return -1
	case more:
		return 1
	}
	return 0
}

// Aggregate works out agg (SUM, COUNT or AVG of arg, or COUNT(*)) over the
// rows where filter holds. It's the direct answer tests compare against.
func (m *Table) Aggregate(expr, filter string) (float64, bool, error) {
	q := "SELECT " + expr + " FROM t"
	if filter != "" {
		q += " WHERE " + filter
	}
	s, err := sqlparse.Parse(q)
	if err != nil {
		return 0, false, err
	}
	a, ok := s.Items[0].Expr.(sqlparse.Agg)
	if !ok {
		return 0, false, fmt.Errorf("%s isn't one aggregate", expr)
	}
	var sum float64
	n := 0
	seen := map[string]bool{}
	for _, r := range m.Data {
		if s.Where != nil {
			v, err := m.Eval(s.Where, r)
			if err != nil {
				return 0, false, err
			}
			if v != true {
				continue
			}
		}
		if a.Star {
			n++
			continue
		}
		v, err := m.Eval(a.Arg, r)
		if err != nil {
			return 0, false, err
		}
		if v == nil {
			continue
		}
		if a.Distinct {
			if seen[key(v)] {
				continue
			}
			seen[key(v)] = true
		}
		n++
		if f, ok := v.(float64); ok {
			sum += f
		}
	}
	switch a.Func {
	case "COUNT":
		return float64(n), true, nil
	case "AVG":
		if n == 0 {
			return 0, false, nil
		}
		return sum / float64(n), true, nil
	}
	if n == 0 {
		return 0, false, nil
	}
	return sum, true, nil
}
