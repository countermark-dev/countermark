// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/model"
)

// DefaultHistoryMax is the most questions gen --from-history takes from
// query history when gen.history_max and --history-max aren't set.
const DefaultHistoryMax = 40

// HistoryInput is what gen --from-history reads: the engine's history,
// the measures it's matched to, and the cap.
type HistoryInput struct {
	Source   history.Source
	Measures []history.Measure
	// Max is the most questions taken from history. Zero is DefaultHistoryMax.
	Max int
	// Note says what this engine's history can't give, like filter values
	// on Postgres. It's shown once per run.
	Note string
}

// HistoryInfo says what gen made of the history.
type HistoryInfo struct {
	// Statements counts the statements read from history.
	Statements int
	// Picks are the questions taken, most asked first, after every check
	// and the cap.
	Picks []model.HistoryPick
	// Queries sums how many queries from history the picks are based on.
	Queries int64
	// Capped counts questions history asked that the cap left out.
	Capped int
	// Dropped counts what was left out, by reason.
	Dropped map[string]int
	// Unread says what the sign-in couldn't read of the history.
	Unread []string
	// Note is the input's Note: what this engine's history can't give.
	Note string
}

// More reasons a pick is left out, once the catalogs and values are known.
const (
	ReasonNoCatalog = "a measure gen isn't writing questions for"
	ReasonNoData    = "a period without data for every month"
	ReasonFewValues = "a ranked list of a dimension with fewer than four values"
	ReasonNotInData = "a value not in the data"
	ReasonUnchecked = "a value Countermark couldn't check in the data"
)

// ValueChecker is an engine that can say, in one read-only query, which of
// some values a dimension has.
type ValueChecker interface {
	HasValues(ctx context.Context, dim model.Dimension, values []string) ([]string, error)
}

// pickHistory reads the history, matches it to the measures, and keeps the
// picks gen can ask: a period with data, a dimension with enough values
// for a ranked list, and a value that exists in the data, checked with one
// query per dimension. Then it caps them.
func pickHistory(ctx context.Context, in Input, cats []*model.Catalog, values map[string][]string, limit int) (*HistoryInfo, error) {
	h := in.History
	read, err := h.Source.Read(ctx)
	if err != nil {
		return nil, err
	}
	plan := history.PlanFor(read, h.Measures)
	info := &HistoryInfo{Statements: read.Statements, Dropped: plan.Dropped, Unread: read.Unread, Note: h.Note}
	type cand struct {
		pick model.HistoryPick
		dim  model.Dimension
	}
	var cands []cand
	for _, p := range plan.Picks {
		cat := catalogOf(cats, p.Measure)
		if cat == nil {
			info.Dropped[ReasonNoCatalog]++
			continue
		}
		var d model.Dimension
		if p.Dim != "" {
			var ok bool
			if d, ok = dimensionOf(cat, p.Dim); !ok {
				info.Dropped[history.ReasonNotDim]++
				continue
			}
		}
		if _, _, _, ok := historyPeriod(cat.Calendar, p.Period); !ok {
			info.Dropped[ReasonNoData]++
			continue
		}
		if p.Top && len(values[d.Ref()]) < 4 {
			info.Dropped[ReasonFewValues]++
			continue
		}
		cands = append(cands, cand{p, d})
	}

	// One query per dimension: which of the values history asked about
	// are in the data.
	want := map[string][]string{}
	dims := map[string]model.Dimension{}
	var refs []string
	for _, c := range cands {
		if c.pick.Value == "" {
			continue
		}
		ref := c.dim.Ref()
		if _, ok := dims[ref]; !ok {
			refs = append(refs, ref)
			dims[ref] = c.dim
		}
		if !contains(want[ref], c.pick.Value) {
			want[ref] = append(want[ref], c.pick.Value)
		}
	}
	sort.Strings(refs)
	present := map[string]map[string]bool{}
	failed := map[string]bool{}
	for _, ref := range refs {
		vals := want[ref]
		sort.Strings(vals)
		found, err := checkValues(ctx, in.Engine, dims[ref], vals)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			failed[ref] = true
			continue
		}
		present[ref] = map[string]bool{}
		for _, v := range found {
			present[ref][v] = true
		}
	}
	for _, c := range cands {
		if c.pick.Value != "" {
			ref := c.dim.Ref()
			if failed[ref] {
				info.Dropped[ReasonUnchecked]++
				continue
			}
			if !present[ref][c.pick.Value] {
				info.Dropped[ReasonNotInData]++
				continue
			}
		}
		if len(info.Picks) == limit {
			info.Capped++
			continue
		}
		info.Picks = append(info.Picks, c.pick)
		info.Queries += c.pick.Queries
	}
	for k, n := range info.Dropped {
		if n == 0 {
			delete(info.Dropped, k)
		}
	}
	return info, nil
}

// checkValues asks the engine which values are in the data: in one query
// where it can, else from a long list of the dimension's values.
func checkValues(ctx context.Context, eng model.QueryEngine, d model.Dimension, vals []string) ([]string, error) {
	if eng == nil {
		return nil, fmt.Errorf("no engine to check values with")
	}
	if vc, ok := eng.(ValueChecker); ok {
		return vc.HasValues(ctx, d, vals)
	}
	all, err := eng.SampleValues(ctx, d, 1000)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range vals {
		if contains(all, v) {
			out = append(out, v)
		}
	}
	return out, nil
}

func catalogOf(cats []*model.Catalog, measure string) *model.Catalog {
	for _, c := range cats {
		if c == nil || c.Calendar == nil {
			continue
		}
		if _, ok := c.Measure(measure); ok {
			return c
		}
	}
	return nil
}

func dimensionOf(cat *model.Catalog, col string) (model.Dimension, bool) {
	for _, d := range cat.Dimensions {
		if strings.EqualFold(d.Column, col) {
			return d, true
		}
	}
	return model.Dimension{}, false
}

// historyPeriod is the filters and the words for a period history asked
// about. With no period, it's the latest full year, or the latest full
// month when there's less than a year of data. ok is false for a period
// without data for every month. year is set for a calendar year.
func historyPeriod(cal *model.Calendar, hp model.HistoryPeriod) (map[string]string, period, string, bool) {
	if cal == nil {
		return nil, period{}, "", false
	}
	yearRef := cal.Table + "[" + cal.Year + "]"
	yearPeriod := func(y string) period {
		if cal.HasFiscal() {
			return period{long: "in calendar year " + y, short: y, bare: "in " + y}
		}
		return period{long: "in " + y, short: y, bare: "in " + y}
	}
	labelled := func(unit string, start time.Time) (map[string]string, period, string, bool) {
		f, ok := periodFilters(cal, unit, start)
		if !ok {
			return nil, period{}, "", false
		}
		l := PeriodLabel(unit, start)
		return f, period{long: "in " + l, short: l, bare: "in " + l}, "", true
	}
	switch hp.Unit {
	case "":
		if ys := fullYears(cal); len(ys) > 0 {
			y := ys[len(ys)-1]
			return map[string]string{yearRef: y}, yearPeriod(y), y, true
		}
		if ms := fullMonths(cal); len(ms) > 0 {
			return labelled(PeriodMonth, ms[len(ms)-1])
		}
	case history.UnitYear:
		y := strconv.Itoa(hp.Year)
		if contains(fullYears(cal), y) {
			return map[string]string{yearRef: y}, yearPeriod(y), y, true
		}
	case history.UnitQuarter:
		start := time.Date(hp.Year, time.Month(3*(hp.N-1)+1), 1, 0, 0, 0, 0, time.UTC)
		if hp.N >= 1 && hp.N <= 4 && fullSpan(cal, start, 3) {
			return labelled(PeriodQuarter, start)
		}
	case history.UnitMonth:
		start := time.Date(hp.Year, time.Month(hp.N), 1, 0, 0, 0, 0, time.UTC)
		if hp.N >= 1 && hp.N <= 12 && fullSpan(cal, start, 1) {
			return labelled(PeriodMonth, start)
		}
	case history.UnitFiscalYear, history.UnitFiscalQuarter:
		if !cal.HasFiscal() {
			break
		}
		fyRef := cal.Table + "[" + cal.FiscalYear + "]"
		start := time.Date(hp.Year-1, time.Month(cal.FiscalStart), 1, 0, 0, 0, 0, time.UTC)
		if hp.Unit == history.UnitFiscalYear {
			if fullSpan(cal, start, 12) {
				return map[string]string{fyRef: cal.FiscalYearValue(hp.Year)},
					period{long: fmt.Sprintf("in fiscal %d", hp.Year), short: fmt.Sprintf("fiscal %d", hp.Year), bare: fmt.Sprintf("in fiscal %d", hp.Year)}, "", true
			}
			break
		}
		if hp.N >= 1 && hp.N <= 4 && fullSpan(cal, start.AddDate(0, 3*(hp.N-1), 0), 3) {
			fqRef := cal.Table + "[" + cal.FiscalQtr + "]"
			return map[string]string{fyRef: cal.FiscalYearValue(hp.Year), fqRef: cal.FiscalQtrValue(hp.N)},
				period{long: fmt.Sprintf("in Q%d of fiscal %d", hp.N, hp.Year), short: fmt.Sprintf("fiscal Q%d %d", hp.N, hp.Year)}, "", true
		}
	}
	return nil, period{}, "", false
}

// fullSpan says whether the data has every month of the months from start,
// the same rule the usual questions use for a full year.
func fullSpan(cal *model.Calendar, start time.Time, months int) bool {
	if cal.First.IsZero() || cal.Last.IsZero() {
		return false
	}
	end := start.AddDate(0, months-1, 0)
	return !start.Before(monthStart(cal.First)) && !end.After(monthStart(cal.Last))
}

// historyTests writes the questions picked from history that are about
// this catalog's measures. Each is marked as from history, with the number
// of queries it's based on, and its query key is taken, so the usual
// questions don't ask it again.
func historyTests(cat *model.Catalog, source string, opt model.GenOptions, taken map[string]bool) []model.Test {
	var out []model.Test
	for _, p := range opt.History {
		c, ok := historyCandidate(cat, p, opt)
		if !ok {
			continue
		}
		key := c.query.Key()
		if i := keyIndex(out, key); i >= 0 {
			// Two picks that ask the same question, like no period and
			// the latest year: one test, based on both.
			out[i].HistoryQueries += p.Queries
			out[i].Notes = model.HistoryNote(out[i].HistoryQueries)
			continue
		}
		taken[key] = true
		t := c.test(source, opt.Phrasings)
		t.Origin, t.HistoryQueries, t.Notes = model.OriginHistory, p.Queries, model.HistoryNote(p.Queries)
		out = append(out, t)
	}
	return out
}

func keyIndex(ts []model.Test, key string) int {
	for i, t := range ts {
		if t.Query != nil && t.Query.Key() == key {
			return i
		}
	}
	return -1
}

// historyCandidate is the question for one pick, written the way the
// usual questions are.
func historyCandidate(cat *model.Catalog, p model.HistoryPick, opt model.GenOptions) (candidate, bool) {
	cal := cat.Calendar
	m, ok := cat.Measure(p.Measure)
	if !ok || cal == nil {
		return candidate{}, false
	}
	f, per, year, ok := historyPeriod(cal, p.Period)
	if !ok {
		return candidate{}, false
	}
	c := candidate{kind: KindSingle, measure: m, period: per, query: model.Query{Measure: m.Name, Filters: f}}
	if p.Period.Unit == history.UnitFiscalQuarter {
		c.kind = KindFiscal
	}
	if p.Dim != "" {
		d, ok := dimensionOf(cat, p.Dim)
		if !ok {
			return candidate{}, false
		}
		if p.Top {
			c.kind, c.top, c.dimPl = KindTop, 3, plural(d)
			c.query.Top = &model.Top{By: d.Ref(), N: 3}
		} else {
			fp := filterPhrase{value: p.Value, long: filterFor(d, p.Value)}
			if yes, ok := twoValues(opt.Values[d.Ref()]); ok {
				fp = twoValueFilter(d, yes, p.Value)
			}
			c.kind, c.filter = KindFiltered, &fp
			c.query.Filters[d.Ref()] = p.Value
		}
	}
	switch {
	case c.kind == KindTop:
	case year != "":
		c.alts = yearAlternate(cal, c.query, year)
	case p.Period.Unit == history.UnitFiscalQuarter && p.Dim == "":
		c.alts = fiscalAlternate(cal, m.Name, p.Period.Year, p.Period.N)
	}
	return c, true
}

// lessPlan takes the questions from history out of a plan, kind by kind,
// so history and the usual questions together keep to the plan's size.
func lessPlan(plan map[string]int, hist []model.Test) map[string]int {
	out := map[string]int{}
	for k, n := range plan {
		out[k] = n
	}
	order := []string{KindFiltered, KindFiscal, KindSingle, KindChange, KindTop, KindRelative}
	for _, t := range hist {
		if out[t.Kind] > 0 {
			out[t.Kind]--
			continue
		}
		big := ""
		for _, k := range order {
			if out[k] > 0 && (big == "" || out[k] > out[big]) {
				big = k
			}
		}
		if big != "" {
			out[big]--
		}
	}
	return out
}

func historySummary(h *HistoryInfo) string {
	if len(h.Picks) == 0 {
		return fmt.Sprintf("%d statements read, no questions from them", h.Statements)
	}
	return fmt.Sprintf("%d %s, based on %d queries", len(h.Picks), plural1(len(h.Picks), "question", "questions"), h.Queries)
}

func plural1(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
