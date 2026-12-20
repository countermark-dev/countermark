// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/engines/dbsql"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/sources"
)

// Settings say what to test.
type Settings struct {
	Space     string // ID or title
	Warehouse string // empty means the space's own
	// Auto reads the space's setup: its example SQL, benchmarks, metric
	// views and tables. It needs CAN EDIT on the space.
	Auto        bool
	MetricViews []ViewRef
	Tables      []string // catalog.schema.table, or catalog.schema for every table in it
	TableMax    int
	// Dashboards are AI/BI dashboards whose widgets become questions.
	Dashboards []DashboardRef
}

// ViewRef is a metric view named in the config.
type ViewRef struct {
	Name        string
	FiscalStart int
}

// Session holds what's been read from one workspace.
type Session struct {
	C *Client
	S Settings

	mu       sync.Mutex
	space    *Space
	setup    *Setup
	setupErr error
	built    bool
	srcs     []model.TruthSource
	denied   bool
	views    map[string]*viewState // by lower-case name
	byMeas   map[string]*dbsql.View
	numeric  map[string]bool
	tables   []string
	scalars  map[string]bool
	dashes   []*DashSource
	// spokenSet is true once shared measure names have been qualified.
	spokenSet bool
}

type viewState struct {
	ref  ViewRef
	once sync.Once
	cat  *model.Catalog
	view *dbsql.View
	err  error
}

// SpaceInfo finds the space.
func (s *Session) SpaceInfo(ctx context.Context) (*Space, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spaceLocked(ctx)
}

func (s *Session) spaceLocked(ctx context.Context) (*Space, error) {
	if s.space != nil {
		return s.space, nil
	}
	sp, err := s.C.FindSpace(ctx, s.S.Space)
	if err != nil {
		return nil, err
	}
	s.space = sp
	return sp, nil
}

// SetupDenied is returned when the space's setup can't be read and no
// sources are named by hand.
type SetupDenied struct{ Space string }

func (e *SetupDenied) Error() string {
	return fmt.Sprintf("can't read the setup of Genie space %q: that needs CAN EDIT on the space. "+
		"Name its sources by hand: --source metric_view=catalog.schema.view --source tables=catalog.schema", e.Space)
}

// Setup reads the space's serialized setup (example SQL, metric views,
// tables). It needs CAN EDIT.
func (s *Session) Setup(ctx context.Context) (*Setup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setupLocked(ctx)
}

func (s *Session) setupLocked(ctx context.Context) (*Setup, error) {
	if s.setup != nil || s.setupErr != nil {
		return s.setup, s.setupErr
	}
	sp, err := s.spaceLocked(ctx)
	if err != nil {
		return nil, err
	}
	full, err := s.C.Space(ctx, sp.ID, true)
	if err == nil && full.Serialized == "" {
		err = &APIError{Status: 403, Code: "PERMISSION_DENIED", Message: "the space's setup came back empty"}
	}
	if err != nil {
		s.setupErr = err
		return nil, err
	}
	s.setup, s.setupErr = ParseSetup(full.Serialized)
	return s.setup, s.setupErr
}

// WarehouseID is the warehouse queries run on.
func (s *Session) WarehouseID(ctx context.Context) (string, error) {
	if s.S.Warehouse != "" {
		return s.S.Warehouse, nil
	}
	sp, err := s.SpaceInfo(ctx)
	if err != nil {
		return "", err
	}
	if sp.WarehouseID == "" {
		return "", errors.New("the space names no SQL warehouse. Set agent.warehouse")
	}
	return sp.WarehouseID, nil
}

// Build finds the sources: the space's setup when auto is on and readable,
// then the ones named by hand.
func (s *Session) Build(ctx context.Context) ([]model.TruthSource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.built {
		return s.srcs, nil
	}
	if s.views == nil {
		s.views, s.byMeas, s.numeric, s.scalars = map[string]*viewState{}, map[string]*dbsql.View{}, map[string]bool{}, map[string]bool{}
	}
	// Only auto reads the space. Sources named by hand don't need one, and an
	// agent you built, with Databricks for the right answers, has none.
	var sp *Space
	if s.S.Auto {
		var err error
		if sp, err = s.spaceLocked(ctx); err != nil {
			return nil, err
		}
	}
	var out, tables []model.TruthSource
	denied := false
	seenTable := map[string]bool{}
	addTable := func(name string) {
		if seenTable[strings.ToLower(name)] {
			return
		}
		seenTable[strings.ToLower(name)] = true
		tables = append(tables, s.tableSource(name))
	}
	if s.S.Auto {
		st, err := s.setupLocked(ctx)
		switch {
		case err != nil && Denied(err):
			denied = true
		case err != nil:
			return nil, err
		default:
			if ex, _ := st.Examples(); len(ex) > 0 {
				out = append(out, &sources.Examples{KindName: "genie-examples", Label: "example-sql:" + sp.Title,
					Read: func(ctx context.Context) (*model.Catalog, error) {
						return &model.Catalog{Name: sp.Title, Examples: ex}, nil
					}})
			}
			for _, mv := range st.DataSources.MetricViews {
				if src := s.viewSource(ViewRef{Name: mv.Identifier}); src != nil {
					out = append(out, src)
				}
			}
			// Spaces saved in the newer setup format list metric views
			// under tables too, so each table is checked for what it is.
			for _, t := range st.DataSources.Tables {
				if s.isMetricView(ctx, sp, t.Identifier) {
					if src := s.viewSource(ViewRef{Name: t.Identifier}); src != nil {
						out = append(out, src)
					}
					continue
				}
				addTable(t.Identifier)
			}
		}
	}
	for _, v := range s.S.MetricViews {
		if st, ok := s.views[strings.ToLower(v.Name)]; ok {
			if v.FiscalStart > 0 {
				st.ref.FiscalStart = v.FiscalStart
			}
			continue
		}
		out = append(out, s.viewSource(v))
	}
	for _, t := range s.S.Tables {
		addTable(t)
	}
	out = append(out, tables...)
	for _, ref := range s.S.Dashboards {
		d := &DashSource{s: s, ref: ref}
		s.dashes = append(s.dashes, d)
		out = append(out, d)
	}
	if denied && len(out) == 0 {
		return nil, &SetupDenied{Space: sp.Title}
	}
	s.denied = denied
	s.srcs, s.built = out, true
	return out, nil
}

// isMetricView says whether a table a space lists is a metric view. When it
// can't tell, it says no, and the table is read as a table, as before.
func (s *Session) isMetricView(ctx context.Context, sp *Space, name string) bool {
	if _, ok := s.views[strings.ToLower(name)]; ok {
		return true
	}
	wh := s.S.Warehouse
	if wh == "" {
		wh = sp.WarehouseID
	}
	if wh == "" {
		return false
	}
	info, err := s.C.Describe(ctx, wh, name)
	return err == nil && info.Type == "METRIC_VIEW"
}

func (s *Session) viewSource(ref ViewRef) model.TruthSource {
	st := &viewState{ref: ref}
	s.views[strings.ToLower(ref.Name)] = st
	return &viewSource{Model: &sources.Model{KindName: "metric-view", Label: "metric-view:" + ref.Name,
		Read: func(ctx context.Context) (*model.Catalog, error) {
			s.readAllViews(ctx)
			return st.cat, st.err
		}}, view: ref.Name}
}

// viewSource is a metric view. Its tests say which view they're from.
type viewSource struct {
	*sources.Model
	view string
}

// Tests writes the view's questions and notes the view on each.
func (v *viewSource) Tests(ctx context.Context, cat *model.Catalog, opt model.GenOptions) ([]model.Test, error) {
	tests, err := v.Model.Tests(ctx, cat, opt)
	for i := range tests {
		if tests[i].Notes == "" {
			tests[i].Notes = "metric view " + v.view
		}
	}
	return tests, err
}

// readAllViews reads every metric view, then names the view in questions
// about a measure that more than one view has, so "Revenue" in two views
// makes two different questions.
func (s *Session) readAllViews(ctx context.Context) {
	s.mu.Lock()
	all := make([]*viewState, 0, len(s.views))
	for _, st := range s.views {
		all = append(all, st)
	}
	s.mu.Unlock()
	for _, st := range all {
		_, _ = s.readView(ctx, st)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.spokenSet {
		return
	}
	s.spokenSet = true
	count := map[string]int{}
	for _, st := range all {
		if st.cat != nil {
			for _, m := range st.cat.Measures {
				count[strings.ToLower(m.Name)]++
			}
		}
	}
	for _, st := range all {
		if st.cat == nil {
			continue
		}
		for i, m := range st.cat.Measures {
			if count[strings.ToLower(m.Name)] > 1 {
				st.cat.Measures[i].Spoken = gen.Spoken(model.Measure{Name: m.Name}) + " (" + lastPart(st.ref.Name) + ")"
			}
		}
	}
}

// readView reads a metric view's definition and the range of its dates.
func (s *Session) readView(ctx context.Context, st *viewState) (*model.Catalog, error) {
	st.once.Do(func() {
		wh, err := s.WarehouseID(ctx)
		if err != nil {
			st.err = err
			return
		}
		info, err := s.C.Describe(ctx, wh, st.ref.Name)
		if err != nil {
			st.err = fmt.Errorf("can't read metric view %s: %w", st.ref.Name, err)
			return
		}
		cat, view, err := MetricView(st.ref.Name, info, st.ref.FiscalStart)
		if err != nil {
			st.err = err
			return
		}
		s.mu.Lock()
		for _, m := range cat.Measures {
			if _, taken := s.byMeas[m.Name]; !taken {
				s.byMeas[m.Name] = view
			}
		}
		s.mu.Unlock()
		if cal := cat.Calendar; cal != nil {
			if err := s.dateRange(ctx, wh, view, cat.Measures[0].Name, cal); err != nil {
				cat.Calendar = nil
			}
		}
		st.cat, st.view = cat, view
	})
	return st.cat, st.err
}

func (s *Session) dateRange(ctx context.Context, wh string, v *dbsql.View, measure string, cal *model.Calendar) error {
	d := dbsql.Ident(v.DateField)
	q := fmt.Sprintf("SELECT MIN(d) AS first, MAX(d) AS last\nFROM (\n  SELECT %s AS d, MEASURE(%s) AS m\n  FROM %s\n  GROUP BY ALL\n)",
		d, dbsql.Ident(measure), dbsql.Table(v.Name))
	t, err := s.C.Execute(ctx, wh, q)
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
	for _, l := range []string{"2006-01-02", time.RFC3339Nano, "2006-01-02T15:04:05.000Z", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("not a date: %q", s)
}

func (s *Session) tableSource(name string) model.TruthSource {
	return &sources.Tables{KindName: "databricks-tables", Label: "table:" + name, Max: s.S.TableMax,
		Read: func(ctx context.Context) (*model.Catalog, error) {
			tables, err := s.readTables(ctx, name)
			if err != nil {
				return nil, err
			}
			return &model.Catalog{Name: name, Tables: tables}, nil
		}}
}

// readTables reads one table, or every table in a schema (up to 20).
func (s *Session) readTables(ctx context.Context, name string) ([]model.Table, error) {
	wh, err := s.WarehouseID(ctx)
	if err != nil {
		return nil, err
	}
	names := []string{name}
	if len(dbsql.SplitName(name)) == 2 {
		t, err := s.C.Execute(ctx, wh, "SHOW TABLES IN "+dbsql.Table(name))
		if err != nil {
			return nil, fmt.Errorf("can't list the tables in %s: %w", name, err)
		}
		names = nil
		col := columnIndex(t, "tableName", 1)
		for _, r := range t.Rows {
			if col < len(r) && r[col].Text != "" {
				names = append(names, name+"."+r[col].Text)
			}
		}
		sort.Strings(names)
		if len(names) > 20 {
			names = names[:20]
		}
	}
	var out []model.Table
	for _, n := range names {
		info, err := s.C.Describe(ctx, wh, n)
		if err != nil {
			return nil, fmt.Errorf("can't read table %s: %w", n, err)
		}
		if info.Type == "METRIC_VIEW" {
			continue
		}
		t := model.Table{Name: n}
		for _, c := range info.Columns {
			num := isNumericType(strings.ToUpper(c.Type.Name)) || c.Type.Name == "integer" || c.Type.Name == "bigint" ||
				c.Type.Name == "smallint" || c.Type.Name == "tinyint"
			t.Columns = append(t.Columns, model.Column{Name: c.Name, Numeric: num, Key: looksLikeKey(c.Name)})
			if num {
				s.mu.Lock()
				s.numeric[n+"["+c.Name+"]"] = true
				s.mu.Unlock()
			}
		}
		out = append(out, t)
	}
	s.mu.Lock()
	s.tables = append(s.tables, names...)
	s.mu.Unlock()
	return out, nil
}

func columnIndex(t *model.ResultTable, name string, def int) int {
	for i, c := range t.Columns {
		if strings.EqualFold(c, name) {
			return i
		}
	}
	return def
}

// Views lists the metric views in use, for doctor.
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

// ReadView reads one metric view, for doctor.
func (s *Session) ReadView(ctx context.Context, name string) (*model.Catalog, error) {
	s.mu.Lock()
	st := s.views[strings.ToLower(name)]
	s.mu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("%s isn't a source", name)
	}
	return s.readView(ctx, st)
}

// Denied says whether the space's setup couldn't be read.
func (s *Session) Denied() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.denied
}

// Engine runs Databricks SQL on the warehouse.
func (s *Session) Engine() *SQLEngine { return &SQLEngine{s: s} }

// SQLEngine compiles and runs queries on the SQL warehouse.
type SQLEngine struct{ s *Session }

// Dialect names the query language.
func (e *SQLEngine) Dialect() string { return "databricks-sql" }

// Compile writes a query for a metric view or a table.
func (e *SQLEngine) Compile(q model.Query) (string, error) {
	s := e.s
	s.mu.Lock()
	views := map[string]*dbsql.View{}
	for k, st := range s.views {
		if st.view != nil {
			views[k] = st.view
		}
	}
	opt := dbsql.Options{Views: views, MeasureView: s.byMeas, Numeric: s.numeric}
	text, err := dbsql.Compile(q, opt)
	if err == nil && dbsql.IsScalar(text) && s.scalars != nil {
		s.scalars[text] = true
	}
	s.mu.Unlock()
	return text, err
}

// Execute runs one statement.
func (e *SQLEngine) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	wh, err := e.s.WarehouseID(ctx)
	if err != nil {
		return nil, err
	}
	return e.s.C.Execute(ctx, wh, text)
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
		t, err := e.Execute(ctx, dbsql.Batch(qs))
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

// SampleValues returns up to n values of a dimension: on a metric view, the
// ones with the highest value of its first measure.
func (e *SQLEngine) SampleValues(ctx context.Context, dim model.Dimension, n int) ([]string, error) {
	s := e.s
	s.mu.Lock()
	st := s.views[strings.ToLower(dim.Table)]
	s.mu.Unlock()
	col := dbsql.Ident(dim.Column)
	var q string
	if st != nil && st.cat != nil && len(st.cat.Measures) > 0 {
		q = fmt.Sprintf("SELECT %s AS v, MEASURE(%s) AS m\nFROM %s\nWHERE %s IS NOT NULL\nGROUP BY ALL\nORDER BY m DESC\nLIMIT %d",
			col, dbsql.Ident(st.cat.Measures[0].Name), dbsql.Table(dim.Table), col, n)
	} else {
		q = fmt.Sprintf("SELECT DISTINCT %s AS v\nFROM %s\nWHERE %s IS NOT NULL\nLIMIT %d", col, dbsql.Table(dim.Table), col, n)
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

// Explain names the cause of a failed test from Genie's SQL and the right
// query, looking inside measure definitions.
func (s *Session) Explain(t model.Test, r model.Result) score.Cause {
	exprs := map[string]string{}
	own := strings.ToLower(strings.TrimPrefix(t.Source, "metric-view:"))
	s.mu.Lock()
	// The test's own view first, so a shared measure name means its measure.
	for k, st := range s.views {
		if st.cat != nil && k != own {
			for _, m := range st.cat.Measures {
				exprs[m.Name] = m.Expression
			}
		}
	}
	if st := s.views[own]; st != nil && st.cat != nil {
		for _, m := range st.cat.Measures {
			exprs[m.Name] = m.Expression
		}
	}
	s.mu.Unlock()
	return score.ExplainFailure(t, t.QueryText, r, exprs)
}

// Agent returns the client for the space.
func (s *Session) Agent(ctx context.Context) (*Agent, error) {
	sp, err := s.SpaceInfo(ctx)
	if err != nil {
		return nil, err
	}
	info := model.AgentInfo{Kind: "genie", Name: sp.Title, Platform: "Databricks Genie", Location: s.C.Host}
	s.mu.Lock()
	for _, src := range s.srcs {
		if n, ok := src.(interface{ Name() string }); ok {
			info.Sources = append(info.Sources, n.Name())
		}
	}
	if s.setup != nil {
		info.Examples, _ = s.setup.Examples()
	}
	s.mu.Unlock()
	return &Agent{C: s.C, Space: sp.ID, Info: info}, nil
}

// Agent asks a Genie space, one new conversation per question.
type Agent struct {
	C     *Client
	Space string
	Info  model.AgentInfo
	// Options for each question; zero values use the docs' advice.
	Options AskOptions
	// Tries is how many times a rate-limited question is asked: 5 unless set.
	Tries int
}

// Describe says what the agent is.
func (a *Agent) Describe(context.Context) (*model.AgentInfo, error) { return &a.Info, nil }

// Ask asks one question in a new conversation. When Genie says it's rate
// limited, it waits and asks again, longer each time.
func (a *Agent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	tries := a.Tries
	if tries == 0 {
		tries = 5
	}
	wait := 10 * time.Second
	for i := 0; ; i++ {
		ans, err := a.C.Ask(ctx, a.Space, question, a.Options)
		var ge *GenieError
		if err != nil && errors.As(err, &ge) && ge.RateLimited() && i+1 < tries {
			if serr := a.C.sleep(ctx, wait); serr != nil {
				return nil, serr
			}
			wait = min(wait*2, 2*time.Minute)
			continue
		}
		if err != nil {
			return nil, err
		}
		return &model.Reply{Text: ans.Text, Query: ans.Query, Dialect: "databricks-sql", Rows: ans.Rows}, nil
	}
}
