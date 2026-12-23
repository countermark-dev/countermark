// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/retailcal"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/sources"
	"github.com/countermark-dev/countermark/internal/sources/file"
)

// The databases Countermark reads directly (SQL Server, Postgres, BigQuery,
// files, KQL) share one shape: measures listed in countermark.yaml give
// scored questions, and without them table mode asks about the tables.

// sqlSource is one database opened as engine: for an agent you built.
type sqlSource struct {
	name   string // engine name, like "sqlserver"
	label  string // "SQL Server"
	where  string // "server sales.database.windows.net, database Sales"
	engine *sqlm.Engine
	// signIn checks the sign-in, before the connection. Nil when the
	// sign-in happens as part of connecting (a password, a local file).
	signIn func(ctx context.Context) Check
	// explain fills in a failed check from an error: Code, Why and Fix.
	explain func(c *Check, err error)
	ping    string // a query that only checks the connection
	// connect, when set, checks the connection in place of ping.
	connect func(ctx context.Context) []Check
	close   func() error
	// read reads the catalog for discovery; nil where there's none.
	read dbread.Reader
	// session, when set, keeps a connection open for discovery's queries.
	session func(ctx context.Context) (func(), error)
}

// tableDefault caps table-mode questions when tables: has no max.
const tableDefault = 40

// openSQLSource reads the measures and the sources: list and builds the
// connection.
func openSQLSource(cfg *config.Config, s *sqlSource) (*Conn, error) {
	ms, err := sqlm.ParseMeasures(s.name, cfg.Agent.Settings["measures"])
	var se *sqlm.SettingError
	if errors.As(err, &se) {
		return nil, &config.Error{What: se.What, Fix: se.Fix}
	}
	if err != nil {
		return nil, err
	}
	s.engine.Measures = ms
	groups := sqlm.Groups(ms)

	var files []model.TruthSource
	auto := false
	var only []string
	max := tableDefault
	for _, src := range cfg.Sources {
		switch {
		case src.Kind == "file":
			files = append(files, file.New(src.File()))
		case src.Auto:
			auto = true
		case src.Kind == "tables":
			auto = true
			only = append(only, strings.TrimSpace(fmt.Sprint(src.Value)))
			if v, ok := src.Settings["max"]; ok {
				n, err := strconv.Atoi(fmt.Sprint(v))
				if err != nil || n < 1 {
					return nil, &config.Error{What: fmt.Sprintf("tables: %v has max %v", src.Value, v), Fix: "use a whole number of 1 or more"}
				}
				max = n
			}
		default:
			return nil, &config.Error{What: fmt.Sprintf("a %s source doesn't work with engine: %s", src.Kind, s.name),
				Fix: "use auto (the measures in countermark.yaml, or the tables when there are none), tables:, or a question file"}
		}
	}

	var srcs []model.TruthSource
	if auto && len(ms) > 0 {
		var once sync.Once
		var cats []*model.Catalog
		read := func(i int) sources.Discover {
			return func(ctx context.Context) (*model.Catalog, error) {
				once.Do(func() { cats = s.engine.Catalogs(ctx, groups) })
				return cats[i], nil
			}
		}
		for i, g := range groups {
			srcs = append(srcs, &sources.Model{KindName: s.name + "-measures", Label: s.name + ":" + groupLabel(g, groups), Read: read(i),
				GradeOf: g.Grade, Decorate: definitions(g)})
		}
	} else if auto {
		if only != nil {
			inner := s.engine.Tables
			s.engine.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) {
				ts, num, err := inner(ctx)
				return pickTables(ts, only), num, err
			}
		}
		srcs = append(srcs, &sources.Tables{KindName: s.name + "-tables", Label: "table:" + s.name, Max: max,
			Read: func(ctx context.Context) (*model.Catalog, error) { return s.engine.TableCatalog(ctx, s.label) }})
	}
	srcs = append(srcs, files...)
	if len(srcs) == 0 {
		return nil, &config.Error{What: "there are no sources", Fix: "add - auto under sources:"}
	}
	computed := s.label + " (the measures in countermark.yaml)"
	if len(ms) == 0 {
		computed = s.label + " (table mode)"
	}
	c := &Conn{
		Label:      s.label,
		Engine:     s.engine,
		ComputedBy: computed,
		Sources:    srcs,
		Close:      s.close,
		Doctor:     func(ctx context.Context) []Check { return sqlDoctor(ctx, s, groups, auto) },
	}
	if s.read != nil {
		c.Discovery = &Discovery{Engine: s.name, Label: s.label, Read: s.read, Run: s.engine.Execute, D: dbread.Of(s.engine.D), Measures: ms,
			Session: s.session}
		if len(ms) > 0 {
			read := s.read
			c.History = &History{Label: s.label, Measures: history.Measures(ms), Note: history.NoteFor(s.name), Source: history.SQL{
				ReadCatalog: func(ctx context.Context) (*discover.Catalog, error) { return read(ctx, s.engine.Execute) }}}
		}
	}
	return c, nil
}

// definitions adds each discovered measure's evidence to its tests, and its
// other definitions as candidate answers: an agent that gives one of them is
// ambiguous, not wrong.
func definitions(g *sqlm.Group) func([]model.Test) []model.Test {
	return func(ts []model.Test) []model.Test {
		byName := map[string]sqlm.Measure{}
		for _, m := range g.Measures {
			byName[m.Name] = m
		}
		for i := range ts {
			t := &ts[i]
			if t.Query == nil {
				continue
			}
			m, ok := byName[t.Query.Measure]
			if !ok {
				continue
			}
			t.Evidence = m.Evidence
			if m.Grade == model.GradeC {
				if why := unsettled(*t, m, g); why != "" {
					t.Notes = joinNote(t.Notes, "Not scored: "+why)
				} else {
					// One sensible query answers it: as sure as a
					// definition found in a view.
					t.Grade = model.GradeB
					t.Readings = len(m.Alts) > 0
				}
			}
			if t.Unit == model.UnitList || len(m.Alts) == 0 {
				continue
			}
			var alts []model.Alternate
			for k, a := range m.Alts {
				q := *t.Query
				q.Measure = m.Name + sqlm.AltSep + strconv.Itoa(k+1)
				alts = append(alts, model.Alternate{Cause: score.CauseDefinition, Agent: a.Label, Right: sqlm.Describe(m), Query: &q})
			}
			t.Alternates = append(alts, t.Alternates...)
		}
		return ts
	}
}

// simpleAgg is one aggregation over one column, or a row count, in SQL or
// KQL: SUM(amount), COUNT(DISTINCT id), avg(Price), count().
var simpleAgg = regexp.MustCompile(`(?i)^\s*(sum|count|avg|min|max|dcount)\s*\(\s*(distinct\s+)?[^(),]*\)\s*$`)

// unsettled says why a question on a measure found from the table's columns
// alone has more than one sensible query, or "" when it has exactly one:
// one table (its own date parts count as the same table), one aggregation
// over one column, and only the filters the question names.
func unsettled(t model.Test, m sqlm.Measure, g *sqlm.Group) string {
	switch t.Kind {
	case "single", "filtered", "top":
	case "change":
		return "it compares two periods, so it's two queries, not one"
	case "fiscal":
		return "the fiscal year's start month is a guess until someone confirms it"
	default:
		return "it isn't a plain total for a period"
	}
	if !simpleAgg.MatchString(m.Expr) {
		return "the measure isn't one sum, count or average of one column"
	}
	if m.Filter != "" {
		return "the measure leaves rows out that the question doesn't name"
	}
	if t.Query == nil {
		return "it has no query"
	}
	refs := t.Query.FilterKeys()
	if t.Query.Top != nil {
		refs = append(refs, t.Query.Top.By)
	}
	for _, ref := range refs {
		_, col, ok := model.ParseRef(ref)
		if !ok {
			col = ref
		}
		low := strings.ToLower(col)
		if strings.Contains(low, "fiscal") {
			return "the fiscal year's start month is a guess until someone confirms it"
		}
		if i := strings.Index(col, "."); i > 0 && !strings.EqualFold(col[:i], g.Date) {
			return "it needs another table, " + col[:i] + ", so more than one query could answer it"
		}
	}
	return ""
}

func joinNote(notes, add string) string {
	if notes == "" {
		return add
	}
	return notes + " " + add
}

// groupLabel names a group of measures by its table, and its date column
// when two groups share the table.
func groupLabel(g *sqlm.Group, all []*sqlm.Group) string {
	n := 0
	for _, o := range all {
		if strings.EqualFold(o.Table, g.Table) {
			n++
		}
	}
	if n > 1 {
		return g.Table + " by " + g.Date
	}
	return g.Table
}

// pickTables keeps the tables named, or in the schemas named, by tables:.
func pickTables(ts []model.Table, only []string) []model.Table {
	var out []model.Table
	for _, t := range ts {
		for _, o := range only {
			if strings.EqualFold(t.Name, o) || strings.HasPrefix(strings.ToLower(t.Name), strings.ToLower(o)+".") {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

func sqlDoctor(ctx context.Context, s *sqlSource, groups []*sqlm.Group, auto bool) []Check {
	var out []Check
	if s.signIn != nil {
		c := s.signIn(ctx)
		out = append(out, c)
		if !c.OK {
			return out
		}
	}
	if s.connect != nil {
		cs := s.connect(ctx)
		out = append(out, cs...)
		for _, c := range cs {
			if !c.OK {
				return out
			}
		}
	} else {
		name := "Connected to " + s.label
		if _, err := s.engine.Execute(ctx, s.ping); err != nil {
			c := Check{Name: name, Detail: ErrText(err), Code: "unreachable"}
			s.explain(&c, err)
			return append(out, c)
		}
		out = append(out, Check{Name: name, OK: true, Detail: s.where})
	}
	if !auto {
		return out
	}
	if len(s.engine.Measures) == 0 {
		cat, err := s.engine.TableCatalog(ctx, s.label)
		if err != nil {
			c := Check{Name: "Tables readable", Detail: ErrText(err), Code: "permission",
				Fix: "Give the sign-in permission to read the tables, or list measures under engine." + s.name + ".measures."}
			s.explain(&c, err)
			return append(out, c)
		}
		if len(cat.Tables) == 0 {
			return append(out, Check{Name: "Tables readable", Code: "config", Detail: "no tables found",
				Why: "Table mode asks about the tables the sign-in can see, and it sees none.",
				Fix: "Check the database, or the tables: source, and that the sign-in can read them."})
		}
		return append(out, Check{Name: "Tables readable", OK: true, Warn: true,
			Detail: plural(len(cat.Tables), "table") + ", table mode",
			Why:    "With no measures, answers are shown but not scored (grade C).",
			Fix:    "List measures under engine." + s.name + ".measures for scored answers. See https://countermark.sh/docs/config#measures"})
	}
	for _, g := range groups {
		first, last, dateErr := s.engine.DateRange(ctx, g)
		for _, m := range g.Measures {
			out = append(out, measureCheck(ctx, s, m, first.Format("2006-01-02")+" to "+last.Format("2006-01-02"), dateErr))
		}
		if g.Calendar != nil && dateErr == nil {
			out = append(out, calendarCheck(ctx, s, g))
		}
	}
	return out
}

// calendarCheck reads a group's calendar table the way gen does, and says
// why it can't be used when it can't.
func calendarCheck(ctx context.Context, s *sqlSource, g *sqlm.Group) Check {
	name := "Fiscal calendar for " + g.Table
	rc, err := s.engine.RetailCalendar(ctx, g)
	if err != nil {
		c := Check{Name: name, Code: "config", Detail: ErrText(err),
			Why: "Without it there are no questions about fiscal periods, quarters or weeks. Questions about calendar years still run.",
			Fix: "Check calendar: under the measures on " + g.Table + ". See https://countermark.sh/docs/config#measures"}
		var re *retailcal.Error
		if errors.As(err, &re) {
			c.Detail = g.Calendar.Table + " can't be used"
			c.Why = re.Reason + " Without it there are no questions about fiscal periods, quarters or weeks."
		} else {
			s.explain(&c, err)
		}
		return c
	}
	return Check{Name: name, OK: true, Detail: retailcal.Describe(*g.Calendar, rc)}
}

func measureCheck(ctx context.Context, s *sqlSource, m sqlm.Measure, dates string, dateErr error) Check {
	cols := append([]string{m.DateColumn}, m.Dimensions...)
	if _, err := s.engine.Execute(ctx, s.engine.Probe(m)); err != nil {
		c := Check{Name: "Measure " + m.Name, Code: "config", Detail: ErrText(err),
			Why: fmt.Sprintf("Countermark couldn't read %s from %s.", strings.Join(cols, ", "), m.Table),
			Fix: fmt.Sprintf("Check that %s exists and has those columns, and that the sign-in can read it.", m.Table)}
		s.explain(&c, err)
		if c.Code == "unreachable" {
			c.Code = "config"
		}
		return c
	}
	text, err := s.engine.Compile(model.Query{Measure: m.Name})
	var t *model.ResultTable
	if err == nil {
		t, err = s.engine.Execute(ctx, text)
	}
	if err != nil {
		var re *readonly.Error
		c := Check{Name: "Measure " + m.Name, Code: "config", Detail: ErrText(err),
			Why: "The test query with expr failed: " + text,
			Fix: fmt.Sprintf("Check expr for %s. It's written in %s's own SQL, as one aggregate like SUM(amount).", m.Name, s.label)}
		if errors.As(err, &re) {
			c.Why = "expr makes a query that might not only read, so it wasn't sent."
			c.Fix = "Write expr as one aggregate, like SUM(amount), with no ; and no statements."
		}
		return c
	}
	if len(t.Rows) != 1 || len(t.Rows[0]) == 0 || t.Rows[0][0].Num == nil {
		return Check{Name: "Measure " + m.Name, Warn: true, Detail: m.Table + ": the test query gave no number",
			Why: "expr over the whole table returned no rows, or NULL, or text.",
			Fix: fmt.Sprintf("Check that %s has rows, and that expr returns a number.", m.Table)}
	}
	if dateErr != nil {
		return Check{Name: "Measure " + m.Name, Warn: true, Detail: m.Table + ": no dates in " + m.DateColumn,
			Why: "Without dates there are no questions about years, quarters or months.",
			Fix: "Check that " + m.DateColumn + " is a date or time column with values."}
	}
	return Check{Name: "Measure " + m.Name, OK: true, Detail: m.Table + ", dates " + dates}
}

// password reads a password setting. It must be one ${NAME} reference, so a
// password is never written into countermark.yaml.
var envOnly = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*\}$`)

func passwordSetting(cfg *config.Config, engine, example string) (string, error) {
	v, ok := cfg.Auth.Settings["password"]
	if !ok {
		return "", &config.Error{What: "engine." + engine + ".auth has method password but no password",
			Fix: "add password: ${" + example + "} and set that environment variable"}
	}
	raw := strings.TrimSpace(fmt.Sprint(v))
	if !envOnly.MatchString(raw) {
		return "", &config.Error{What: "engine." + engine + ".auth.password is written into the file",
			Fix: "write password: ${" + example + "} and set that environment variable"}
	}
	p, err := config.Expand(raw)
	if err != nil {
		return "", &config.Error{What: "engine." + engine + ".auth.password: " + err.Error(), Fix: "set it before running Countermark"}
	}
	return p, nil
}
