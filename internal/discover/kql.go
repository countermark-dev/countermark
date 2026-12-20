// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package discover

import (
	"fmt"
	"strings"

	"github.com/countermark-dev/countermark/internal/discover/sqlparse"
)

// Discovery reasons over one tree for every language: KQL is read into the
// same tree as SQL, proposals are worked out in SQL, and ToKQL writes each
// one back in KQL for a KQL source.

// KQLExpr writes one SQL aggregate, as a proposal holds it, in KQL.
func KQLExpr(sql string, quote func(string) string) (string, error) {
	s, err := sqlparse.Parse("SELECT " + sql + " FROM countermark_t")
	if err != nil || len(s.Items) != 1 {
		return "", fmt.Errorf("%s can't be read back", sql)
	}
	return sqlparse.RenderKQL(s.Items[0].Expr, quote)
}

// KQLFilter writes one SQL condition, as a proposal holds it, in KQL.
func KQLFilter(sql string, quote func(string) string) (string, error) {
	if strings.TrimSpace(sql) == "" {
		return "", nil
	}
	s, err := sqlparse.Parse("SELECT 1 FROM countermark_t WHERE " + sql)
	if err != nil {
		return "", fmt.Errorf("%s can't be read back", sql)
	}
	return sqlparse.RenderKQL(s.Where, quote)
}

// ToKQL rewrites every proposal's expression and filters in KQL, quoting
// names with quote. A proposal that can't be written in KQL is declined,
// never guessed at.
func ToKQL(res *Result, quote func(string) string) {
	kept := res.Proposals[:0]
	for _, p := range res.Proposals {
		if err := toKQL(&p, quote); err != nil {
			res.Declined = append(res.Declined, Decline{What: p.Name + " on " + p.Table,
				Why: "Its definition can't be written in KQL: " + err.Error() + "."})
			continue
		}
		kept = append(kept, p)
	}
	res.Proposals = kept
}

func toKQL(p *Proposal, quote func(string) string) error {
	var err error
	if p.Expr, err = KQLExpr(p.Expr, quote); err != nil {
		return err
	}
	if p.Filter, err = KQLFilter(p.Filter, quote); err != nil {
		return err
	}
	joins := make([]Join, len(p.Joins))
	for i, j := range p.Joins {
		if j.Filter, err = KQLFilter(j.Filter, quote); err != nil {
			return err
		}
		joins[i] = j
	}
	p.Joins = joins
	alts := make([]Alt, len(p.Alternatives))
	for i, a := range p.Alternatives {
		if a.Expr != "" {
			if a.Expr, err = KQLExpr(a.Expr, quote); err != nil {
				return err
			}
		}
		if a.Filter, err = KQLFilter(a.Filter, quote); err != nil {
			return err
		}
		alts[i] = a
	}
	p.Alternatives = alts
	return nil
}

// Pattern is one aggregate query from history, in a shape that doesn't
// depend on the language it was written in: what it summed or counted, on
// which table, under which filters, by which columns. A history reader for
// any source returns these; filters and the argument are written in the
// source's own language.
type Pattern struct {
	Table      string   `json:"table"`
	Agg        string   `json:"agg"` // SUM, COUNT, AVG, MIN or MAX
	Distinct   bool     `json:"distinct,omitempty"`
	Arg        string   `json:"arg,omitempty"` // empty for count()
	Alias      string   `json:"alias,omitempty"`
	Filters    []string `json:"filters,omitempty"`
	By         []string `json:"by,omitempty"`
	DateColumn string   `json:"date_column,omitempty"` // binned or compared with a date
	Bin        string   `json:"bin,omitempty"`         // the bin size, like 1d
	Runs       int64    `json:"runs"`
	Text       string   `json:"text"`
}

// KQLPatterns reads the aggregates of one KQL query from history. A query
// outside what Countermark reads with certainty gives an error wrapping
// sqlparse.ErrUnsupported, and no patterns.
func KQLPatterns(q string, runs int64, quote func(string) string) ([]Pattern, error) {
	sel, err := sqlparse.ParseKQL(q)
	if err != nil {
		return nil, err
	}
	base := Pattern{Table: sel.From.Name, Runs: runs, Text: q}
	for _, c := range sqlparse.Conjuncts(sel.Where) {
		if b, ok := c.(sqlparse.Bin); ok && base.DateColumn == "" {
			col, okc := b.L.(sqlparse.Col)
			lit, okl := b.R.(sqlparse.Lit)
			if okc && okl && (lit.Kind == "date" || lit.Kind == "param") && strings.ContainsAny(b.Op, "<>") {
				base.DateColumn = col.Name
				continue
			}
		}
		f, err := sqlparse.RenderKQL(c, quote)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", sqlparse.ErrUnsupported, err)
		}
		base.Filters = append(base.Filters, f)
	}
	for _, g := range sel.GroupBy {
		if call, ok := g.(sqlparse.Call); ok && call.Name == "BIN" && len(call.Args) == 2 {
			if col, ok := call.Args[0].(sqlparse.Col); ok {
				base.DateColumn = col.Name
				if l, ok := call.Args[1].(sqlparse.Lit); ok {
					base.Bin = l.Text
				}
				continue
			}
		}
		if col, ok := g.(sqlparse.Col); ok {
			base.By = append(base.By, col.Name)
			continue
		}
		f, err := sqlparse.RenderKQL(g, quote)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", sqlparse.ErrUnsupported, err)
		}
		base.By = append(base.By, f)
	}
	var out []Pattern
	for _, it := range sel.Items {
		agg, filter, ok := unwrapAgg(it.Expr)
		if !ok {
			continue
		}
		p := base
		p.Filters = append([]string{}, base.Filters...)
		p.Agg, p.Distinct, p.Alias = agg.Func, agg.Distinct, it.Alias
		if agg.Arg != nil && !agg.Star {
			if p.Arg, err = sqlparse.RenderKQL(agg.Arg, quote); err != nil {
				return nil, fmt.Errorf("%w: %v", sqlparse.ErrUnsupported, err)
			}
		}
		if filter != nil {
			f, err := sqlparse.RenderKQL(filter, quote)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", sqlparse.ErrUnsupported, err)
			}
			p.Filters = append(p.Filters, f)
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: no aggregate", sqlparse.ErrUnsupported)
	}
	return out, nil
}
