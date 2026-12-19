// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package snowflake

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/engines/sfsql"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/sources"
)

// Settings say what to test.
type Settings struct {
	Target Target
	// Auto reads the target: a semantic view's metrics and verified
	// queries, or the verified queries of ModelFile.
	Auto bool
	// MoreTargets are read like Target when Auto is on: the other semantic
	// views a Cortex Agent's Analyst tools use.
	MoreTargets []Target
	// FiscalStart is the first month of the fiscal year in the target view.
	FiscalStart int
	Views       []ViewRef // more semantic views named by hand
	// ModelFile is a local copy of the target's stage YAML file, for its
	// verified queries.
	ModelFile string
	Tables    []string // DB.SCHEMA.TABLE, or DB.SCHEMA for every table in it
	TableMax  int
}

// ViewRef is a semantic view named in the config.
type ViewRef struct {
	Name        string
	FiscalStart int
}

// Session holds what's been read from one account.
type Session struct {
	C *Client
	S Settings

	mu        sync.Mutex
	built     bool
	srcs      []model.TruthSource
	views     map[string]*viewState // by upper-case name
	byMeas    map[string]*sfsql.View
	numeric   map[string]bool
	scalars   map[string]bool
	examples  []model.ExampleQuery
	spokenSet bool
}

type viewState struct {
	ref   ViewRef
	once  sync.Once
	model *Model
	info  *ViewInfo
	err   error
	// preset is a semantic model file read from disk; it's queried through
	// its base tables, not a semantic view.
	preset *Model
}

func (s *Session) init() {
	if s.views == nil {
		s.views, s.byMeas, s.numeric, s.scalars = map[string]*viewState{}, map[string]*sfsql.View{}, map[string]bool{}, map[string]bool{}
	}
}

// NothingToTest is returned when no source can be found.
type NothingToTest struct{ Target Target }

func (e *NothingToTest) Error() string {
	if e.Target.File != "" {
		return "a semantic model file on a stage can't be read here, so there's nothing to test. " +
			"Set agent.model_file to a local copy of it, or name tables: DB.SCHEMA"
	}
	return "there's nothing to test: name a semantic view or tables in sources:"
}

// Build finds the sources: the target view's verified queries and
// metrics when auto is on, then the ones named by hand.
func (s *Session) Build(ctx context.Context) ([]model.TruthSource, error) {
	s.mu.Lock()
	if s.built {
		defer s.mu.Unlock()
		return s.srcs, nil
	}
	s.init()
	s.mu.Unlock()

	var out []model.TruthSource
	seen := map[string]bool{}
	addView := func(ref ViewRef) {
		k := strings.ToUpper(ref.Name)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, s.viewSource(ref))
	}
	if s.S.Auto {
		for i, t := range append([]Target{s.S.Target}, s.S.MoreTargets...) {
			modelFile := ""
			if i == 0 {
				modelFile = s.S.ModelFile
			}
			switch {
			case t.View != "":
				ref := ViewRef{Name: t.View, FiscalStart: s.S.FiscalStart}
				for _, v := range s.S.Views {
					if strings.EqualFold(v.Name, t.View) && v.FiscalStart > 0 {
						ref.FiscalStart = v.FiscalStart
					}
				}
				st := s.state(ref)
				m, _, err := s.readView(ctx, st)
				if err != nil {
					return nil, err
				}
				if ex := m.Examples(); len(ex) > 0 {
					out = append(out, s.examplesSource("verified-queries:"+t.View, ex))
				}
				addView(ref)
			case modelFile != "":
				b, err := os.ReadFile(modelFile)
				if err != nil {
					return nil, fmt.Errorf("can't read agent.model_file: %w", err)
				}
				m, err := ParseModel(string(b))
				if err != nil {
					return nil, err
				}
				if ex := m.Examples(); len(ex) > 0 {
					out = append(out, s.examplesSource("verified-queries:"+t.File, ex))
				}
				st := s.state(ViewRef{Name: t.File, FiscalStart: s.S.FiscalStart})
				s.mu.Lock()
				st.preset = m
				s.mu.Unlock()
				seen[strings.ToUpper(t.File)] = true
				out = append(out, s.viewSource(st.ref))
			}
		}
	}
	for _, v := range s.S.Views {
		addView(v)
	}
	seenTable := map[string]bool{}
	for _, t := range s.S.Tables {
		if !seenTable[strings.ToUpper(t)] {
			seenTable[strings.ToUpper(t)] = true
			out = append(out, s.tableSource(t))
		}
	}
	if len(out) == 0 {
		return nil, &NothingToTest{Target: s.S.Target}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.srcs, s.built = out, true
	return out, nil
}

func (s *Session) examplesSource(label string, ex []model.ExampleQuery) model.TruthSource {
	s.mu.Lock()
	s.examples = append(s.examples, ex...)
	s.mu.Unlock()
	name := strings.TrimPrefix(label, "verified-queries:")
	return &sources.Examples{KindName: "cortex-verified", Label: label,
		Read: func(context.Context) (*model.Catalog, error) { return &model.Catalog{Name: name, Examples: ex}, nil }}
}

func (s *Session) state(ref ViewRef) *viewState {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	k := strings.ToUpper(ref.Name)
	if st, ok := s.views[k]; ok {
		if ref.FiscalStart > 0 {
			st.ref.FiscalStart = ref.FiscalStart
		}
		return st
	}
	st := &viewState{ref: ref}
	s.views[k] = st
	return st
}

func (s *Session) viewSource(ref ViewRef) model.TruthSource {
	st := s.state(ref)
	kind := "semantic-view"
	if strings.HasPrefix(ref.Name, "@") {
		kind = "semantic-model"
	}
	return &viewSource{Model: &sources.Model{KindName: kind, Label: kind + ":" + ref.Name,
		Read: func(ctx context.Context) (*model.Catalog, error) {
			s.readAllViews(ctx)
			if st.err != nil {
				return nil, st.err
			}
			return st.info.Catalog, nil
		}}, view: ref.Name}
}

// viewSource is a semantic view. Its tests say which view they're from.
type viewSource struct {
	*sources.Model
	view string
}

// Tests writes the view's questions and notes the view on each.
func (v *viewSource) Tests(ctx context.Context, cat *model.Catalog, opt model.GenOptions) ([]model.Test, error) {
	tests, err := v.Model.Tests(ctx, cat, opt)
	for i := range tests {
		if tests[i].Notes == "" {
			tests[i].Notes = "semantic view " + v.view
		}
	}
	return tests, err
}

// readAllViews reads every semantic view, then names the view in questions
// about a metric that more than one view has.
func (s *Session) readAllViews(ctx context.Context) {
	s.mu.Lock()
	all := make([]*viewState, 0, len(s.views))
	for _, st := range s.views {
		all = append(all, st)
	}
	s.mu.Unlock()
	for _, st := range all {
		_, _, _ = s.readView(ctx, st)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.spokenSet {
		return
	}
	s.spokenSet = true
	count := map[string]int{}
	for _, st := range all {
		if st.info != nil {
			for _, m := range st.info.Catalog.Measures {
				count[strings.ToLower(m.Name)]++
			}
		}
	}
	for _, st := range all {
		if st.info == nil {
			continue
		}
		ms := st.info.Catalog.Measures
		for i, m := range ms {
			if count[strings.ToLower(m.Name)] > 1 {
				ms[i].Spoken = gen.Spoken(model.Measure{Name: m.Name}) + " (" + strings.ToLower(lastPart(st.ref.Name)) + ")"
			}
		}
	}
}

// readView reads a semantic view's YAML and the range of its dates.
func (s *Session) readView(ctx context.Context, st *viewState) (*Model, *ViewInfo, error) {
	st.once.Do(func() {
		if st.preset != nil {
			s.readModelFile(ctx, st)
			return
		}
		t, err := s.C.Execute(ctx, "SELECT SYSTEM$READ_YAML_FROM_SEMANTIC_VIEW("+sfsql.Literal(st.ref.Name)+") AS y")
		if err != nil {
			st.err = fmt.Errorf("can't read semantic view %s: %w", st.ref.Name, err)
			return
		}
		if len(t.Rows) == 0 || len(t.Rows[0]) == 0 || t.Rows[0][0].Text == "" {
			st.err = fmt.Errorf("semantic view %s gave no definition", st.ref.Name)
			return
		}
		m, err := ParseModel(t.Rows[0][0].Text)
		if err != nil {
			st.err = fmt.Errorf("%s: %w", st.ref.Name, err)
			return
		}
		st.model = m
		info, err := SemanticView(st.ref.Name, m, st.ref.FiscalStart)
		if err != nil {
			st.err = err
			return
		}
		s.mu.Lock()
		for _, ms := range info.Catalog.Measures {
			if _, taken := s.byMeas[ms.Name]; !taken {
				s.byMeas[ms.Name] = info.View
			}
		}
		s.mu.Unlock()
		if cal := info.Catalog.Calendar; cal != nil {
			if err := s.dateRange(ctx, info.View, cal); err != nil {
				cal.First, cal.Last = time.Time{}, time.Time{}
				info.Catalog.Calendar = nil
			}
		}
		st.info = info
	})
	return st.model, st.info, st.err
}

// readModelFile reads a semantic model file from disk, and the range of its
// dates from the base tables.
func (s *Session) readModelFile(ctx context.Context, st *viewState) {
	info, err := SemanticModel(st.ref.Name, st.preset, st.ref.FiscalStart)
	st.model = st.preset
	if err != nil {
		st.err = err
		return
	}
	s.mu.Lock()
	for _, ms := range info.Catalog.Measures {
		if _, taken := s.byMeas[ms.Name]; !taken {
			s.byMeas[ms.Name] = info.View
		}
	}
	s.mu.Unlock()
	if cal := info.Catalog.Calendar; cal != nil {
		if err := s.dateRange(ctx, info.View, cal); err != nil {
			info.Catalog.Calendar = nil
		}
	}
	st.info = info
}

func (s *Session) dateRange(ctx context.Context, v *sfsql.View, cal *model.Calendar) error {
	d := v.Refs[v.DateField]
	q := fmt.Sprintf("SELECT MIN(d) AS first, MAX(d) AS last\nFROM SEMANTIC_VIEW(\n  %s\n  DIMENSIONS %s AS d\n)", sfsql.Table(v.Name), d)
	if v.Plain != nil {
		q = v.Plain.Select(d.Table, fmt.Sprintf("MIN(%s) AS first, MAX(%s) AS last", d, d), "")
	}
	t, err := s.C.Execute(ctx, q)
	if err != nil {
		return err
	}
	if len(t.Rows) != 1 || len(t.Rows[0]) < 2 {
		return errors.New("no dates")
	}
	first, err1 := parseDate(t.Rows[0][0].Text)
	last, err2 := parseDate(t.Rows[0][1].Text)
	if err1 != nil || err2 != nil {
		return errors.New("can't read the dates")
	}
	cal.First, cal.Last = first, last
	return nil
}

func parseDate(s string) (time.Time, error) {
	for _, l := range []string{"2006-01-02", "2006-01-02 15:04:05", time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("not a date: %q", s)
}

func (s *Session) tableSource(name string) model.TruthSource {
	return &sources.Tables{KindName: "snowflake-tables", Label: "table:" + name, Max: s.S.TableMax,
		Read: func(ctx context.Context) (*model.Catalog, error) {
			tables, err := s.readTables(ctx, name)
			if err != nil {
				return nil, err
			}
			return &model.Catalog{Name: name, Tables: tables}, nil
		}}
}

// stored is how Snowflake stores a name from the config: bare names in
// upper case, quoted ones as written.
func stored(p string) string {
	if strings.HasPrefix(p, `"`) {
		return sfsql.Unquote(p)
	}
	return strings.ToUpper(p)
}

// readTables reads one table, or every table in a schema (up to 20), from
// the database's INFORMATION_SCHEMA.
func (s *Session) readTables(ctx context.Context, name string) ([]model.Table, error) {
	parts := sfsql.SplitName(name)
	if len(parts) != 2 && len(parts) != 3 {
		return nil, fmt.Errorf("%s should be DB.SCHEMA or DB.SCHEMA.TABLE", name)
	}
	db, schema := stored(parts[0]), stored(parts[1])
	q := fmt.Sprintf("SELECT table_name, column_name, data_type\nFROM %s.INFORMATION_SCHEMA.COLUMNS\nWHERE table_schema = %s",
		sfsql.Exact(db), sfsql.Literal(schema))
	if len(parts) == 3 {
		q += "\n  AND table_name = " + sfsql.Literal(stored(parts[2]))
	}
	q += "\nORDER BY table_name, ordinal_position"
	t, err := s.C.Execute(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("can't read the columns of %s: %w", name, err)
	}
	var out []model.Table
	index := map[string]int{}
	for _, r := range t.Rows {
		if len(r) < 3 {
			continue
		}
		tn, cn, typ := r[0].Text, r[1].Text, strings.ToUpper(r[2].Text)
		i, ok := index[tn]
		if !ok {
			if len(out) == 20 {
				continue
			}
			full := sfsql.Exact(db) + "." + sfsql.Exact(schema) + "." + sfsql.Exact(tn)
			out = append(out, model.Table{Name: full})
			i = len(out) - 1
			index[tn] = i
		}
		num := isNumberType(typ)
		out[i].Columns = append(out[i].Columns, model.Column{Name: cn, Numeric: num, Key: looksLikeKey(cn)})
		if num {
			s.mu.Lock()
			s.numeric[out[i].Name+"["+cn+"]"] = true
			s.mu.Unlock()
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("found no tables in %s. Check the name, and that your role has USAGE on the database and schema and SELECT on the tables", name)
	}
	return out, nil
}

// Views lists the semantic views in use, for doctor.
func (s *Session) Views() []ViewRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ViewRef
	for _, st := range s.views {
		out = append(out, st.ref)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ReadView reads one semantic view, for doctor.
func (s *Session) ReadView(ctx context.Context, name string) (*Model, *ViewInfo, error) {
	return s.readView(ctx, s.state(ViewRef{Name: name}))
}

// Engine runs Snowflake SQL on the warehouse.
func (s *Session) Engine() *SQLEngine { return &SQLEngine{s: s} }

// SQLEngine compiles and runs queries on the warehouse.
type SQLEngine struct{ s *Session }

// Dialect names the query language.
func (e *SQLEngine) Dialect() string { return "snowflake-sql" }

// Compile writes a query for a semantic view or a table.
func (e *SQLEngine) Compile(q model.Query) (string, error) {
	s := e.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	views := map[string]*sfsql.View{}
	for k, st := range s.views {
		if st.info != nil {
			views[k] = st.info.View
		}
	}
	text, err := sfsql.Compile(q, sfsql.Options{Views: views, MeasureView: s.byMeas, Numeric: s.numeric})
	if err == nil && sfsql.IsScalar(text) {
		s.scalars[text] = true
	}
	return text, err
}

// Execute runs one statement.
func (e *SQLEngine) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	return e.s.C.Execute(ctx, text)
}

// BatchSize is how many one-number queries go in one statement.
const BatchSize = 25

// ExecuteBatch runs one-number queries 25 at a time as scalar subqueries of
// one SELECT. When a batch fails, its queries run one by one, so one bad
// query doesn't take the others with it.
func (e *SQLEngine) ExecuteBatch(ctx context.Context, texts []string) ([]*model.ResultTable, []error) {
	res := make([]*model.ResultTable, len(texts))
	errs := make([]error, len(texts))
	var group []int
	flush := func() {
		defer func() { group = nil }()
		if len(group) == 1 {
			res[group[0]], errs[group[0]] = e.Execute(ctx, texts[group[0]])
			return
		}
		qs := make([]string, len(group))
		for k, i := range group {
			qs[k] = texts[i]
		}
		t, err := e.Execute(ctx, sfsql.Batch(qs))
		if err == nil && len(t.Rows) == 1 && len(t.Rows[0]) == len(group) {
			for k, i := range group {
				res[i] = &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{t.Rows[0][k]}}}
			}
			return
		}
		for _, i := range group {
			if ctx.Err() != nil {
				errs[i] = ctx.Err()
				continue
			}
			res[i], errs[i] = e.Execute(ctx, texts[i])
		}
	}
	for i, text := range texts {
		e.s.mu.Lock()
		scalar := e.s.scalars[text]
		e.s.mu.Unlock()
		if !scalar {
			res[i], errs[i] = e.Execute(ctx, text)
			continue
		}
		group = append(group, i)
		if len(group) == BatchSize {
			flush()
		}
	}
	if len(group) > 0 {
		flush()
	}
	return res, errs
}

// SampleValues returns up to n values of a dimension: on a semantic view,
// the ones with the highest value of its first metric.
func (e *SQLEngine) SampleValues(ctx context.Context, dim model.Dimension, n int) ([]string, error) {
	s := e.s
	s.mu.Lock()
	st := s.views[strings.ToUpper(dim.Table)]
	s.mu.Unlock()
	var q string
	if st != nil && st.info != nil && len(st.info.Catalog.Measures) > 0 {
		v := st.info.View
		q = fmt.Sprintf("SELECT v\nFROM SEMANTIC_VIEW(\n  %s\n  DIMENSIONS %s AS v\n  METRICS %s AS m\n)\nWHERE v IS NOT NULL\nORDER BY m DESC NULLS LAST\nLIMIT %d",
			sfsql.Table(v.Name), v.Refs[dim.Column], v.Refs[st.info.Catalog.Measures[0].Name], n)
	} else if st != nil && st.info != nil && st.info.View.Plain != nil {
		d := st.info.View.Refs[dim.Column]
		q = st.info.View.Plain.Select(d.Table, "DISTINCT "+d.String()+" AS v", fmt.Sprintf("WHERE %s IS NOT NULL\nLIMIT %d", d, n))
	} else {
		col := sfsql.Exact(dim.Column)
		q = fmt.Sprintf("SELECT DISTINCT %s AS v\nFROM %s\nWHERE %s IS NOT NULL\nLIMIT %d", col, dim.Table, col, n)
	}
	t, err := e.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range t.Rows {
		if len(r) > 0 && r[0].Text != "" {
			out = append(out, r[0].Text)
		}
	}
	return out, nil
}

// Explain names the cause of a failed test from Analyst's SQL and the
// right query, looking inside metric definitions.
func (s *Session) Explain(t model.Test, r model.Result) score.Cause {
	exprs := map[string]string{}
	own := strings.ToUpper(strings.TrimPrefix(strings.TrimPrefix(t.Source, "semantic-view:"), "semantic-model:"))
	s.mu.Lock()
	for k, st := range s.views {
		if st.info != nil && k != own {
			for _, m := range st.info.Catalog.Measures {
				exprs[m.Name] = m.Expression
			}
		}
	}
	if st := s.views[own]; st != nil && st.info != nil {
		for _, m := range st.info.Catalog.Measures {
			exprs[m.Name] = m.Expression
		}
	}
	s.mu.Unlock()
	return score.ExplainFailure(t, t.QueryText, r, exprs)
}

// Agent returns the client for Cortex Analyst.
func (s *Session) Agent() *Agent {
	info := model.AgentInfo{Kind: "cortex", Name: s.S.Target.String(), Platform: "Snowflake Cortex Analyst", Location: s.C.Host}
	s.mu.Lock()
	for _, src := range s.srcs {
		if n, ok := src.(interface{ Name() string }); ok {
			info.Sources = append(info.Sources, n.Name())
		}
	}
	info.Examples = append(info.Examples, s.examples...)
	s.mu.Unlock()
	return &Agent{C: s.C, Target: s.S.Target, Info: info}
}

// Agent asks Cortex Analyst one question at a time, then runs the SQL it
// wrote on the warehouse to get the answer, as an app built on Analyst
// does.
type Agent struct {
	C      *Client
	Target Target
	Info   model.AgentInfo
}

// Describe says what the agent is.
func (a *Agent) Describe(context.Context) (*model.AgentInfo, error) { return &a.Info, nil }

// Ask asks one question with no earlier turns.
func (a *Agent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	ans, err := a.C.Ask(ctx, a.Target, question)
	if err != nil {
		return nil, err
	}
	r := &model.Reply{Text: ans.Text, Query: ans.SQL, Dialect: "snowflake-sql"}
	if ans.SQL == "" {
		if r.Text == "" {
			r.Text = "Cortex Analyst wrote no SQL for this question."
		}
		if len(ans.Suggestions) > 0 {
			r.Text += "\n\nIt suggested:\n- " + strings.Join(ans.Suggestions, "\n- ")
		}
		return r, nil
	}
	return a.C.answerWithSQL(ctx, r, ans.SQL)
}

// answerWithSQL runs SQL an agent wrote but didn't run, as an app built on
// it would, and adds the result to the reply. Only one SELECT or WITH
// query is run, with the tester's role.
func (c *Client) answerWithSQL(ctx context.Context, r *model.Reply, sql string) (*model.Reply, error) {
	if !readOnly(sql) {
		r.Text = strings.TrimSpace(r.Text + "\n\nThe SQL it wrote isn't a SELECT, so Countermark didn't run it.")
		return r, nil
	}
	t, err := c.Execute(ctx, sql)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var se *SQLError
		if errors.As(err, &se) {
			r.Text = strings.TrimSpace(r.Text + "\n\nThe SQL it wrote didn't run in Snowflake.")
			return r, nil
		}
		return nil, err
	}
	r.Rows = t
	if len(t.Rows) != 1 {
		r.Text = strings.TrimSpace(r.Text + "\n\n" + render(t, 10))
	}
	return r, nil
}

// readOnly reports whether SQL is one query: it starts with SELECT or
// WITH and has no second statement. Countermark runs Analyst's SQL with the
// tester's role, so it runs nothing else.
func readOnly(sql string) bool {
	s := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(sql), ";"))
	for strings.HasPrefix(s, "--") || strings.HasPrefix(s, "/*") {
		if strings.HasPrefix(s, "--") {
			i := strings.Index(s, "\n")
			if i < 0 {
				return false
			}
			s = strings.TrimSpace(s[i+1:])
		} else {
			i := strings.Index(s, "*/")
			if i < 0 {
				return false
			}
			s = strings.TrimSpace(s[i+2:])
		}
	}
	u := strings.ToUpper(s)
	if !strings.HasPrefix(u, "SELECT") && !strings.HasPrefix(u, "WITH") {
		return false
	}
	return !strings.Contains(stripStrings(s), ";")
}

// stripStrings blanks out quoted text, so a ; inside a literal doesn't count.
func stripStrings(s string) string {
	var b strings.Builder
	in := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case in != 0:
			if c == in {
				in = 0
			}
		case c == '\'' || c == '"':
			in = c
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// render writes the first rows of a result as plain lines.
func render(t *model.ResultTable, n int) string {
	var b strings.Builder
	b.WriteString(strings.Join(t.Columns, " | "))
	for i, row := range t.Rows {
		if i == n {
			fmt.Fprintf(&b, "\n(%d more rows)", len(t.Rows)-n)
			break
		}
		cells := make([]string, len(row))
		for j, v := range row {
			if v.Num != nil {
				cells[j] = model.FormatPlain(*v.Num)
			} else {
				cells[j] = v.Text
			}
		}
		b.WriteString("\n" + strings.Join(cells, " | "))
	}
	return b.String()
}
