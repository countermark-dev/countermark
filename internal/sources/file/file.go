// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package file reads question files: CSV, Excel, YAML or JSON with a
// question and an answer on each row. Tests from files are grade B.
package file

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xuri/excelize/v2"
	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// Row is one question in a file.
type Row struct {
	ID        string `json:"id" yaml:"id"`
	Question  string `json:"question" yaml:"question"`
	Answer    string `json:"answer" yaml:"answer"`
	Tolerance string `json:"tolerance" yaml:"tolerance"`
	Notes     string `json:"notes" yaml:"notes"`
	line      int
}

// Source is a question file.
type Source struct {
	Path string
	// Open lets tests and the demo read from memory.
	Open func() (io.ReadCloser, error)
}

// New returns a source for the file at path.
func New(path string) *Source { return &Source{Path: path} }

// Kind is "file".
func (s *Source) Kind() string { return "file" }

// Grade is B: people wrote these answers.
func (s *Source) Grade() model.Grade { return model.GradeB }

// Name is the source label stored on each test.
func (s *Source) Name() string { return "file:" + filepath.ToSlash(s.Path) }

// Discover returns an empty catalog: a question file has no model.
func (s *Source) Discover(ctx context.Context) (*model.Catalog, error) {
	return &model.Catalog{Name: filepath.Base(s.Path)}, nil
}

// Tests reads every row into a test with its answer.
func (s *Source) Tests(ctx context.Context, _ *model.Catalog, _ model.GenOptions) ([]model.Test, error) {
	rows, err := s.Read()
	if err != nil {
		return nil, err
	}
	var out []model.Test
	for _, r := range rows {
		t, err := r.Test(s.Name())
		if err != nil {
			return nil, &model.FileError{Path: s.Path, Problem: fmt.Sprintf("row %d: %v", r.line, err),
				Fix: "correct that row, or remove it", Err: err}
		}
		out = append(out, t)
	}
	return out, nil
}

// Read parses the file by its extension. Every error is a *model.FileError.
func (s *Source) Read() ([]Row, error) {
	rows, err := s.read()
	if err == nil {
		return rows, nil
	}
	var fe *model.FileError
	if errors.As(err, &fe) {
		return nil, err
	}
	var miss *missingColumn
	if errors.As(err, &miss) {
		return nil, &model.FileError{Path: s.Path, Err: err,
			Problem: fmt.Sprintf("the first row has no column named %s (found: %s)", miss.name, strings.Join(miss.found, ", ")),
			Fix:     fmt.Sprintf("add a column named %s to the first row. Every question file needs a question and an answer column, in any order", miss.name)}
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, &model.FileError{Path: s.Path, Err: err, Problem: "the file doesn't exist",
			Fix: "check the path under sources: in countermark.yaml. It's relative to the folder you run countermark in"}
	}
	return nil, &model.FileError{Path: s.Path, Err: err, Problem: err.Error(), Fix: "correct the file and run the command again"}
}

// missingColumn is a header row without a column the file needs.
type missingColumn struct {
	name  string
	found []string
}

func (m *missingColumn) Error() string {
	return fmt.Sprintf("the first row needs a column named %s (found: %s)", m.name, strings.Join(m.found, ", "))
}

func (s *Source) read() ([]Row, error) {
	open := s.Open
	if open == nil {
		open = func() (io.ReadCloser, error) { return os.Open(s.Path) }
	}
	f, err := open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	switch strings.ToLower(filepath.Ext(s.Path)) {
	case ".csv":
		return readCSV(f)
	case ".xlsx", ".xlsm":
		return readXLSX(f)
	case ".yaml", ".yml":
		var rows []Row
		if err := yaml.NewDecoder(f).Decode(&rows); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("it doesn't parse as YAML: %w", err)
		}
		return number(rows), nil
	case ".json":
		var rows []Row
		if err := json.NewDecoder(f).Decode(&rows); err != nil {
			return nil, fmt.Errorf("it doesn't parse as JSON: %w", err)
		}
		return number(rows), nil
	}
	return nil, fmt.Errorf("question files must be .csv, .xlsx, .yaml or .json")
}

func number(rows []Row) []Row {
	for i := range rows {
		rows[i].line = i + 1
	}
	return rows
}

func readCSV(r io.Reader) ([]Row, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true
	recs, err := cr.ReadAll()
	if err != nil {
		return nil, err
	}
	return fromRecords(recs)
}

func readXLSX(r io.Reader) ([]Row, error) {
	f, err := excelize.OpenReader(r)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, fmt.Errorf("the workbook has no sheets")
	}
	recs, err := f.GetRows(sheets[0])
	if err != nil {
		return nil, err
	}
	return fromRecords(recs)
}

// fromRecords reads a header row, then data rows. Columns are matched by name, in any order.
func fromRecords(recs [][]string) ([]Row, error) {
	if len(recs) == 0 {
		return nil, fmt.Errorf("the file is empty")
	}
	col := map[string]int{}
	for i, h := range recs[0] {
		col[strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, utf8BOM)))] = i
	}
	qi, ok := col["question"]
	if !ok {
		return nil, &missingColumn{name: "question", found: recs[0]}
	}
	ai, ok := col["answer"]
	if !ok {
		return nil, &missingColumn{name: "answer", found: recs[0]}
	}
	get := func(rec []string, name string) string {
		i, ok := col[name]
		if !ok || i >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[i])
	}
	var rows []Row
	for n, rec := range recs[1:] {
		if qi >= len(rec) || strings.TrimSpace(rec[qi]) == "" {
			continue
		}
		a := ""
		if ai < len(rec) {
			a = strings.TrimSpace(rec[ai])
		}
		rows = append(rows, Row{
			ID: get(rec, "id"), Question: strings.TrimSpace(rec[qi]), Answer: a,
			Tolerance: get(rec, "tolerance"), Notes: get(rec, "notes"), line: n + 2,
		})
	}
	return rows, nil
}

// Test turns a row into a grade B test.
func (r Row) Test(source string) (model.Test, error) {
	if r.Answer == "" {
		return model.Test{}, fmt.Errorf("%q has no answer", r.Question)
	}
	if r.Tolerance != "" {
		if _, err := score.ParseTolerance(r.Tolerance); err != nil {
			return model.Test{}, err
		}
	}
	ans, unit, err := ParseAnswer(r.Answer)
	if err != nil {
		return model.Test{}, fmt.Errorf("%q: %w", r.Question, err)
	}
	t := model.Test{
		Grade: model.GradeB, Source: source, Kind: gen.KindFile, Question: r.Question,
		Expected: ans, Unit: unit, Tolerance: r.Tolerance, Notes: r.Notes,
		ComputedBy: source,
		SourceHash: gen.Hash(source, r.Question, r.Answer, r.Tolerance),
	}
	if r.ID != "" {
		t.Notes = strings.TrimSpace("id in file: " + r.ID + ". " + t.Notes)
	}
	return t, nil
}

// ParseAnswer reads "38.9%", "$4,812,336.52", "1204" or "Helmets, Gloves, Locks".
func ParseAnswer(s string) (model.Answer, model.Unit, error) {
	nums := score.Extract(s)
	if len(nums) == 1 && len(strings.TrimSpace(strings.Replace(s, nums[0].Raw, "", 1))) <= 3 {
		n := nums[0]
		switch {
		case n.Percent:
			return model.NumAnswer(n.Value / 100), model.UnitPercent, nil
		case n.Currency != "":
			return model.NumAnswer(n.Value), model.UnitCurrency, nil
		default:
			return model.NumAnswer(n.Value), model.UnitNumber, nil
		}
	}
	if len(nums) == 0 {
		var list []string
		s = strings.NewReplacer(" and ", ",", " & ", ",").Replace(s)
		for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '|' || r == '\n' }) {
			p = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "and "))
			if p != "" {
				list = append(list, p)
			}
		}
		if len(list) > 0 {
			return model.Answer{List: list}, model.UnitList, nil
		}
	}
	return model.Answer{}, "", fmt.Errorf("answer %q isn't one number or a list of names", s)
}

// utf8BOM is the byte order mark Excel puts at the start of CSV files.
var utf8BOM = string([]byte{0xEF, 0xBB, 0xBF})
