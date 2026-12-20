// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/pbir"
)

// ReportRef is a Power BI report named in the config as a source of truth.
// It's read from a Power BI project folder on disk (Path), or, only when the
// config says api: true, from Fabric with Get Report Definition.
type ReportRef struct {
	Name string // a label; with API, the report's name or ID in Fabric
	// Path is the report's Power BI project folder: a <name>.Report folder,
	// the folder that holds one, or the .pbip file.
	Path string
	// API reads the report from Fabric instead of a folder.
	API bool
	// Model is the published semantic model the right answers come from,
	// by name or ID. Needed when the report binds to a local model folder.
	Model string
	// Workspace holds the report (API) or its semantic model (Path); empty
	// means the agent's.
	Workspace string
	// ModelWorkspace holds the report's semantic model, when the report's
	// definition doesn't say and it isn't in the report's workspace.
	ModelWorkspace string
	// Max caps the tests from this report; 0 uses gen's own cap.
	Max int
}

// ReportDefinition reads a report's definition with Get Report Definition
// (POST .../reports/{id}/getDefinition), waiting for the long-running
// operation when the API answers 202. No format is asked for, so the API
// returns the format the report is stored in: PBIR or PBIR-Legacy.
// Microsoft asks for Report.ReadWrite.All or Item.ReadWrite.All to call it;
// Countermark uses Item.ReadWrite.All, the scope it already asks for to read
// an agent's definition, so the same opt-in covers both.
// https://learn.microsoft.com/rest/api/fabric/report/items/get-report-definition
func (c *Client) ReportDefinition(ctx context.Context, ws, id string) ([]Part, error) {
	u := c.FabricURL + "/v1/workspaces/" + url.PathEscape(ws) + "/reports/" + url.PathEscape(id) + "/getDefinition"
	r, err := c.call(ctx, entra.ScopeAgentDefinition, http.MethodPost, u, nil)
	if err != nil {
		return nil, err
	}
	return c.definitionParts(ctx, r, entra.ScopeAgentDefinition)
}

// ReportSource is a Power BI report as a source of truth (grade A): each
// visual that shows a number becomes questions, answered with DAX on the
// report's semantic model with the visual's filters.
type ReportSource struct {
	s  *Session
	st *reportState
}

type reportState struct {
	ref  ReportRef
	ws   string
	item Item

	mu     sync.Mutex
	done   bool
	err    error
	model  *modelState
	tm     *TMDLModel // nil when the model's definition wasn't read
	tmNote string     // why it wasn't
	plans  []*pbir.Plan
	qs     [][]pbir.Question
	skips  []pbir.Skip
	pages  int
	folder string // the .Report folder read, for the folder route
}

// Kind is "powerbi-report".
func (r *ReportSource) Kind() string { return "powerbi-report" }

// Name is the source label, like "report:Sales Overview".
func (r *ReportSource) Name() string { return "report:" + r.st.item.DisplayName }

// Grade is A: every right answer is worked out from the semantic model.
func (r *ReportSource) Grade() model.Grade { return model.GradeA }

// Discover reads the report, finds its semantic model, and works out which
// rows each grouped visual shows.
func (r *ReportSource) Discover(ctx context.Context) (*model.Catalog, error) {
	if err := r.s.readReport(ctx, r.st); err != nil {
		return nil, err
	}
	return &model.Catalog{Name: r.st.item.DisplayName}, nil
}

// Tests writes the questions, in page and visual order.
func (r *ReportSource) Tests(_ context.Context, _ *model.Catalog, opt model.GenOptions) ([]model.Test, error) {
	st := r.st
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.err != nil {
		return nil, st.err
	}
	max := st.ref.Max
	if max <= 0 {
		max = opt.Max
	}
	phr := opt.Phrasings
	if phr < 1 {
		phr = 1
	}
	label := r.Name()
	var out []model.Test
	for _, qs := range st.qs {
		for _, q := range qs {
			if max > 0 && len(out) >= max {
				return out, nil
			}
			text := onPrefix + st.model.name + "\n" + q.DAX
			t := model.Test{Grade: model.GradeA, Source: label, Kind: gen.KindReport, Question: q.Phrasings[0], QueryText: text,
				Unit: q.Unit, Evidence: q.Evidence, Notes: q.Notes, SourceHash: gen.Hash(label, q.Phrasings[0], q.DAX),
				ComputedBy: ReportComputedBy}
			if phr > 1 && len(q.Phrasings) > 1 {
				t.Phrasings = append([]string(nil), q.Phrasings[1:min(phr, len(q.Phrasings))]...)
			}
			out = append(out, t)
		}
	}
	return out, nil
}

// ReportComputedBy says how a report test's right answer is worked out.
const ReportComputedBy = "Fabric (DAX on the semantic model, with the report visual's filters)"

// Skips lists the visuals that gave no questions, each by name, and why.
func (r *ReportSource) Skips() []gen.Skipped {
	st := r.st
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []gen.Skipped
	for _, k := range st.skips {
		out = append(out, gen.Skipped{Source: r.Name(), What: "visual", Item: "page " + k.Page + ", visual " + k.Visual, Reason: k.Reason, Count: 1})
	}
	return out
}

// ReportInfo is what doctor shows about a report.
type ReportInfo struct {
	Name, Workspace string
	Model           string
	ModelWorkspace  string
	Pages, Visuals  int
	Questions       int
	Skipped         []pbir.Skip
	// ModelNote says why the model's definition wasn't read, when it wasn't.
	ModelNote string
	// Folder is the .Report folder read; empty when API is set.
	Folder string
	// API is set when the report is read with Get Report Definition.
	API bool
}

// Reports reads every report source, for doctor. Each gets its info or the
// error that stopped it.
func (s *Session) Reports(ctx context.Context) ([]ReportInfo, []error) {
	s.mu.Lock()
	all := append([]*reportState(nil), s.reports...)
	s.mu.Unlock()
	infos := make([]ReportInfo, len(all))
	errs := make([]error, len(all))
	for i, st := range all {
		errs[i] = s.readReport(ctx, st)
		st.mu.Lock()
		infos[i] = ReportInfo{Name: st.item.DisplayName, Workspace: st.ws, Pages: st.pages, Skipped: st.skips, ModelNote: st.tmNote,
			Folder: st.folder, API: st.ref.API}
		if st.model != nil {
			infos[i].Model, infos[i].ModelWorkspace = st.model.name, st.model.ws
		}
		infos[i].Visuals = len(st.plans)
		for _, q := range st.qs {
			infos[i].Questions += len(q)
		}
		st.mu.Unlock()
	}
	return infos, errs
}

func (s *Session) reportSource(ws string, ref ReportRef, it Item) *ReportSource {
	st := &reportState{ref: ref, ws: ws, item: it}
	s.reports = append(s.reports, st)
	return &ReportSource{s: s, st: st}
}

// ReportDenied is a report definition that couldn't be read.
type ReportDenied struct {
	Report string
	Err    error
}

func (e *ReportDenied) Error() string {
	switch {
	case errors.Is(e.Err, entra.ErrConsentDeclined):
		return "can't read the definition of the report " + e.Report + ": Fabric requires the Item.ReadWrite.All permission to read it, and it wasn't granted. " +
			"Run the command in a terminal and allow it when asked, or set agent.discovery: true"
	case HasCode(e.Err, "InsufficientScopes"):
		return "can't read the definition of the report " + e.Report + ": the sign-in doesn't include Item.ReadWrite.All. Run the command in a terminal and allow it when asked"
	case IsStatus(e.Err, http.StatusForbidden, http.StatusUnauthorized):
		return "can't read the definition of the report " + e.Report + ": Microsoft's Get Report Definition API needs read and write permission on the report " +
			"(Contributor or higher on its workspace), even though Countermark only reads (" + e.Err.Error() + ")"
	}
	return "can't read the definition of the report " + e.Report + ": " + e.Err.Error()
}

func (e *ReportDenied) Unwrap() error { return e.Err }

func (s *Session) now() time.Time {
	if !s.S.Now.IsZero() {
		return s.S.Now.UTC()
	}
	return time.Now().UTC()
}

// readReport reads the report's definition, finds its semantic model, plans
// each visual and works out the rows grouped visuals show. It runs once.
func (s *Session) readReport(ctx context.Context, st *reportState) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.done {
		return st.err
	}
	st.done = true
	st.err = s.readReportLocked(ctx, st)
	return st.err
}

func (s *Session) readReportLocked(ctx context.Context, st *reportState) error {
	var files map[string]string
	if st.ref.API {
		var err error
		if files, err = s.reportFromAPI(ctx, st); err != nil {
			return err
		}
	} else {
		dir, f, err := ReadReportFolder(st.ref.Path)
		if err != nil {
			return fmt.Errorf("the report %s: %w", st.item.DisplayName, err)
		}
		st.folder, files = dir, f
	}
	rep, err := pbir.Parse(files)
	if err != nil {
		return fmt.Errorf("the report %s: %w", st.item.DisplayName, err)
	}
	st.pages = len(rep.Pages)
	ws, it, err := s.reportModelFor(ctx, st, rep.Model)
	if err != nil {
		return fmt.Errorf("the report %s: %w", st.item.DisplayName, err)
	}
	s.mu.Lock()
	if s.models == nil {
		s.models = map[string]*modelState{}
	}
	ms, ok := s.models[it.ID]
	if !ok {
		ms = &modelState{ws: ws, id: it.ID, name: it.DisplayName, forReport: true,
			eng: &DAXEngine{Client: s.C, Workspace: ws, Dataset: it.ID, Impersonate: s.S.Impersonate}}
		s.models[it.ID] = ms
	}
	s.mu.Unlock()
	st.model = ms
	if st.ref.API {
		st.tm, st.tmNote = s.reportModelDefinition(ctx, ms)
	} else {
		st.tm, st.tmNote = localModel(st.folder, rep.Model)
	}
	opt := pbir.Options{ReportName: st.item.DisplayName, Now: s.now()}
	if tm := st.tm; tm != nil {
		opt.Level, opt.CalcGroup, opt.Unit, opt.ColumnType = tm.Level, tm.IsCalcGroup, tm.MeasureUnitOf, tm.ColumnType
	}
	plans, skips := pbir.Build(rep, opt)
	for _, p := range plans {
		var rows [][]model.Value
		if q := p.MembersQuery(); q != "" {
			t, err := ms.eng.Execute(ctx, q)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				skips = append(skips, pbir.Skip{Page: p.Page, Visual: p.Title, Reason: "the query for its rows failed on the semantic model: " + err.Error()})
				continue
			}
			rows = t.Rows
		}
		qs, why := p.Questions(rows)
		if why != "" {
			skips = append(skips, pbir.Skip{Page: p.Page, Visual: p.Title, Reason: why})
			continue
		}
		st.plans = append(st.plans, p)
		st.qs = append(st.qs, qs)
	}
	st.skips = skips
	return nil
}

// reportFromAPI reads the report's definition from Fabric with Get Report
// Definition, which only api: true allows.
func (s *Session) reportFromAPI(ctx context.Context, st *reportState) (map[string]string, error) {
	if s.S.NoDiscovery {
		return nil, fmt.Errorf("discovery is off (agent.discovery: false), so the definition of the report %s isn't read from Fabric, and api: true needs it. "+
			"Set agent.discovery: true, or read the report from its Power BI project folder with path: instead", st.item.DisplayName)
	}
	parts, err := s.C.ReportDefinition(ctx, st.ws, st.item.ID)
	if err != nil {
		return nil, &ReportDenied{Report: st.item.DisplayName, Err: err}
	}
	files := map[string]string{}
	for _, p := range parts {
		if !strings.HasSuffix(p.Path, ".json") && !strings.HasSuffix(p.Path, ".pbir") {
			continue
		}
		text, err := p.Text()
		if err != nil {
			return nil, fmt.Errorf("the definition of the report %s can't be read: %w", st.item.DisplayName, err)
		}
		files[p.Path] = text
	}
	return files, nil
}

// reportModelFor finds the published semantic model the right answers come
// from: the one named in the config, else the one the report binds to. A
// report bound to a local model folder needs the config to name it.
func (s *Session) reportModelFor(ctx context.Context, st *reportState, ref pbir.ModelRef) (string, *Item, error) {
	if st.ref.Model != "" {
		it, err := s.C.FindItem(ctx, st.ws, "SemanticModel", st.ref.Model)
		if err != nil {
			var nf *NotFound
			if errors.As(err, &nf) {
				return "", nil, fmt.Errorf("the semantic model %s named under the report source isn't in its workspace, or you can't read it there", st.ref.Model)
			}
			return "", nil, fmt.Errorf("can't look for the semantic model %s: %w", st.ref.Model, err)
		}
		return st.ws, it, nil
	}
	if ref.Path != "" && ref.ID == "" {
		return "", nil, fmt.Errorf("it binds to a semantic model in a local folder (%s), so Countermark can't tell which published model to ask. "+
			"Name it under the report source: model: <published model name> and workspace: <its workspace>", ref.Path)
	}
	return s.reportModel(ctx, st, ref)
}

// reportModel finds the semantic model a report binds to, in a workspace
// the person can read.
func (s *Session) reportModel(ctx context.Context, st *reportState, ref pbir.ModelRef) (string, *Item, error) {
	ws, named := st.ws, ""
	switch {
	case ref.Workspace != "":
		named = ref.Workspace
	case st.ref.ModelWorkspace != "":
		named = st.ref.ModelWorkspace
	}
	if named != "" {
		w, err := s.C.ResolveWorkspace(ctx, named)
		if err != nil {
			return "", nil, fmt.Errorf("its semantic model is in the workspace %s, which can't be read: %w", named, err)
		}
		ws = w.ID
	}
	key, what := ref.ID, "ID "+ref.ID
	if key == "" {
		key, what = ref.Name, ref.Name
	}
	it, err := s.C.FindItem(ctx, ws, "SemanticModel", key)
	if err == nil {
		return ws, it, nil
	}
	var nf *NotFound
	if !errors.As(err, &nf) {
		return "", nil, fmt.Errorf("can't look for its semantic model: %w", err)
	}
	if ref.ID != "" && ref.Name != "" {
		if it, err := s.C.FindItem(ctx, ws, "SemanticModel", ref.Name); err == nil {
			return ws, it, nil
		}
	}
	if named == "" {
		return "", nil, fmt.Errorf("its semantic model (%s) isn't in the report's workspace, and the report's definition doesn't say which workspace holds it. "+
			"If it's in another workspace you can read, name it under the report source: model_workspace: <workspace>", what)
	}
	return "", nil, fmt.Errorf("its semantic model (%s) isn't in the workspace %s, or you can't read it there", what, named)
}

// reportModelDefinition reads the semantic model's definition, with the
// same permission as for a model source, to match hierarchy levels to
// columns, tell calculation groups apart and read measure formats. Without
// it the report is still read: the note says what's left out.
func (s *Session) reportModelDefinition(ctx context.Context, ms *modelState) (*TMDLModel, string) {
	ms.mu.Lock()
	tm := ms.tm
	ms.mu.Unlock()
	if tm != nil {
		return tm, ""
	}
	parts, err := s.C.Definition(ctx, ms.ws, ms.id, "", entra.ScopeModelDefinition)
	if err == nil {
		tm, err = ParseTMDL(parts)
	}
	if err != nil {
		return nil, "the semantic model's definition wasn't read (" + err.Error() + "), so visuals with hierarchy levels are skipped, " +
			"calculation groups can't be told from other tables, and units come from measure names"
	}
	return tm, ""
}

// Level finds the column of a hierarchy level.
func (m *TMDLModel) Level(table, hierarchy, level string) (string, bool) {
	for _, t := range m.Tables {
		if !strings.EqualFold(t.Name, table) {
			continue
		}
		for _, h := range t.Hierarchies {
			if !strings.EqualFold(h.Name, hierarchy) {
				continue
			}
			for _, l := range h.Levels {
				if strings.EqualFold(l.Name, level) && l.Column != "" {
					return l.Column, true
				}
			}
		}
	}
	return "", false
}

// IsCalcGroup reports whether a table is a calculation group.
func (m *TMDLModel) IsCalcGroup(table string) bool {
	for _, t := range m.Tables {
		if strings.EqualFold(t.Name, table) {
			return t.CalcGroup
		}
	}
	return false
}

// MeasureUnitOf gives a measure's unit from its format string.
func (m *TMDLModel) MeasureUnitOf(table, measure string) (model.Unit, bool) {
	for _, t := range m.Tables {
		for _, ms := range t.Measures {
			if strings.EqualFold(ms.Name, measure) {
				return MeasureUnit(ms), true
			}
		}
	}
	return "", false
}

// ColumnType gives a column's data type, or "".
func (m *TMDLModel) ColumnType(table, column string) string {
	for _, t := range m.Tables {
		if !strings.EqualFold(t.Name, table) {
			continue
		}
		for _, c := range t.Columns {
			if strings.EqualFold(c.Name, column) {
				return c.DataType
			}
		}
	}
	return ""
}
