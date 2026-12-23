// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/sources"
)

// Settings say what to connect to. They come from countermark.yaml.
type Settings struct {
	Workspace string // name or ID
	Agent     string // data agent name or ID
	// Impersonate is a user principal name for executeQueries, to test RLS.
	Impersonate string
	// Auto adds every source the agent's definition lists.
	Auto bool
	// Models and Tables are extra sources named in the config.
	Models []ModelRef
	Tables []string
	// NoDiscovery never reads agent or model definitions, so no write
	// permission is asked for. Sources and measures are named by hand.
	NoDiscovery bool
	// TableMax caps table-mode questions per lakehouse or warehouse.
	TableMax int
	Version  string
	// Reports are Power BI reports whose visuals become questions.
	Reports []ReportRef
	// Now resolves relative date filters in reports; zero means the time
	// of the run, in UTC.
	Now time.Time
}

// ModelRef is a semantic model named in the config.
type ModelRef struct {
	Name        string
	Workspace   string // empty means the agent's workspace
	FiscalStart int
	// Measures named by hand, for when the definition isn't read.
	Measures []string
}

// Session connects one config to Fabric. Nothing is fetched until it's needed,
// so doctor can report each step on its own.
type Session struct {
	C       *Client
	S       Settings
	OpenSQL func(host, database string) (Runner, error)
	// OpenKQL opens a KQL database a data agent uses: cluster is its query
	// URI and tokens sign its queries. The platform sets it, so KQL is
	// read the way engine: kql reads it. Nil means KQL sources can't be read.
	OpenKQL func(cluster, database string, tokens entra.Tokens) (*KQLConn, error)

	mu        sync.Mutex
	ws        *Workspace
	agentItem *Item
	def       *AgentDef
	defErr    error
	models    map[string]*modelState
	sqls      map[string]*SQLEngine
	kqls      map[string]*kqlState
	runners   []Runner
	built     bool
	denied    bool
	srcs      []model.TruthSource
	router    *Router
	reports   []*reportState
}

type modelState struct {
	ws, id, name string
	fiscalStart  int
	measures     []string
	byHand       bool
	tm           *TMDLModel
	cat          *model.Catalog
	eng          *DAXEngine
	err          error
	done         bool
	mu           sync.Mutex
	// forReport is set for a model only a report source uses: its
	// definition is read only to help read the report.
	forReport bool
}

// Workspace finds the workspace.
func (s *Session) Workspace(ctx context.Context) (*Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspaceLocked(ctx)
}

func (s *Session) workspaceLocked(ctx context.Context) (*Workspace, error) {
	if s.ws != nil {
		return s.ws, nil
	}
	w, err := s.C.ResolveWorkspace(ctx, s.S.Workspace)
	if err != nil {
		return nil, err
	}
	s.ws = w
	return w, nil
}

// AgentItem finds the data agent.
func (s *Session) AgentItem(ctx context.Context) (*Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentLocked(ctx)
}

func (s *Session) agentLocked(ctx context.Context) (*Item, error) {
	if s.agentItem != nil {
		return s.agentItem, nil
	}
	w, err := s.workspaceLocked(ctx)
	if err != nil {
		return nil, err
	}
	if s.S.Agent == "" {
		return nil, errors.New("agent.name is empty: set it to the data agent's name")
	}
	it, err := s.C.FindItem(ctx, w.ID, "DataAgent", s.S.Agent)
	if err != nil {
		return nil, err
	}
	s.agentItem = it
	return it, nil
}

// Definition reads the data agent's definition. Reading it needs read and
// write permission on the agent (the Contributor workspace role or higher),
// and Microsoft's API asks for the Item.ReadWrite.All scope.
func (s *Session) Definition(ctx context.Context) (*AgentDef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.definitionLocked(ctx)
}

func (s *Session) definitionLocked(ctx context.Context) (*AgentDef, error) {
	if s.def != nil || s.defErr != nil {
		return s.def, s.defErr
	}
	it, err := s.agentLocked(ctx)
	if err != nil {
		return nil, err
	}
	if s.S.NoDiscovery {
		s.defErr = ErrDiscoveryOff
		return nil, s.defErr
	}
	parts, err := s.C.Definition(ctx, it.WorkspaceID, it.ID, "", entra.ScopeAgentDefinition)
	if err != nil {
		s.defErr = err
		return nil, err
	}
	s.def, s.defErr = ParseAgentDefinition(parts)
	return s.def, s.defErr
}

// Agent returns the MCP client for the data agent.
func (s *Session) Agent(ctx context.Context) (*Agent, error) {
	it, err := s.AgentItem(ctx)
	if err != nil {
		return nil, err
	}
	info := model.AgentInfo{Kind: "fabric", Name: it.DisplayName, Platform: "Microsoft Fabric"}
	if w, err := s.Workspace(ctx); err == nil {
		info.Location = w.DisplayName
	}
	// The definition only adds detail here: it's used when Build already
	// read it, so asking the agent never asks for its write permission.
	s.mu.Lock()
	def := s.def
	s.mu.Unlock()
	if def != nil {
		for _, src := range def.Sources {
			info.Sources = append(info.Sources, src.Label())
		}
		info.Examples, _ = def.ExampleQueries()
	}
	return NewAgent(s.C, it.WorkspaceID, it.ID, info, s.S.Version), nil
}

// Build works out the sources and the engine. It's safe to call more than once.
func (s *Session) Build(ctx context.Context) ([]model.TruthSource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.built {
		return s.srcs, nil
	}
	if s.models == nil {
		s.models = map[string]*modelState{}
		s.sqls = map[string]*SQLEngine{}
		s.kqls = map[string]*kqlState{}
	}
	w, err := s.workspaceLocked(ctx)
	if err != nil {
		return nil, err
	}
	// Models (grade A) go before tables (grade C): when two sources ask the
	// same question, the earlier one wins. KQL databases come last.
	var out, tables, kqls []model.TruthSource
	var examples []model.ExampleQuery
	agentName := s.S.Agent
	var def *AgentDef
	denied := false
	if s.S.Auto {
		var err error
		def, err = s.definitionLocked(ctx)
		switch {
		case err != nil && Unavailable(err):
			// Viewers can ask the agent but can't read its definition, and
			// people may choose not to grant the permission it needs.
			denied = true
		case err != nil:
			return nil, fmt.Errorf("can't read the data agent's definition: %w", err)
		}
	}
	if def != nil {
		if s.agentItem != nil {
			agentName = s.agentItem.DisplayName
		}
		for _, src := range def.Sources {
			ws := src.WorkspaceID
			if ws == "" {
				ws = w.ID
			}
			switch src.Dialect() {
			case "dax":
				out = append(out, s.modelSource(ws, src.ArtifactID, src.Name, 0, nil))
			case "tsql":
				if src.Kind() == "lakehouse_tables" || src.Kind() == "lakehouse" || src.Kind() == "data_warehouse" {
					tables = append(tables, s.tableSource(ws, Item{ID: src.ArtifactID, DisplayName: src.Name, Type: itemType(src.Kind())}))
				}
			case "kql":
				// A Fabric KQL database (an Eventhouse's database).
				if _, ok := s.kqls[src.ArtifactID]; !ok && src.ArtifactID != "" {
					kqls = append(kqls, s.kqlSource(ws, src.ArtifactID, src.Name))
				}
			}
		}
		examples, _ = def.ExampleQueries()
	}
	for _, m := range s.S.Models {
		ws := w.ID
		if m.Workspace != "" {
			mw, err := s.C.ResolveWorkspace(ctx, m.Workspace)
			if err != nil {
				return nil, err
			}
			ws = mw.ID
		}
		if s.S.NoDiscovery && len(m.Measures) == 0 {
			return nil, fmt.Errorf("discovery is off, so the definition of %s isn't read. Name its measures by hand under the model source: measures: [Revenue, Orders]", m.Name)
		}
		it, err := s.C.FindItem(ctx, ws, "SemanticModel", m.Name)
		if err != nil {
			return nil, err
		}
		if st, ok := s.models[it.ID]; ok {
			if m.FiscalStart > 0 {
				st.fiscalStart = m.FiscalStart
			}
			if len(m.Measures) > 0 {
				st.measures = m.Measures
			}
			continue
		}
		out = append(out, s.modelSource(ws, it.ID, it.DisplayName, m.FiscalStart, m.Measures))
	}
	for _, ref := range s.S.Reports {
		ws := w.ID
		if !ref.API && ref.ModelWorkspace != "" && ref.Workspace == "" {
			ref.Workspace = ref.ModelWorkspace
		}
		if ref.Workspace != "" {
			rw, err := s.C.ResolveWorkspace(ctx, ref.Workspace)
			if err != nil {
				return nil, err
			}
			ws = rw.ID
		}
		if !ref.API {
			// A project folder on disk: nothing is read from Fabric until
			// the semantic model is looked up.
			out = append(out, s.reportSource(ws, ref, Item{DisplayName: ref.Name}))
			continue
		}
		if s.S.NoDiscovery {
			return nil, fmt.Errorf("discovery is off (agent.discovery: false), so the definition of the report %s isn't read from Fabric, and api: true needs it. "+
				"Set agent.discovery: true, or read the report from its Power BI project folder with path: instead of api: true", ref.Name)
		}
		it, err := s.C.FindItem(ctx, ws, "Report", ref.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, s.reportSource(ws, ref, *it))
	}
	for _, t := range s.S.Tables {
		it, err := s.findTables(ctx, w.ID, t)
		if err != nil {
			return nil, err
		}
		if _, ok := s.sqls[it.ID]; ok {
			continue
		}
		tables = append(tables, s.tableSource(w.ID, *it))
	}
	out = append(out, tables...)
	out = append(out, kqls...)
	if s.S.NoDiscovery && len(out) == 0 {
		return nil, &DefinitionDenied{Agent: s.S.Agent, Off: true}
	}
	if denied && len(out) == 0 {
		return nil, &DefinitionDenied{Agent: s.S.Agent, NotGranted: errors.Is(s.defErr, entra.ErrConsentDeclined)}
	}
	s.denied = denied
	if len(examples) > 0 {
		ex := examples
		out = append([]model.TruthSource{&sources.Examples{KindName: "fabric-examples", Label: "example-queries:" + agentName,
			Read: func(ctx context.Context) (*model.Catalog, error) {
				return &model.Catalog{Name: agentName, Examples: ex}, nil
			}}}, out...)
	}
	s.srcs = out
	s.router = s.newRouter()
	s.built = true
	return out, nil
}

func itemType(kind string) string {
	if kind == "data_warehouse" {
		return "Warehouse"
	}
	return "Lakehouse"
}

func (s *Session) findTables(ctx context.Context, ws, ref string) (*Item, error) {
	it, err := s.C.FindItem(ctx, ws, "Lakehouse", ref)
	if err == nil {
		return it, nil
	}
	var nf *NotFound
	if !errors.As(err, &nf) {
		return nil, err
	}
	if wh, werr := s.C.FindItem(ctx, ws, "Warehouse", ref); werr == nil {
		return wh, nil
	}
	nf.What = "lakehouse or warehouse"
	return nil, nf
}

// sourceTokens are the tokens for one source's queries: its own when
// auth.token_env_by_source names a variable for it, else the session's.
func (s *Session) sourceTokens(name string) entra.Tokens {
	if f, ok := s.C.Tokens.(interface{ ForSource(string) entra.Tokens }); ok {
		return f.ForSource(name)
	}
	return s.C.Tokens
}

func (s *Session) modelSource(ws, id, name string, fiscal int, measures []string) model.TruthSource {
	st := &modelState{ws: ws, id: id, name: name, fiscalStart: fiscal, measures: measures,
		eng: &DAXEngine{Client: s.C, Workspace: ws, Dataset: id, Impersonate: s.S.Impersonate, Tokens: s.sourceTokens(name)}}
	s.models[id] = st
	return &sources.Model{KindName: "powerbi-model", Label: "semantic-model:" + name,
		Read: func(ctx context.Context) (*model.Catalog, error) { return s.readModel(ctx, st) }}
}

func (s *Session) tableSource(ws string, it Item) model.TruthSource {
	eng := &SQLEngine{Name: it.DisplayName, ws: ws, item: it}
	s.sqls[it.ID] = eng
	return &sources.Tables{KindName: "lakehouse-tables", Label: "table:" + it.DisplayName, Max: s.S.TableMax,
		Read: func(ctx context.Context) (*model.Catalog, error) {
			if err := s.connectSQL(ctx, ws, it, eng); err != nil {
				return nil, err
			}
			tables, err := eng.Tables(ctx)
			if err != nil {
				return nil, err
			}
			return &model.Catalog{Name: it.DisplayName, Tables: tables}, nil
		}}
}

func (s *Session) connectSQL(ctx context.Context, ws string, it Item, eng *SQLEngine) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if eng.Runner != nil {
		return nil
	}
	host, err := s.C.SQLEndpoint(ctx, ws, it)
	if err != nil {
		return err
	}
	open := s.OpenSQL
	if open == nil {
		tokens := s.sourceTokens(it.DisplayName)
		open = func(h, db string) (Runner, error) { return OpenSQL(h, db, tokens) }
	}
	r, err := open(host, it.DisplayName)
	if err != nil {
		return err
	}
	eng.Runner = r
	s.runners = append(s.runners, r)
	return nil
}

// readModel reads a semantic model's definition, then the data's date range
// and the formats of its calendar columns.
func (s *Session) readModel(ctx context.Context, st *modelState) (*model.Catalog, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.done {
		return st.cat, st.err
	}
	st.done = true
	var parts []Part
	err := ErrDiscoveryOff
	if !s.S.NoDiscovery {
		parts, err = s.C.Definition(ctx, st.ws, st.id, "", entra.ScopeModelDefinition)
	}
	if err != nil && Unavailable(err) {
		if len(st.measures) == 0 {
			st.err = fmt.Errorf("can't read the definition of %s (%w). Name its measures by hand under the model source: measures: [Revenue, Orders]", st.name, err)
			return nil, st.err
		}
		st.byHand = true
		st.cat, st.err = s.handModel(ctx, st)
		return st.cat, st.err
	}
	if err != nil {
		st.err = fmt.Errorf("can't read the definition of %s: %w", st.name, err)
		return nil, st.err
	}
	tm, err := ParseTMDL(parts)
	if err != nil {
		st.err = fmt.Errorf("can't read the definition of %s: %w", st.name, err)
		return nil, st.err
	}
	st.tm = tm
	st.eng.Text = tm.TextColumns()
	cat := tm.Catalog(st.name, st.fiscalStart)
	if cal := cat.Calendar; cal != nil {
		if err := s.dateRange(ctx, st, cal, tm.FactDateColumn(cal)); err != nil {
			cat.Calendar = nil
		} else {
			s.learnFormats(ctx, st.eng, cal)
		}
	}
	st.cat = cat
	return cat, nil
}

func (s *Session) dateRange(ctx context.Context, st *modelState, cal *model.Calendar, ref string) error {
	col := daxCol(ref)
	t, err := st.eng.Execute(ctx, fmt.Sprintf(`EVALUATE ROW("first", MIN(%s), "last", MAX(%s))`, col, col))
	if err != nil {
		return err
	}
	if len(t.Rows) != 1 || len(t.Rows[0]) != 2 {
		return errors.New("no dates")
	}
	first, err1 := parseDate(t.Rows[0][0].Text)
	last, err2 := parseDate(t.Rows[0][1].Text)
	if err1 != nil || err2 != nil {
		return errors.New("no dates")
	}
	cal.First, cal.Last = first, last
	return nil
}

func daxCol(ref string) string {
	t, c, _ := model.ParseRef(ref)
	return "'" + strings.ReplaceAll(t, "'", "''") + "'[" + c + "]"
}

func parseDate(s string) (time.Time, error) {
	for _, l := range []string{"2006-01-02T15:04:05", time.RFC3339, "2006-01-02T15:04:05.000", "2006-01-02"} {
		if t, err := time.Parse(l, s); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), nil
		}
	}
	return time.Time{}, fmt.Errorf("%q isn't a date", s)
}

func (s *Session) learnFormats(ctx context.Context, eng *DAXEngine, cal *model.Calendar) {
	vals := map[string][]string{}
	for _, c := range []string{cal.FiscalYear, cal.FiscalQtr, cal.Quarter, cal.Month} {
		if c == "" {
			continue
		}
		v, err := eng.SampleValues(ctx, model.Dimension{Table: cal.Table, Column: c}, 24)
		if err == nil {
			vals[c] = v
		}
	}
	sources.LearnFormats(cal, vals)
}

// DefinitionDenied means the agent's definition can't be read and no source
// was named by hand, so there's nothing to write questions from.
type DefinitionDenied struct {
	Agent string
	Off   bool // discovery was turned off
	// NotGranted means the Item.ReadWrite.All permission wasn't granted:
	// declined, or not asked for. Otherwise the role was missing.
	NotGranted bool
}

func (e *DefinitionDenied) Error() string {
	if e.Off {
		return "discovery is off, so name the sources by hand in sources: (model: with its measures:, and tables:)"
	}
	if e.NotGranted {
		return "can't read the definition of " + e.Agent + ": Fabric requires the Item.ReadWrite.All permission to read it, and it wasn't granted. " +
			"Allow it when asked, or set agent.discovery: true. Or name the sources by hand in sources: (model: and tables:)"
	}
	return "can't read the definition of " + e.Agent + ": finding its sources needs the Contributor role on the workspace. Name them by hand in sources: (model: and tables:)"
}

// ErrDiscoveryOff is returned instead of reading a definition when discovery is off.
var ErrDiscoveryOff = errors.New("discovery is off")

// Unavailable reports whether a definition can't be read for a reason the
// person can work around by naming sources by hand: no permission, a
// declined permission, or discovery turned off.
func Unavailable(err error) bool {
	return IsStatus(err, http.StatusForbidden, http.StatusUnauthorized) ||
		errors.Is(err, entra.ErrConsentDeclined) || errors.Is(err, ErrDiscoveryOff)
}

// DefinitionWasDenied reports whether Build went on without the agent's definition.
func (s *Session) DefinitionWasDenied() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.denied
}

// Engine returns the engine that runs every source's queries.
func (s *Session) Engine() *Router {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.router == nil {
		s.router = s.newRouter()
	}
	return s.router
}

// Explain labels failure causes using the measures of every model read.
func (s *Session) Explain(t model.Test, r model.Result) score.Cause {
	s.mu.Lock()
	exprs := map[string]string{}
	for _, st := range s.models {
		if st.cat != nil {
			for _, m := range st.cat.Measures {
				exprs[m.Name] = m.Expression
			}
		}
	}
	s.mu.Unlock()
	return score.ExplainFailure(t, t.QueryText, r, exprs)
}

// Models lists the semantic models the session uses, for doctor.
func (s *Session) Models() []ModelInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ModelInfo
	for _, st := range s.models {
		out = append(out, ModelInfo{Workspace: st.ws, ID: st.id, Name: st.name, Engine: st.eng, ForReport: st.forReport})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ModelInfo is one semantic model in use.
type ModelInfo struct {
	Workspace, ID, Name string
	Engine              *DAXEngine
	// ForReport is set when only a report source uses the model.
	ForReport bool
}

// ByHand says whether a model read so far was built from measures named by
// hand rather than from its definition.
func (s *Session) ByHand(id string) bool {
	s.mu.Lock()
	st, ok := s.models[id]
	s.mu.Unlock()
	if !ok {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.byHand
}

// ReadModel reads one model's catalog, for doctor.
func (s *Session) ReadModel(ctx context.Context, id string) (*model.Catalog, error) {
	s.mu.Lock()
	st := s.models[id]
	s.mu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("model %s isn't in use", id)
	}
	return s.readModel(ctx, st)
}

// CheckTables connects to each lakehouse or warehouse in use and lists its
// tables, for doctor. It returns the table count or the error, by name.
func (s *Session) CheckTables(ctx context.Context) map[string]TableCheck {
	s.mu.Lock()
	var engs []*SQLEngine
	for _, e := range s.sqls {
		engs = append(engs, e)
	}
	s.mu.Unlock()
	out := map[string]TableCheck{}
	for _, e := range engs {
		if err := s.connectSQL(ctx, e.ws, e.item, e); err != nil {
			out[e.Name] = TableCheck{Err: err}
			continue
		}
		t, err := e.Tables(ctx)
		out[e.Name] = TableCheck{Tables: len(t), Err: err}
	}
	return out
}

// TableCheck is the doctor result for one lakehouse or warehouse.
type TableCheck struct {
	Tables int
	Err    error
}

// Close closes SQL connections.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var first error
	for _, r := range s.runners {
		if err := r.Close(); err != nil && first == nil {
			first = err
		}
	}
	s.runners = nil
	return first
}
