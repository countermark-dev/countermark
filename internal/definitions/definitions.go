// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package definitions reads and writes definitions.yaml: the measure
// definitions a team trusts on a database that has no semantic model, like
// a lakehouse, a warehouse or a KQL database. Each one says how a measure is
// worked out (an expression, a table, a date column and default filters)
// and where it came from:
//
//	definitions:
//	  - name: Sales
//	    expr: SUM(SalesAmount)
//	    table: dbo.sales
//	    date_column: OrderDate
//	    filter: Status <> 'Cancelled'
//	    source: confirmed
//	    confirmed_by: Ada Lovelace
//	    confirmed_at: 2026-12-23
//
// A confirmed definition, and one taken from the agent's own example
// queries, gives right answers at High confidence (grade A), as a semantic
// model's measures do. One suggested from query history gives Medium (grade
// B): history ranks definitions, it never confirms one by itself.
package definitions

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/model"
)

// FileName is the file's name, next to countermark.yaml.
const FileName = "definitions.yaml"

// Where a definition came from.
const (
	SourceConfirmed    = "confirmed"     // a person confirmed it
	SourceAgentExample = "agent-example" // the agent's own example query computes it
	SourceHistory      = "history"       // suggested from query history
)

// Sources lists the values of source.
var Sources = []string{SourceConfirmed, SourceAgentExample, SourceHistory}

// Definition is one measure's trusted definition.
type Definition struct {
	Name       string   `yaml:"name"`
	Expr       string   `yaml:"expr"`
	Table      string   `yaml:"table"`
	DateColumn string   `yaml:"date_column"`
	Filter     string   `yaml:"filter,omitempty"`
	Dimensions []string `yaml:"dimensions,omitempty"`
	Source     string   `yaml:"source"`
	// ConfirmedBy and ConfirmedAt say who confirmed it and when (a date,
	// 2026-12-23). Set for source confirmed.
	ConfirmedBy string `yaml:"confirmed_by,omitempty"`
	ConfirmedAt string `yaml:"confirmed_at,omitempty"`
	// Question and Query are the agent's example a definition was taken
	// from, for source agent-example.
	Question string `yaml:"question,omitempty"`
	Query    string `yaml:"query,omitempty"`
	// Queries is how many history queries computed it this way, for
	// source history.
	Queries int64 `yaml:"queries,omitempty"`
}

// File is definitions.yaml.
type File struct {
	Version     int          `yaml:"version"`
	Definitions []Definition `yaml:"definitions"`
}

// PathFor is definitions.yaml in the same folder as a config file.
func PathFor(configPath string) string {
	if configPath == "" {
		return FileName
	}
	return filepath.Join(filepath.Dir(configPath), FileName)
}

// Error is a problem in definitions.yaml, with its fix.
type Error struct{ Path, What, Fix string }

func (e *Error) Error() string { return e.Path + ": " + e.What }

var dateRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// Load reads a definitions file. A file that isn't there is an empty one.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &File{Version: 1}, nil
	}
	if err != nil {
		return nil, &Error{Path: path, What: err.Error(), Fix: "check the file can be read"}
	}
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, &Error{Path: path, What: err.Error(), Fix: "each definition needs name, expr, table, date_column and source"}
	}
	if f.Version == 0 {
		f.Version = 1
	}
	if err := f.Check(); err != nil {
		var e *Error
		if errors.As(err, &e) {
			e.Path = path
		}
		return nil, err
	}
	return &f, nil
}

// Check says what's wrong with the definitions, if anything.
func (f *File) Check() error {
	seen := map[string]bool{}
	for i, d := range f.Definitions {
		at := fmt.Sprintf("definitions[%d]", i)
		if d.Name != "" {
			at = "definition " + d.Name
		}
		for _, req := range []struct{ k, v string }{{"name", d.Name}, {"expr", d.Expr}, {"table", d.Table}, {"date_column", d.DateColumn}} {
			if strings.TrimSpace(req.v) == "" {
				return &Error{What: at + " has no " + req.k, Fix: "every definition needs name, expr, table and date_column"}
			}
		}
		switch d.Source {
		case SourceConfirmed:
			if d.ConfirmedBy == "" || d.ConfirmedAt == "" {
				return &Error{What: at + " is confirmed but doesn't say who confirmed it or when",
					Fix: "confirm it with: countermark definitions confirm " + quoteName(d.Name) + " --by \"Your Name\""}
			}
			if !dateRE.MatchString(d.ConfirmedAt) {
				return &Error{What: fmt.Sprintf("%s has confirmed_at %q", at, d.ConfirmedAt), Fix: "write the date as 2026-12-23"}
			}
		case SourceAgentExample:
			if d.Query == "" {
				return &Error{What: at + " comes from the agent's examples but has no query", Fix: "add the example's query under query:"}
			}
		case SourceHistory:
		default:
			return &Error{What: fmt.Sprintf("%s has source %q", at, d.Source), Fix: "use one of: " + strings.Join(Sources, ", ")}
		}
		k := strings.ToLower(d.Name)
		if seen[k] {
			return &Error{What: "two definitions are named " + d.Name, Fix: "keep one of them: countermark definitions remove " + quoteName(d.Name)}
		}
		seen[k] = true
	}
	return nil
}

func quoteName(n string) string {
	if strings.ContainsAny(n, " '\"") {
		return `"` + n + `"`
	}
	return n
}

// Save writes the file.
func (f *File) Save(path string) error {
	if err := f.Check(); err != nil {
		return err
	}
	var b bytes.Buffer
	b.WriteString("# Measure definitions your team trusts. Countermark works out right answers\n" +
		"# from them: confirmed ones and ones from your agent's examples at High\n" +
		"# confidence, ones suggested from query history at Medium.\n" +
		"# See https://countermark.sh/docs/definitions\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

// Find returns the definition with this name, matched without case.
func (f *File) Find(name string) (int, bool) {
	for i, d := range f.Definitions {
		if strings.EqualFold(d.Name, name) {
			return i, true
		}
	}
	return -1, false
}

// Put adds a definition, or replaces the one with its name.
func (f *File) Put(d Definition) {
	if i, ok := f.Find(d.Name); ok {
		f.Definitions[i] = d
		return
	}
	f.Definitions = append(f.Definitions, d)
}

// Remove takes out the definition with this name, and says if there was one.
func (f *File) Remove(name string) bool {
	i, ok := f.Find(name)
	if !ok {
		return false
	}
	f.Definitions = append(f.Definitions[:i], f.Definitions[i+1:]...)
	return true
}

// Grade is how far right answers from the definition can be trusted.
func (d Definition) Grade() model.Grade {
	if d.Source == SourceHistory {
		return model.GradeB
	}
	return model.GradeA
}

// Label says where the definition came from, as people read it.
func (d Definition) Label() string {
	switch d.Source {
	case SourceConfirmed:
		return "Confirmed by " + d.ConfirmedBy + " on " + d.ConfirmedAt
	case SourceAgentExample:
		return "From your agent's examples"
	case SourceHistory:
		if d.Queries > 0 {
			return fmt.Sprintf("Suggested from query history (%d queries)", d.Queries)
		}
		return "Suggested from query history"
	}
	return d.Source
}

// Merge puts the definitions into an engine's measures list, the raw list
// countermark.yaml gives under engine.<name>.measures. A definition replaces
// the measure with its name; its dimensions, joins and calendar stay when
// the table is the same and the definition names no dimensions. Other
// definitions of the measure are dropped: a trusted definition settles
// which one is meant. The result is a new list; raw isn't changed.
func Merge(raw any, defs []Definition) any {
	if len(defs) == 0 {
		return raw
	}
	var list []any
	if l, ok := raw.([]any); ok {
		list = append(list, l...)
	}
	for _, d := range defs {
		m := map[string]any{}
		at := -1
		for i, item := range list {
			old, ok := item.(map[string]any)
			if ok && strings.EqualFold(fmt.Sprint(old["name"]), d.Name) {
				at = i
				if strings.EqualFold(fmt.Sprint(old["table"]), d.Table) {
					for _, k := range []string{"dimensions", "joins", "calendar", "fiscal_start_month", "unit"} {
						if v, ok := old[k]; ok {
							m[k] = v
						}
					}
				}
				break
			}
		}
		m["name"], m["expr"], m["table"], m["date_column"] = d.Name, d.Expr, d.Table, d.DateColumn
		if d.Filter != "" {
			m["filter"] = d.Filter
		}
		if len(d.Dimensions) > 0 {
			dims := make([]any, len(d.Dimensions))
			for i, x := range d.Dimensions {
				dims[i] = x
			}
			m["dimensions"] = dims
		}
		m["evidence"] = d.Label()
		if d.Grade() == model.GradeB {
			m["grade"] = "B"
		}
		if at >= 0 {
			list[at] = m
		} else {
			list = append(list, m)
		}
	}
	return list
}

// Counts are how many measures are confirmed, suggested or unconfirmed,
// for doctor.
type Counts struct {
	Confirmed   int // confirmed or from the agent's examples
	Suggested   int // suggested from query history
	Unconfirmed int // measures in countermark.yaml discovery found, with no definition
}

// Count works out the counts for the measures in countermark.yaml, the raw
// list under engine.<name>.measures, and the definitions file. A measure a
// person wrote in countermark.yaml (no grade) counts as confirmed.
func Count(raw any, f *File) Counts {
	var c Counts
	defined := map[string]bool{}
	for _, d := range f.Definitions {
		defined[strings.ToLower(d.Name)] = true
		if d.Source == SourceHistory {
			c.Suggested++
		} else {
			c.Confirmed++
		}
	}
	list, _ := raw.([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok || defined[strings.ToLower(fmt.Sprint(m["name"]))] {
			continue
		}
		if g, _ := m["grade"].(string); g == "B" || g == "C" {
			c.Unconfirmed++
		} else {
			c.Confirmed++
		}
	}
	return c
}
