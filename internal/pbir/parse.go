// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package pbir reads a Power BI report definition in the PBIR format and
// turns the visuals that show numbers into questions, each with the DAX
// that works out its right answer on the report's semantic model.
//
// The format, from Microsoft's documentation (checked December 2026):
//
//	https://learn.microsoft.com/rest/api/fabric/articles/item-management/definitions/report-definition
//	https://learn.microsoft.com/power-bi/developer/projects/projects-report
//	https://github.com/microsoft/json-schemas/tree/main/fabric/item/report/definition
//
// A PBIR definition has definition.pbir (the semantic model it binds to),
// definition/report.json (report filters), definition/pages/*/page.json
// (page filters and visual interactions) and
// definition/pages/*/visuals/*/visual.json (each visual's fields and
// filters). The older PBIR-Legacy format keeps everything in one report.json
// whose layout isn't documented, so it's refused with a plain reason.
package pbir

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
)

// ErrLegacy means the report is saved in the PBIR-Legacy format.
var ErrLegacy = errors.New("the report is saved in the older PBIR-Legacy format (one report.json file), " +
	"and Countermark reads only the PBIR format. Power BI converts a report to PBIR when someone edits and saves it in the Power BI service " +
	"or a recent Power BI Desktop")

// Report is a parsed report definition.
type Report struct {
	Model   ModelRef
	Filters []Filter
	Pages   []*Page
	// CustomVisuals are the visual types report.json lists as custom.
	CustomVisuals map[string]bool
	// ReportMeasures are measures defined in the report itself
	// (reportExtensions.json), by "Table|Measure", lower case.
	ReportMeasures map[string]bool
}

// ModelRef is the semantic model the report binds to, from definition.pbir.
type ModelRef struct {
	// ID is the model's item ID, from semanticmodelid= in the connection
	// string or pbiModelDatabaseName.
	ID string
	// Name is the model's name: Initial Catalog in the connection string,
	// or the folder name of a byPath reference.
	Name string
	// Workspace is the workspace name in the connection string's Data Source.
	Workspace string
	// Path is a byPath reference, like ../Sales.SemanticModel.
	Path string
}

// Page is one report page.
type Page struct {
	Name        string
	DisplayName string
	Type        string // "", "Drillthrough" or "Tooltip"
	Ordinal     int
	Filters     []Filter
	Visuals     []*Visual
	// noFilter holds source|target pairs whose interaction is NoFilter.
	noFilter map[string]bool
}

// Applies reports whether a slicer's selection reaches a visual on the page.
func (p *Page) Applies(slicer, target string) bool {
	return !p.noFilter[slicer+"|"+target]
}

// Visual is one visual on a page.
type Visual struct {
	Name   string
	Type   string
	Title  string
	Hidden bool
	Roles  []Role
	// Filters are the visual's own filters.
	Filters []Filter
	// Selection is a slicer's saved selection.
	Selection *FilterDef
	// FieldParameters is set when a field well uses a field parameter.
	FieldParameters bool
	// Group is set for a visual group container, which shows nothing itself.
	Group bool
}

// Role is one field well of a visual: Values, Category, Rows, Y...
type Role struct {
	Name   string
	Fields []Projection
}

// Projection is one field in a field well.
type Projection struct {
	Field   Expr
	Display string
	Active  bool
	Hidden  bool
}

// Filter is one filter card.
type Filter struct {
	Name       string
	Type       string
	Field      *Expr
	Def        *FilterDef
	HowCreated string
}

// FilterDef is a filter as a partial query: tables and conditions.
type FilterDef struct {
	From  []EntitySource `json:"From"`
	Where []struct {
		Condition Expr `json:"Condition"`
	} `json:"Where"`
}

// EntitySource names a table in a filter or query.
type EntitySource struct {
	Name       string `json:"Name"`
	Entity     string `json:"Entity"`
	Type       int    `json:"Type"`
	Expression *Expr  `json:"Expression"`
}

type filterConfig struct {
	Filters []struct {
		Name       string     `json:"name"`
		Type       string     `json:"type"`
		Field      *Expr      `json:"field"`
		Filter     *FilterDef `json:"filter"`
		HowCreated string     `json:"howCreated"`
	} `json:"filters"`
}

func (fc *filterConfig) list() []Filter {
	if fc == nil {
		return nil
	}
	var out []Filter
	for _, f := range fc.Filters {
		out = append(out, Filter{Name: f.Name, Type: f.Type, Field: f.Field, Def: f.Filter, HowCreated: f.HowCreated})
	}
	return out
}

type reportFile struct {
	FilterConfig        *filterConfig `json:"filterConfig"`
	PublicCustomVisuals []string      `json:"publicCustomVisuals"`
}

type pageFile struct {
	Name               string        `json:"name"`
	DisplayName        string        `json:"displayName"`
	Type               string        `json:"type"`
	FilterConfig       *filterConfig `json:"filterConfig"`
	VisualInteractions []struct {
		Source string `json:"source"`
		Target string `json:"target"`
		Type   string `json:"type"`
	} `json:"visualInteractions"`
}

type pagesFile struct {
	PageOrder []string `json:"pageOrder"`
}

type literalValue struct {
	Expr *Expr `json:"expr"`
}

type visualFile struct {
	Name     string `json:"name"`
	IsHidden bool   `json:"isHidden"`
	Visual   *struct {
		VisualType string `json:"visualType"`
		Query      *struct {
			QueryState map[string]struct {
				Projections []struct {
					Field       Expr   `json:"field"`
					DisplayName string `json:"displayName"`
					Active      *bool  `json:"active"`
					Hidden      bool   `json:"hidden"`
				} `json:"projections"`
				FieldParameters []json.RawMessage `json:"fieldParameters"`
			} `json:"queryState"`
		} `json:"query"`
		Objects map[string][]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"objects"`
		VisualContainerObjects map[string][]struct {
			Properties map[string]literalValue `json:"properties"`
		} `json:"visualContainerObjects"`
	} `json:"visual"`
	VisualGroup  json.RawMessage `json:"visualGroup"`
	FilterConfig *filterConfig   `json:"filterConfig"`
}

type pbirFile struct {
	Version          string `json:"version"`
	DatasetReference struct {
		ByPath *struct {
			Path string `json:"path"`
		} `json:"byPath"`
		ByConnection *struct {
			ConnectionString     string `json:"connectionString"`
			PbiModelDatabaseName string `json:"pbiModelDatabaseName"`
		} `json:"byConnection"`
	} `json:"datasetReference"`
}

type extensionsFile struct {
	Entities []struct {
		Name     string `json:"name"`
		Measures []struct {
			Name string `json:"name"`
		} `json:"measures"`
	} `json:"entities"`
}

var (
	rePage   = regexp.MustCompile(`^definition/pages/([^/]+)/page\.json$`)
	reVisual = regexp.MustCompile(`^definition/pages/([^/]+)/visuals/([^/]+)/visual\.json$`)
)

// Parse reads a report definition from its parts, by path. Each value is the
// part's decoded text.
func Parse(files map[string]string) (*Report, error) {
	r := &Report{CustomVisuals: map[string]bool{}, ReportMeasures: map[string]bool{}}
	if _, ok := files["definition/report.json"]; !ok {
		if _, legacy := files["report.json"]; legacy {
			return nil, ErrLegacy
		}
	}
	pbir, ok := files["definition.pbir"]
	if !ok {
		return nil, errors.New("the definition has no definition.pbir, so the report's semantic model isn't known")
	}
	if err := r.parseModel(pbir); err != nil {
		return nil, err
	}
	main, ok := files["definition/report.json"]
	if !ok {
		if _, legacy := files["report.json"]; legacy {
			return nil, ErrLegacy
		}
		return nil, errors.New("the definition has no definition/report.json, so it isn't in the PBIR format")
	}
	var rf reportFile
	if err := decode("definition/report.json", main, &rf); err != nil {
		return nil, err
	}
	r.Filters = rf.FilterConfig.list()
	for _, v := range rf.PublicCustomVisuals {
		r.CustomVisuals[v] = true
	}
	if ext, ok := files["definition/reportExtensions.json"]; ok {
		var ef extensionsFile
		if err := decode("definition/reportExtensions.json", ext, &ef); err != nil {
			return nil, err
		}
		for _, e := range ef.Entities {
			for _, m := range e.Measures {
				r.ReportMeasures[strings.ToLower(e.Name+"|"+m.Name)] = true
			}
		}
	}
	order := map[string]int{}
	if pf, ok := files["definition/pages/pages.json"]; ok {
		var po pagesFile
		if err := decode("definition/pages/pages.json", pf, &po); err != nil {
			return nil, err
		}
		for i, n := range po.PageOrder {
			order[n] = i + 1
		}
	}
	pages := map[string]*Page{}
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		m := rePage.FindStringSubmatch(p)
		if m == nil {
			continue
		}
		var pf pageFile
		if err := decode(p, files[p], &pf); err != nil {
			return nil, err
		}
		pg := &Page{Name: m[1], DisplayName: pf.DisplayName, Type: pf.Type, Filters: pf.FilterConfig.list(), noFilter: map[string]bool{}}
		if pg.DisplayName == "" {
			pg.DisplayName = pg.Name
		}
		for _, vi := range pf.VisualInteractions {
			if vi.Type == "NoFilter" {
				pg.noFilter[vi.Source+"|"+vi.Target] = true
			}
		}
		pg.Ordinal = order[m[1]]
		pages[m[1]] = pg
		r.Pages = append(r.Pages, pg)
	}
	for _, p := range paths {
		m := reVisual.FindStringSubmatch(p)
		if m == nil {
			continue
		}
		pg, ok := pages[m[1]]
		if !ok {
			return nil, fmt.Errorf("%s is in a page folder with no page.json", p)
		}
		v, err := parseVisual(p, files[p])
		if err != nil {
			return nil, err
		}
		if v.Name == "" {
			v.Name = m[2]
		}
		pg.Visuals = append(pg.Visuals, v)
	}
	if len(r.Pages) == 0 {
		return nil, errors.New("the definition has no pages")
	}
	sort.SliceStable(r.Pages, func(i, j int) bool {
		a, b := r.Pages[i].Ordinal, r.Pages[j].Ordinal
		if a == 0 || b == 0 {
			return a != 0 && b == 0
		}
		return a < b
	})
	return r, nil
}

func decode(name, text string, v any) error {
	if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "\uFEFF")), v); err != nil {
		return fmt.Errorf("%s can't be read: %w", name, err)
	}
	return nil
}

// reConn reads key=value pairs of a connection string.
var reConn = regexp.MustCompile(`(?i)(?:^|;)\s*([a-z ]+?)\s*=\s*("[^"]*"|[^;]*)`)

func (r *Report) parseModel(text string) error {
	var pf pbirFile
	if err := decode("definition.pbir", text, &pf); err != nil {
		return err
	}
	ref := pf.DatasetReference
	switch {
	case ref.ByConnection != nil:
		for _, m := range reConn.FindAllStringSubmatch(ref.ByConnection.ConnectionString, -1) {
			k := strings.ToLower(strings.TrimSpace(m[1]))
			v := strings.Trim(strings.TrimSpace(m[2]), `"`)
			switch k {
			case "semanticmodelid":
				r.Model.ID = v
			case "initial catalog":
				r.Model.Name = v
			case "data source":
				if i := strings.Index(strings.ToLower(v), "/myorg/"); i >= 0 {
					ws := strings.TrimSpace(v[i+len("/myorg/"):])
					if u, err := url.PathUnescape(ws); err == nil {
						ws = u
					}
					r.Model.Workspace = ws
				}
			}
		}
		if r.Model.ID == "" {
			r.Model.ID = strings.TrimSpace(ref.ByConnection.PbiModelDatabaseName)
		}
	case ref.ByPath != nil:
		r.Model.Path = ref.ByPath.Path
		base := path.Base(strings.ReplaceAll(ref.ByPath.Path, `\`, "/"))
		for _, suf := range []string{".SemanticModel", ".Dataset"} {
			base = strings.TrimSuffix(base, suf)
		}
		r.Model.Name = base
	}
	if r.Model.ID == "" && r.Model.Name == "" {
		return errors.New("definition.pbir doesn't name a semantic model: it has no byConnection with a semanticmodelid, and no byPath")
	}
	return nil
}

func parseVisual(name, text string) (*Visual, error) {
	var vf visualFile
	if err := decode(name, text, &vf); err != nil {
		return nil, err
	}
	v := &Visual{Name: vf.Name, Hidden: vf.IsHidden, Filters: vf.FilterConfig.list()}
	if vf.Visual == nil {
		v.Group = len(vf.VisualGroup) > 0
		return v, nil
	}
	v.Type = vf.Visual.VisualType
	if q := vf.Visual.Query; q != nil {
		var roles []string
		for k := range q.QueryState {
			roles = append(roles, k)
		}
		sort.Strings(roles)
		for _, k := range roles {
			st := q.QueryState[k]
			if len(st.FieldParameters) > 0 {
				v.FieldParameters = true
			}
			role := Role{Name: k}
			for _, p := range st.Projections {
				active := p.Active == nil || *p.Active
				role.Fields = append(role.Fields, Projection{Field: p.Field, Display: p.DisplayName, Active: active, Hidden: p.Hidden})
			}
			v.Roles = append(v.Roles, role)
		}
	}
	for _, t := range vf.Visual.VisualContainerObjects["title"] {
		if tv, ok := t.Properties["text"]; ok && tv.Expr != nil && tv.Expr.Literal != nil {
			if l, err := parseLiteral(tv.Expr.Literal.Value); err == nil && l.Kind == LitText {
				v.Title = strings.TrimSpace(l.Text)
			}
		}
	}
	for _, g := range vf.Visual.Objects["general"] {
		raw, ok := g.Properties["filter"]
		if !ok {
			continue
		}
		var sel struct {
			Filter *FilterDef `json:"filter"`
		}
		if err := json.Unmarshal(raw, &sel); err == nil && sel.Filter != nil {
			v.Selection = sel.Filter
		}
	}
	return v, nil
}
