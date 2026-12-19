// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// handModel builds a catalog without the model's definition: the measures
// are the ones named in the config, and the tables and columns come from
// COLUMNSTATISTICS(), which needs only Read and Build. The executeQueries docs
// rule out INFO functions and DMVs, but not COLUMNSTATISTICS. If it fails,
// the model gets measures and no calendar, and gen writes no model questions.
//
// What's lost against reading the definition: measure expressions (so
// failure causes can't compare definitions), units other than what the
// name suggests, relationships (every text column counts as a dimension),
// and the fiscal start month unless fiscal_start_month is set.
func (s *Session) handModel(ctx context.Context, st *modelState) (*model.Catalog, error) {
	tm := &TMDLModel{}
	if t, err := st.eng.Execute(ctx, "EVALUATE COLUMNSTATISTICS()"); err == nil {
		tm = fromColumnStats(t)
	}
	var ms []TMDLMeasure
	for _, m := range st.measures {
		ms = append(ms, TMDLMeasure{Name: strings.TrimSpace(m)})
	}
	if len(tm.Tables) == 0 {
		tm.Tables = append(tm.Tables, TMDLTable{Name: "_measures"})
	}
	tm.Tables[0].Measures = ms
	st.tm = tm
	st.eng.Text = tm.TextColumns()
	cat := tm.Catalog(st.name, st.fiscalStart)
	// With no relationships, every visible text column outside the date table is a dimension.
	cat.Dimensions = nil
	for _, t := range tm.Tables {
		if cat.Calendar != nil && strings.EqualFold(t.Name, cat.Calendar.Table) {
			continue
		}
		for _, c := range t.Columns {
			if c.DataType == "string" && !looksLikeKey(c.Name) && !strings.HasPrefix(c.Name, "RowNumber") {
				cat.Dimensions = append(cat.Dimensions, model.Dimension{Table: t.Name, Column: c.Name})
			}
		}
	}
	if cal := cat.Calendar; cal != nil {
		if err := s.dateRange(ctx, st, cal, cal.Table+"["+cal.DateColumn+"]"); err != nil {
			cat.Calendar = nil
		} else {
			s.learnFormats(ctx, st.eng, cal)
		}
	}
	return cat, nil
}

// fromColumnStats turns COLUMNSTATISTICS() rows into tables and columns.
// Columns are typed by their values: a date in Min means dateTime, a Max
// Length means text, anything else is a number. A table with a date column
// and "date" or "calendar" in its name is the date table.
func fromColumnStats(t *model.ResultTable) *TMDLModel {
	col := map[string]int{}
	for i, c := range t.Columns {
		col[strings.Trim(c, "[]")] = i
	}
	get := func(r []model.Value, name string) model.Value {
		if i, ok := col[name]; ok && i < len(r) {
			return r[i]
		}
		return model.Value{}
	}
	m := &TMDLModel{}
	idx := map[string]int{}
	for _, r := range t.Rows {
		table, column := get(r, "Table Name").Text, get(r, "Column Name").Text
		if table == "" || column == "" || strings.HasPrefix(column, "RowNumber-") {
			continue
		}
		typ := "int64"
		if _, err := parseDate(get(r, "Min").Text); err == nil {
			typ = "dateTime"
		} else if l := get(r, "Max Length"); l.Num != nil && *l.Num > 0 {
			typ = "string"
		} else if mn := get(r, "Min"); mn.Num == nil && mn.Text != "" {
			typ = "string"
		}
		i, ok := idx[table]
		if !ok {
			i = len(m.Tables)
			idx[table] = i
			m.Tables = append(m.Tables, TMDLTable{Name: table})
		}
		m.Tables[i].Columns = append(m.Tables[i].Columns, TMDLColumn{Name: column, DataType: typ})
	}
	for i := range m.Tables {
		n := strings.ToLower(m.Tables[i].Name)
		if !strings.Contains(n, "date") && !strings.Contains(n, "calendar") {
			continue
		}
		for _, c := range m.Tables[i].Columns {
			if c.DataType == "dateTime" {
				m.Tables[i].DataCategory = "Time"
				break
			}
		}
	}
	return m
}
