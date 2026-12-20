// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// Router is the one engine a Fabric connection gives gen: it sends DAX to the
// right semantic model and T-SQL to the right lakehouse or warehouse. When
// there is more than one of a kind, the query starts with a comment line
// naming its target, "-- on: Sales Model", which both DAX and T-SQL ignore.
type Router struct{ s *Session }

func (s *Session) newRouter() *Router { return &Router{s: s} }

const onPrefix = "-- on: "

// Dialect is the main dialect: DAX when there's a semantic model.
func (r *Router) Dialect() string {
	if len(r.daxEngines()) > 0 || len(r.sqlEngines()) == 0 {
		return "dax"
	}
	return "tsql"
}

type named[T any] struct {
	name string
	eng  T
	cat  *model.Catalog
	tm   *TMDLModel
	// report is set for a model only a report source uses. Its queries
	// always name it, so it's never the one a query without a name means.
	report bool
}

// unnamed leaves out models only report sources use.
func unnamed(all []named[*DAXEngine]) []named[*DAXEngine] {
	var out []named[*DAXEngine]
	for _, e := range all {
		if !e.report {
			out = append(out, e)
		}
	}
	return out
}

func (r *Router) daxEngines() []named[*DAXEngine] {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	var out []named[*DAXEngine]
	for _, st := range r.s.models {
		out = append(out, named[*DAXEngine]{st.name, st.eng, st.cat, st.tm, st.forReport})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (r *Router) sqlEngines() []named[*SQLEngine] {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	var out []named[*SQLEngine]
	for _, e := range r.s.sqls {
		out = append(out, named[*SQLEngine]{name: e.Name, eng: e})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (r *Router) sqlFor(table string) (named[*SQLEngine], bool, int) {
	all := r.sqlEngines()
	for _, e := range all {
		for _, t := range e.eng.tables {
			if strings.EqualFold(t.Name, table) {
				return e, true, len(all)
			}
		}
	}
	if len(all) == 1 {
		return all[0], true, 1
	}
	return named[*SQLEngine]{}, false, len(all)
}

func (r *Router) daxFor(measure, table string) (named[*DAXEngine], bool, int) {
	all := r.daxEngines()
	for _, e := range all {
		if e.cat == nil {
			continue
		}
		if measure != "" {
			if _, ok := e.cat.Measure(measure); ok {
				return e, true, len(all)
			}
		}
		if table != "" && e.tm != nil {
			for _, t := range e.tm.Tables {
				if strings.EqualFold(t.Name, table) {
					return e, true, len(all)
				}
			}
		}
	}
	if u := unnamed(all); len(u) == 1 {
		return u[0], true, len(all)
	}
	return named[*DAXEngine]{}, false, len(all)
}

func withTarget(text, name string, count int) string {
	if count > 1 {
		return onPrefix + name + "\n" + text
	}
	return text
}

// Compile sends table questions to the lakehouse that has the table and
// measure questions to the model that has the measure.
func (r *Router) Compile(q model.Query) (string, error) {
	if q.Table != "" {
		if e, ok, n := r.sqlFor(q.Table); ok {
			text, err := e.eng.Compile(q)
			return withTarget(text, e.name, n), err
		}
	}
	e, ok, n := r.daxFor(q.Measure, q.Table)
	if !ok {
		if q.Measure != "" {
			return "", fmt.Errorf("no semantic model in use has the measure %q", q.Measure)
		}
		return "", fmt.Errorf("no lakehouse or model in use has the table %q", q.Table)
	}
	text, err := e.eng.Compile(q)
	return withTarget(text, e.name, n), err
}

// target reads the "-- on:" line, or guesses the dialect from the first word.
func target(text string) (name, dialect string) {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, onPrefix) {
		line, _, _ := strings.Cut(t, "\n")
		name = strings.TrimSpace(strings.TrimPrefix(line, onPrefix))
	}
	var body []string
	for _, l := range strings.Split(t, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "--") || strings.HasPrefix(l, "//") {
			continue
		}
		body = append(body, l)
	}
	up := strings.ToUpper(strings.Join(body, " "))
	if strings.HasPrefix(up, "EVALUATE") || strings.HasPrefix(up, "DEFINE") {
		return name, "dax"
	}
	return name, "tsql"
}

func (r *Router) pick(text string) (model.QueryEngine, *DAXEngine, error) {
	name, dia := target(text)
	if dia == "dax" {
		all := r.daxEngines()
		u := unnamed(all)
		for _, e := range all {
			if name == "" && len(u) == 1 && !e.report || strings.EqualFold(e.name, name) {
				return e.eng, e.eng, nil
			}
		}
		if len(all) == 0 {
			return nil, nil, fmt.Errorf("this is a DAX query, and no semantic model is in use")
		}
		return nil, nil, fmt.Errorf("this DAX query doesn't say which model it's for. Start it with a line like %q", onPrefix+all[0].name)
	}
	all := r.sqlEngines()
	for _, e := range all {
		if name == "" && len(all) == 1 || strings.EqualFold(e.name, name) {
			if e.eng.Runner == nil {
				return nil, nil, fmt.Errorf("%s isn't connected yet", e.name)
			}
			return e.eng, nil, nil
		}
	}
	if len(all) == 0 {
		return nil, nil, fmt.Errorf("this is a SQL query, and no lakehouse or warehouse is in use")
	}
	return nil, nil, fmt.Errorf("this SQL query doesn't say which lakehouse it's for. Start it with a line like %q", onPrefix+all[0].name)
}

// Execute runs one query on its target.
func (r *Router) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	e, _, err := r.pick(text)
	if err != nil {
		return nil, err
	}
	return e.Execute(ctx, text)
}

// ExecuteBatch batches DAX per model and runs the rest one by one.
func (r *Router) ExecuteBatch(ctx context.Context, texts []string) ([]*model.ResultTable, []error) {
	res := make([]*model.ResultTable, len(texts))
	errs := make([]error, len(texts))
	groups := map[*DAXEngine][]int{}
	var order []*DAXEngine
	for i, t := range texts {
		e, d, err := r.pick(t)
		switch {
		case err != nil:
			errs[i] = err
		case d != nil:
			if _, ok := groups[d]; !ok {
				order = append(order, d)
			}
			groups[d] = append(groups[d], i)
		default:
			res[i], errs[i] = e.Execute(ctx, t)
		}
	}
	for _, d := range order {
		idx := groups[d]
		part := make([]string, len(idx))
		for k, i := range idx {
			part[k] = stripTarget(texts[i])
		}
		rs, es := d.ExecuteBatch(ctx, part)
		for k, i := range idx {
			res[i], errs[i] = rs[k], es[k]
		}
	}
	return res, errs
}

func stripTarget(text string) string {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, onPrefix) {
		_, rest, _ := strings.Cut(t, "\n")
		return rest
	}
	return text
}

// SampleValues asks the model or lakehouse that has the column.
func (r *Router) SampleValues(ctx context.Context, d model.Dimension, n int) ([]string, error) {
	if e, ok, _ := r.daxFor("", d.Table); ok && e.cat != nil {
		for _, dim := range e.cat.Dimensions {
			if strings.EqualFold(dim.Table, d.Table) {
				return e.eng.SampleValues(ctx, d, n)
			}
		}
	}
	if e, ok, _ := r.sqlFor(d.Table); ok && e.eng.Runner != nil {
		return e.eng.SampleValues(ctx, d, n)
	}
	if e, ok, _ := r.daxFor("", d.Table); ok {
		return e.eng.SampleValues(ctx, d, n)
	}
	return nil, fmt.Errorf("no model or lakehouse in use has the table %q", d.Table)
}
