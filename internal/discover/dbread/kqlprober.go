// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package dbread

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/engines/kql"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

// KQLProber answers discovery's questions with one KQL query each, every
// one through the source's read-only guard, none reading rows back.
type KQLProber struct {
	Run Exec
	// Queries counts what was sent, for the summary.
	Queries int
}

var _ discover.Prober = (*KQLProber)(nil)

func (p *KQLProber) one(ctx context.Context, q string) ([]model.Value, error) {
	p.Queries++
	t, err := p.Run(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(t.Rows) != 1 {
		return nil, fmt.Errorf("expected one row, got %d", len(t.Rows))
	}
	return t.Rows[0], nil
}

func kqlCols(cols []string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = kql.Ident(c)
	}
	return out
}

// NonNull counts each column's values in one pass, keyed by lower-case
// name. isnotempty counts an empty string as no value, as Kusto stores a
// missing string as empty.
func (p *KQLProber) NonNull(ctx context.Context, t *discover.Table, cols []string) (map[string]float64, error) {
	if len(cols) == 0 {
		return map[string]float64{}, nil
	}
	parts := []string{"countermark_n = count()"}
	for i, c := range cols {
		parts = append(parts, fmt.Sprintf("countermark_c%d = countif(isnotempty(%s))", i, kql.Ident(c)))
	}
	row, err := p.one(ctx, kql.Table(t.Name)+" | summarize "+strings.Join(parts, ", "))
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	n := num(row[0])
	for i, c := range cols {
		if n > 0 && i+1 < len(row) {
			out[strings.ToLower(c)] = num(row[i+1]) / n
		}
	}
	return out, nil
}

func (p *KQLProber) distinct(ctx context.Context, t *discover.Table, expr, col string, limit int) (int64, error) {
	row, err := p.one(ctx, fmt.Sprintf("%s | where isnotempty(%s) | summarize by countermark_d = %s | take %d | summarize countermark_n = count()",
		kql.Table(t.Name), kql.Ident(col), expr, limit+1))
	if err != nil {
		return 0, err
	}
	return int64(num(row[0])), nil
}

// Distinct stops counting at limit+1.
func (p *KQLProber) Distinct(ctx context.Context, t *discover.Table, col string, limit int) (int64, error) {
	return p.distinct(ctx, t, kql.Ident(col), col, limit)
}

// DistinctFolded counts after lower-casing and trimming.
func (p *KQLProber) DistinctFolded(ctx context.Context, t *discover.Table, col string, limit int) (int64, error) {
	return p.distinct(ctx, t, `tolower(trim(@"\s", tostring(`+kql.Ident(col)+`)))`, col, limit)
}

// Unique looks for one repeated key; finding none means unique. filter is
// SQL, as discovery writes it, and is written in KQL first.
func (p *KQLProber) Unique(ctx context.Context, t *discover.Table, cols []string, filter string) (bool, error) {
	if len(cols) == 0 {
		return false, errors.New("no columns")
	}
	where := ""
	if filter != "" {
		f, err := discover.KQLFilter(filter, kql.Ident)
		if err != nil {
			return false, err
		}
		where = " | where " + f
	}
	row, err := p.one(ctx, kql.Table(t.Name)+where+" | summarize countermark_k = count() by "+strings.Join(kqlCols(cols), ", ")+
		" | where countermark_k > 1 | take 1 | summarize countermark_n = count()")
	if err != nil {
		return false, err
	}
	return num(row[0]) == 0, nil
}

// Included looks for one child value missing from the parent. Keys are
// compared as text, so a long key and an int key still match.
func (p *KQLProber) Included(ctx context.Context, child *discover.Table, cols []string, parent *discover.Table, pcols []string) (bool, error) {
	if len(cols) == 0 || len(cols) != len(pcols) {
		return false, errors.New("the key columns don't pair up")
	}
	var notEmpty, ck, pk []string
	for i := range cols {
		k := fmt.Sprintf("countermark_k%d", i)
		notEmpty = append(notEmpty, "isnotempty("+kql.Ident(cols[i])+")")
		ck = append(ck, k+" = tostring("+kql.Ident(cols[i])+")")
		pk = append(pk, k+" = tostring("+kql.Ident(pcols[i])+")")
	}
	keys := make([]string, len(cols))
	for i := range cols {
		keys[i] = fmt.Sprintf("countermark_k%d", i)
	}
	q := kql.Table(child.Name) + " | where " + strings.Join(notEmpty, " and ") + " | project " + strings.Join(ck, ", ") +
		" | join kind=leftanti (" + kql.Table(parent.Name) + " | project " + strings.Join(pk, ", ") + ") on " + strings.Join(keys, ", ") +
		" | take 1 | summarize countermark_n = count()"
	row, err := p.one(ctx, q)
	if err != nil {
		return false, err
	}
	return num(row[0]) == 0, nil
}

// FirstPeriod reads the months and days where col is 1.
func (p *KQLProber) FirstPeriod(ctx context.Context, t *discover.Table, date, col string) (int, int, int, int, error) {
	d := kql.Ident(date)
	row, err := p.one(ctx, fmt.Sprintf("%s | where %s == 1 | summarize countermark_a = min(getmonth(%s)), countermark_b = max(getmonth(%s)), countermark_c = min(dayofmonth(%s)), countermark_d = max(dayofmonth(%s))",
		kql.Table(t.Name), kql.Ident(col), d, d, d, d))
	if err != nil {
		return 0, 0, 0, 0, err
	}
	return int(num(row[0])), int(num(row[1])), int(num(row[2])), int(num(row[3])), nil
}

// CalendarRows reads a calendar's shape in one grouped query.
func (p *KQLProber) CalendarRows(ctx context.Context, t *discover.Table, s retailcal.Spec) ([]retailcal.Row, error) {
	s.Table = t.Name
	p.Queries++
	res, err := p.Run(ctx, kql.CalendarQuery(s))
	if err != nil {
		return nil, err
	}
	return retailcal.ParseRows(s, res)
}

// Missing counts the days with no calendar row in one query, and lists
// the first n in another when there are some.
func (p *KQLProber) Missing(ctx context.Context, t *discover.Table, date string, s retailcal.Spec, n int) (int64, []time.Time, error) {
	row, err := p.one(ctx, kql.MissingCountQuery(t.Name, date, s))
	if err != nil {
		return 0, nil, err
	}
	count := int64(num(row[0]))
	if count == 0 {
		return 0, nil, nil
	}
	p.Queries++
	res, err := p.Run(ctx, kql.MissingListQuery(t.Name, date, s, n))
	if err != nil {
		return 0, nil, err
	}
	first, err := retailcal.ParseList(res)
	return count, first, err
}
