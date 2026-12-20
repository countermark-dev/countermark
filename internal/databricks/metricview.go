// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/engines/dbsql"
	"github.com/countermark-dev/countermark/internal/model"
)

// metricViewYAML is the part of a metric view definition Countermark reads.
// Versions 0.1 and 1.1 both have it; `dimensions` is the older name of
// `fields`.
type metricViewYAML struct {
	Version    string    `yaml:"version"`
	Source     string    `yaml:"source"`
	Fields     []mvField `yaml:"fields"`
	Dimensions []mvField `yaml:"dimensions"`
	Measures   []mvField `yaml:"measures"`
}

type mvField struct {
	Name        string `yaml:"name"`
	Expr        string `yaml:"expr"`
	DisplayName string `yaml:"display_name"`
	Comment     string `yaml:"comment"`
	Format      struct {
		Type string `yaml:"type"` // number, currency, percentage, byte, date, date_time
	} `yaml:"format"`
}

func (f mvField) name() string {
	if f.Name != "" {
		return f.Name
	}
	return f.Expr // a derived name
}

// MetricView reads a metric view from its DESCRIBE ... AS JSON output into a
// catalog, and says how to query it. The calendar is made from the view's
// first date field; years, quarters and months are functions of it.
func MetricView(name string, info *TableInfo, fiscalStart int) (*model.Catalog, *dbsql.View, error) {
	if info.ViewText == "" {
		return nil, nil, fmt.Errorf("%s has no metric view definition. Is it a metric view?", name)
	}
	var y metricViewYAML
	if err := yaml.Unmarshal([]byte(info.ViewText), &y); err != nil {
		return nil, nil, fmt.Errorf("can't read the definition of %s: %w", name, err)
	}
	types := map[string]string{}
	for _, c := range info.Columns {
		types[strings.ToLower(c.Name)] = strings.ToLower(c.Type.Name)
	}
	fields := append(y.Fields, y.Dimensions...)
	cat := &model.Catalog{Name: lastPart(name)}
	view := &dbsql.View{Name: name, FiscalStart: fiscalStart}
	for _, f := range fields {
		t := types[strings.ToLower(f.name())]
		if view.DateField == "" && (t == "date" || strings.HasPrefix(t, "timestamp") || f.Format.Type == "date" || f.Format.Type == "date_time") {
			view.DateField = f.name()
		}
	}
	for _, f := range fields {
		n := f.name()
		t := types[strings.ToLower(n)]
		if n == view.DateField || (t != "" && t != "string" && !strings.HasPrefix(t, "varchar") && !strings.HasPrefix(t, "char")) {
			continue
		}
		if looksLikeKey(n) {
			continue
		}
		cat.Dimensions = append(cat.Dimensions, model.Dimension{Table: name, Column: n})
	}
	for _, m := range y.Measures {
		cat.Measures = append(cat.Measures, model.Measure{Name: m.name(), Table: name, Expression: m.Expr,
			Unit: unitOf(m), Description: m.Comment})
	}
	if len(cat.Measures) == 0 {
		return nil, nil, fmt.Errorf("%s has no measures", name)
	}
	if view.DateField != "" {
		cal := &model.Calendar{Table: name, DateColumn: view.DateField,
			Year: dbsql.YearField, Quarter: dbsql.QuarterField, Month: dbsql.MonthField,
			QuarterFormat: "%d", MonthFormat: "2006-01"}
		if fiscalStart > 1 {
			cal.FiscalYear, cal.FiscalQtr, cal.FiscalStart = dbsql.FiscalYearField, dbsql.FiscalQtrField, fiscalStart
			cal.FiscalYearFormat, cal.FiscalQtrFormat = "%d", "%d"
		}
		cat.Calendar = cal
	}
	return cat, view, nil
}

func unitOf(m mvField) model.Unit {
	switch m.Format.Type {
	case "currency":
		return model.UnitCurrency
	case "percentage":
		return model.UnitPercent
	}
	e := strings.ToUpper(strings.TrimSpace(m.Expr))
	if strings.HasPrefix(e, "COUNT(") || strings.HasPrefix(e, "COUNT_IF(") {
		return model.UnitCount
	}
	return model.UnitNumber
}

func lastPart(name string) string {
	parts := dbsql.SplitName(name)
	return parts[len(parts)-1]
}

func looksLikeKey(n string) bool {
	l := strings.ToLower(n)
	return strings.HasSuffix(l, "key") || strings.HasSuffix(l, "_id") || strings.HasSuffix(l, " id") || l == "id" ||
		(strings.HasSuffix(n, "ID") && len(n) > 2) || strings.HasSuffix(l, "_sk")
}
