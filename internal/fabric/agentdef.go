// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// A data agent definition (Fabric REST docs, "Data agent definition") has:
//
//	Files/Config/data_agent.json
//	Files/Config/draft/stage_config.json                         aiInstructions
//	Files/Config/draft/{type}-{name}/datasource.json             artifactId, workspaceId, displayName, type
//	Files/Config/draft/{type}-{name}/fewshots.json               {"fewShots":[{"id","question","query"}]}
//	Files/Config/published/...                                   the same, as last published
//
// The published copy is what the agent answers with, so it wins when present.

// AgentDef is what Countermark reads from a data agent definition.
type AgentDef struct {
	Instructions string
	Published    bool
	Sources      []AgentSource
}

// AgentSource is one data source of the agent, with its example queries.
type AgentSource struct {
	Type        string // lakehouse_tables, data_warehouse, semantic_model, kusto, ...
	Name        string
	ArtifactID  string
	WorkspaceID string
	Examples    []FewShot
}

// FewShot is one example query.
type FewShot struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Query    string `json:"query"`
}

// Kind folds the spellings the docs use ("lakehouse-tables", "lakehouse_tables") into one.
func (s AgentSource) Kind() string {
	return strings.ReplaceAll(strings.ToLower(s.Type), "-", "_")
}

// Dialect is the query language of the source's example queries.
func (s AgentSource) Dialect() string {
	switch s.Kind() {
	case "semantic_model":
		return "dax"
	case "kusto":
		return "kql"
	case "graph":
		return "gql"
	case "lakehouse_tables", "lakehouse", "data_warehouse", "mirrored_database", "mirrored_azure_databricks", "sql_database":
		return "tsql"
	}
	return ""
}

// Label is "lakehouse SalesLH".
func (s AgentSource) Label() string {
	k := strings.NewReplacer("_", " ").Replace(s.Kind())
	k = strings.TrimSuffix(k, " tables")
	return k + " " + s.Name
}

// ParseAgentDefinition reads the parts of a DataAgent definition.
func ParseAgentDefinition(parts []Part) (*AgentDef, error) {
	type stage struct {
		instructions string
		sources      map[string]*AgentSource
	}
	stages := map[string]*stage{}
	get := func(s string) *stage {
		if stages[s] == nil {
			stages[s] = &stage{sources: map[string]*AgentSource{}}
		}
		return stages[s]
	}
	sawConfig := false
	for _, p := range parts {
		segs := strings.Split(strings.TrimPrefix(p.Path, "/"), "/")
		if len(segs) < 3 || !strings.EqualFold(segs[0], "Files") || !strings.EqualFold(segs[1], "Config") {
			continue
		}
		sawConfig = true
		if len(segs) < 4 {
			continue
		}
		st := strings.ToLower(segs[2])
		if st != "draft" && st != "published" {
			continue
		}
		text, err := p.Text()
		if err != nil {
			return nil, err
		}
		file := strings.ToLower(path.Base(p.Path))
		if len(segs) == 4 && file == "stage_config.json" {
			var v struct {
				AIInstructions string `json:"aiInstructions"`
			}
			if err := json.Unmarshal([]byte(text), &v); err != nil {
				return nil, fmt.Errorf("%s can't be read: %w", p.Path, err)
			}
			get(st).instructions = v.AIInstructions
			continue
		}
		if len(segs) != 5 {
			continue
		}
		dir := segs[3]
		src := get(st).sources[dir]
		if src == nil {
			src = &AgentSource{}
			if t, n, ok := strings.Cut(dir, "-"); ok {
				src.Type, src.Name = t, n
			}
			get(st).sources[dir] = src
		}
		switch file {
		case "datasource.json":
			var v struct {
				ArtifactID  string `json:"artifactId"`
				WorkspaceID string `json:"workspaceId"`
				DisplayName string `json:"displayName"`
				Type        string `json:"type"`
			}
			if err := json.Unmarshal([]byte(text), &v); err != nil {
				return nil, fmt.Errorf("%s can't be read: %w", p.Path, err)
			}
			src.ArtifactID, src.WorkspaceID = v.ArtifactID, v.WorkspaceID
			if v.DisplayName != "" {
				src.Name = v.DisplayName
			}
			if v.Type != "" {
				src.Type = v.Type
			}
		case "fewshots.json":
			var v struct {
				FewShots []FewShot `json:"fewShots"`
			}
			if err := json.Unmarshal([]byte(text), &v); err != nil {
				return nil, fmt.Errorf("%s can't be read: %w", p.Path, err)
			}
			src.Examples = v.FewShots
		}
	}
	if !sawConfig {
		return nil, fmt.Errorf("this isn't a data agent definition: there's no Files/Config folder")
	}
	pick := stages["published"]
	def := &AgentDef{Published: pick != nil}
	if pick == nil {
		pick = stages["draft"]
	}
	if pick == nil {
		return def, nil
	}
	def.Instructions = pick.instructions
	dirs := make([]string, 0, len(pick.sources))
	for d := range pick.sources {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		def.Sources = append(def.Sources, *pick.sources[d])
	}
	return def, nil
}

// ExampleQueries lists the examples Countermark can check: DAX on a semantic
// model and T-SQL on a lakehouse or warehouse. Others (KQL, GQL) are counted
// in skipped.
func (d *AgentDef) ExampleQueries() (out []model.ExampleQuery, skipped int) {
	n := 0
	per := map[string]int{}
	for _, s := range d.Sources {
		per[s.Dialect()]++
	}
	for _, s := range d.Sources {
		dia := s.Dialect()
		for _, e := range s.Examples {
			if strings.TrimSpace(e.Question) == "" || strings.TrimSpace(e.Query) == "" {
				continue
			}
			if dia != "dax" && dia != "tsql" {
				skipped++
				continue
			}
			n++
			text := strings.TrimSpace(e.Query)
			if per[dia] > 1 {
				// Several sources speak this dialect: say which one the query is for.
				text = onPrefix + s.Name + "\n" + text
			}
			out = append(out, model.ExampleQuery{Number: n, Question: strings.TrimSpace(e.Question), Dialect: dia, Text: text})
		}
	}
	return out, skipped
}
