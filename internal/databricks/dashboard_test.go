// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/databricks/databrickstest"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// testCols answers column probes like a warehouse would for main.sales.orders.
func testCols(probes *[]string) ColumnsFunc {
	return func(sql string) ([]DashColumn, error) {
		if probes != nil {
			*probes = append(*probes, sql)
		}
		if err := readonly.CheckSelect(sql); err != nil {
			return nil, fmt.Errorf("a probe that fails the check was sent: %w", err)
		}
		if strings.Contains(sql, "missing_table") {
			return nil, &SQLError{Code: "BAD_REQUEST", Message: "[TABLE_OR_VIEW_NOT_FOUND] The table or view `missing_table` cannot be found."}
		}
		if strings.Contains(sql, "network_down") {
			return nil, errors.New("can't reach the workspace")
		}
		return []DashColumn{{"order_date", "DATE"}, {"ordered_at", "TIMESTAMP"}, {"region", "STRING"}, {"category", "STRING"},
			{"amount", "DECIMAL"}, {"customer_id", "LONG"}, {"year", "INT"}}, nil
	}
}

func fixture(t *testing.T) string {
	b, err := json.Marshal(databrickstest.DashboardJSON())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPlanDashboardFixture(t *testing.T) {
	var probes []string
	plan, err := PlanDashboard("Sales overview", fixture(t), DashboardRef{}, testCols(&probes))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Widgets != 13 {
		t.Errorf("read %d widgets, want 13 (filters aren't counted)", plan.Widgets)
	}
	var got []string
	for _, q := range plan.Questions {
		got = append(got, q.Question)
	}
	want := []string{
		"What was the total amount in West?",
		"How many orders were there in West?",
		"How many customers were there in West?",
		"Which 3 categories had the highest total amount in West?",
		"Which 3 months had the highest total amount in West?",
		"What was the yearly amount in 2025?",
		"Which 3 regions had the highest total amount in 2025?",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("questions:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	first := plan.Questions[0]
	wantSQL := "SELECT SUM(`amount`) AS v\nFROM (\nSELECT order_date, region, category, amount, customer_id\nFROM main.sales.orders\nWHERE status = 'paid'\n) AS d\nWHERE `region` = 'West'"
	if first.SQL != wantSQL || first.Unit != model.UnitCurrency || first.List {
		t.Errorf("first question:\n%s\n%s %v", first.SQL, first.Unit, first.List)
	}
	if ev := first.Evidence("Sales overview"); ev != `Dashboard "Sales overview", page "Overview", widget "Total amount"` {
		t.Errorf("evidence %s", ev)
	}
	if plan.Questions[1].Unit != model.UnitCount || plan.Questions[2].Widget != "Customers" {
		t.Errorf("%+v %+v", plan.Questions[1], plan.Questions[2])
	}
	month := plan.Questions[4]
	if !month.List || month.Unit != model.UnitList ||
		!strings.Contains(month.SQL, "SELECT DATE_FORMAT(DATE_TRUNC('MONTH', `order_date`), 'yyyy-MM') AS name, SUM(`amount`) AS v") ||
		!strings.HasSuffix(month.SQL, "GROUP BY 1\nORDER BY v DESC, name\nLIMIT 3") {
		t.Errorf("month question:\n%s", month.SQL)
	}
	if year := plan.Questions[5]; !strings.Contains(year.SQL, "WHERE YEAR(order_date) = 2025\n) AS d") {
		t.Errorf("the saved parameter should be in the SQL:\n%s", year.SQL)
	}
	for _, q := range plan.Questions {
		if err := readonly.CheckSelect(q.SQL); err != nil {
			t.Errorf("%s: %v", q.Question, err)
		}
	}
	reasons := map[string][]string{}
	for _, s := range plan.Skips {
		reasons[s.Reason] = append(reasons[s.Reason], s.Widget)
	}
	wantSkips := map[string]string{
		SkipNoNumber: "t_note,Orders",
		SkipCustom:   "Average order",
		SkipUnknown:  "Total discount",
		SkipParam:    "Open amount",
		SkipGuard:    "Cleaned amount",
	}
	for r, w := range wantSkips {
		if strings.Join(reasons[r], ",") != w {
			t.Errorf("%s: %v, want %s", r, reasons[r], w)
		}
	}
	if len(plan.Skips) != 6 {
		t.Errorf("skips %+v", plan.Skips)
	}
	// The dataset that writes is never sent, not even to read its columns.
	for _, p := range probes {
		if strings.Contains(p, "DELETE") {
			t.Errorf("sent %s", p)
		}
	}
	// One probe per dataset as filled in, not one per widget.
	if len(probes) != 2 {
		t.Errorf("%d probes: %v", len(probes), probes)
	}
	sk := plan.Skipped("dashboard:Sales overview")
	if sk[0].Reason != SkipNoNumber || sk[0].Count != 2 || sk[0].What != "widget" {
		t.Errorf("%+v", sk)
	}
}

// dash builds a one-page dashboard from datasets, page widgets and global
// filter widgets, as JSON text.
func dash(datasets, widgets, globals string) string {
	s := `{"datasets": [` + datasets + `], "pages": [{"name": "p1", "displayName": "Main", "pageType": "PAGE_TYPE_CANVAS", "layout": [` + widgets + `]}`
	if globals != "" {
		s += `, {"name": "g1", "displayName": "Global filters", "pageType": "PAGE_TYPE_GLOBAL_FILTERS", "layout": [` + globals + `]}`
	}
	return s + `]}`
}

const ordersDS = `{"name": "o", "displayName": "Orders", "queryLines": ["SELECT * FROM main.sales.orders"]}`

func counter(name, dataset, expr string) string {
	return `{"widget": {"name": "` + name + `", "queries": [{"name": "main_query", "query": {"datasetName": "` + dataset + `", "fields": [{"name": "f", "expression": ` +
		jsonText(expr) + `}], "disaggregated": false}}], "spec": {"version": 2, "widgetType": "counter", "encodings": {"value": {"fieldName": "f"}}, "frame": {"title": "` + name + `", "showTitle": true}}}}`
}

func jsonText(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func plan1(t *testing.T, serialized string) *DashPlan {
	t.Helper()
	p, err := PlanDashboard("D", serialized, DashboardRef{}, testCols(nil))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDashboardSkipReasons(t *testing.T) {
	for _, c := range []struct {
		name, serialized, reason string
	}{
		{"dataset writes", dash(`{"name": "w", "queryLines": ["INSERT INTO main.sales.log SELECT * FROM main.sales.orders"]}`, counter("Total", "w", "SUM(`amount`)"), ""), SkipGuard},
		{"two statements", dash(`{"name": "w", "query": "SELECT 1; DROP TABLE main.sales.orders"}`, counter("Total", "w", "SUM(`amount`)"), ""), SkipGuard},
		{"select into", dash(`{"name": "w", "query": "SELECT * INTO main.sales.copy FROM main.sales.orders"}`, counter("Total", "w", "SUM(`amount`)"), ""), SkipGuard},
		{"no saved value", dash(`{"name": "p", "query": "SELECT * FROM main.sales.orders WHERE region = :region", "parameters": [{"keyword": "region", "dataType": "STRING"}]}`,
			counter("Total", "p", "SUM(`amount`)"), ""), SkipParam},
		{"undefined parameter", dash(`{"name": "p", "query": "SELECT * FROM main.sales.orders WHERE region = :region"}`, counter("Total", "p", "SUM(`amount`)"), ""), SkipParam},
		{"relative range", dash(`{"name": "p", "query": "SELECT * FROM main.sales.orders WHERE order_date BETWEEN :r.min AND :r.max", "parameters": [{"keyword": "r", "dataType": "DATE", "complexType": "RANGE",
			"defaultSelection": {"range": {"dataType": "DATE", "min": {"value": "now-12M/M"}, "max": {"value": "now/M"}}}}]}`, counter("Total", "p", "SUM(`amount`)"), ""), SkipParam},
		{"bad saved number", dash(`{"name": "p", "query": "SELECT * FROM main.sales.orders WHERE year = :y", "parameters": [{"keyword": "y", "dataType": "INTEGER",
			"defaultSelection": {"values": {"dataType": "INTEGER", "values": [{"value": "2025 OR 1=1"}]}}}]}`, counter("Total", "p", "SUM(`amount`)"), ""), SkipParam},
		{"calculation", dash(ordersDS, counter("Margin", "o", "SUM(`amount`) - SUM(`cost`)"), ""), SkipCustom},
		{"measure", dash(ordersDS, counter("Revenue", "o", "MEASURE(`Revenue`)"), ""), SkipCustom},
		{"text box", dash(ordersDS, `{"widget": {"name": "note", "multilineTextboxSpec": {"lines": ["Hello"]}}}`, ""), SkipNoNumber},
		{"image", dash(ordersDS, `{"widget": {"name": "logo", "spec": {"version": 1, "widgetType": "image"}}}`, ""), SkipNoNumber},
		{"unknown column", dash(ordersDS, counter("Discount", "o", "SUM(`discount`)"), ""), SkipUnknown},
		{"unknown dataset", dash(ordersDS, counter("Total", "nope", "SUM(`amount`)"), ""), SkipUnknown},
		{"query fails", dash(`{"name": "m", "query": "SELECT * FROM missing_table"}`, counter("Total", "m", "SUM(`amount`)"), ""), SkipFails},
		{"own schema", dash(`{"name": "c", "query": "SELECT * FROM orders", "catalog": "main", "schema": "sales"}`, counter("Total", "c", "SUM(`amount`)"), ""), SkipCatalogOf},
		{"no sql", dash(`{"name": "e", "queryLines": []}`, counter("Total", "e", "SUM(`amount`)"), ""), SkipCustom},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := plan1(t, c.serialized)
			if len(p.Questions) != 0 || len(p.Skips) != 1 || p.Skips[0].Reason != c.reason {
				t.Fatalf("questions %+v skips %+v, want %s", p.Questions, p.Skips, c.reason)
			}
		})
	}
	// Anything else stops the read: a question with a guessed answer is worse than none.
	if _, err := PlanDashboard("D", dash(`{"name": "n", "query": "SELECT * FROM network_down"}`, counter("Total", "n", "SUM(`amount`)"), ""), DashboardRef{}, testCols(nil)); err == nil {
		t.Fatal("a probe that can't reach the workspace should stop the read")
	}
	if _, err := PlanDashboard("D", "{not json", DashboardRef{}, testCols(nil)); err == nil {
		t.Fatal("a definition that isn't JSON should be an error")
	}
	if _, err := PlanDashboard("D", "", DashboardRef{}, testCols(nil)); err == nil {
		t.Fatal("an empty definition should be an error")
	}
}

func TestDashboardAggregates(t *testing.T) {
	for expr, want := range map[string]string{
		"SUM(`amount`)":                   "SELECT SUM(`amount`) AS v",
		"sum(`amount`)":                   "SELECT SUM(`amount`) AS v",
		"AVG(`amount`)":                   "SELECT AVG(`amount`) AS v",
		"MIN(`amount`)":                   "SELECT MIN(`amount`) AS v",
		"MAX(`amount`)":                   "SELECT MAX(`amount`) AS v",
		"COUNT(`*`)":                      "SELECT COUNT(*) AS v",
		"COUNT(*)":                        "SELECT COUNT(*) AS v",
		"COUNT(`customer_id`)":            "SELECT COUNT(`customer_id`) AS v",
		"COUNT(DISTINCT `customer_id`)":   "SELECT COUNT(DISTINCT `customer_id`) AS v",
		"count( distinct `Customer_ID` )": "SELECT COUNT(DISTINCT `customer_id`) AS v",
	} {
		p := plan1(t, dash(ordersDS, counter("N", "o", expr), ""))
		if len(p.Questions) != 1 || !strings.HasPrefix(p.Questions[0].SQL, want+"\n") {
			t.Errorf("%s: %+v %+v", expr, p.Questions, p.Skips)
		}
	}
	for _, expr := range []string{"SUM(DISTINCT `*`)", "SUM(`amount`) * 2", "PERCENTILE(`amount`, 0.5)", "`amount`", "SUM(amount)"} {
		if p := plan1(t, dash(ordersDS, counter("N", "o", expr), "")); len(p.Questions) != 0 || p.Skips[0].Reason != SkipCustom {
			t.Errorf("%s should be skipped as a calculation: %+v %+v", expr, p.Questions, p.Skips)
		}
	}
}

func TestDashboardNames(t *testing.T) {
	// No title and no display name: the question names the aggregation.
	w := `{"widget": {"name": "w1", "queries": [{"name": "q", "query": {"datasetName": "o", "fields": [{"name": "f", "expression": "AVG(` + "`amount`" + `)"}]}}],
		"spec": {"version": 2, "widgetType": "counter", "encodings": {"value": {"fieldName": "f"}}, "frame": {"title": ""}}}}`
	p := plan1(t, dash(ordersDS, w, ""))
	if len(p.Questions) != 1 || p.Questions[0].Question != "What was the average amount?" || p.Questions[0].Widget != "w1" {
		t.Fatalf("%+v", p.Questions)
	}
	for expr, want := range map[string]string{
		"COUNT(`*`)":                    "How many orders were there?",
		"COUNT(DISTINCT `customer_id`)": "How many different customer id values were there?",
		"SUM(`amount`)":                 "What was the total amount?",
		"MAX(`amount`)":                 "What was the highest amount?",
	} {
		w := strings.Replace(counter("", "o", expr), `"title": ""`, `"title": ""`, 1)
		p := plan1(t, dash(ordersDS, w, ""))
		if len(p.Questions) != 1 || p.Questions[0].Question != want {
			t.Errorf("%s: %+v, want %q", expr, p.Questions, want)
		}
	}
}

func filterWidget(kind, field, def string) string {
	sel := ""
	if def != "" {
		sel = `, "selection": {"defaultSelection": ` + def + `}`
	}
	return `{"widget": {"name": "f_` + field + `", "queries": [{"name": "fq", "query": {"datasetName": "o", "fields": [{"name": "` + field + `", "expression": "` + "`" + field + "`" + `"}]}}],
		"spec": {"version": 2, "widgetType": "` + kind + `", "encodings": {"fields": [{"fieldName": "` + field + `", "displayName": "` + field + `", "queryName": "fq"}]}` + sel + `}}}`
}

func values(dataType string, vs ...string) string {
	var items []string
	for _, v := range vs {
		items = append(items, `{"value": `+jsonText(v)+`}`)
	}
	return `{"values": {"dataType": "` + dataType + `", "values": [` + strings.Join(items, ", ") + `]}}`
}

func TestDashboardFilters(t *testing.T) {
	total := counter("Total amount", "o", "SUM(`amount`)")
	for _, c := range []struct {
		name, widgets, globals, where, question, reason string
	}{
		{"single", total + "," + filterWidget("filter-single-select", "region", values("STRING", "West")), "",
			"WHERE `region` = 'West'", "What was the total amount in West?", ""},
		{"multi", total + "," + filterWidget("filter-multi-select", "region", values("STRING", "West", "East")), "",
			"WHERE `region` IN ('West', 'East')", "What was the total amount in West or East?", ""},
		{"quote in value", total + "," + filterWidget("filter-single-select", "category", values("STRING", "Kids' bikes")), "",
			"WHERE `category` = concat('Kids', char(39), ' bikes')", "What was the total amount for Kids' bikes?", ""},
		{"no saved value", total + "," + filterWidget("filter-single-select", "region", ""), "",
			"", "What was the total amount?", ""},
		{"global and page", total + "," + filterWidget("filter-single-select", "region", values("STRING", "West")),
			filterWidget("filter-single-select", "year", values("INTEGER", "2025")),
			"WHERE `year` = 2025\n  AND `region` = 'West'", "What was the total amount in West in 2025?", ""},
		{"date", total + "," + filterWidget("filter-single-select", "order_date", values("DATE", "2025-03-01T00:00:00.000")), "",
			"WHERE `order_date` = DATE '2025-03-01'", "What was the total amount in 2025-03-01?", ""},
		{"fixed range", total + "," + filterWidget("filter-date-range-picker", "order_date",
			`{"range": {"dataType": "DATE", "min": {"value": "2025-01-01"}, "max": {"value": "2025-12-31"}}}`), "", "", "", SkipCustom},
		{"unknown filter column", total + "," + filterWidget("filter-single-select", "channel", values("STRING", "Online")), "", "", "", SkipUnknown},
		{"bad number", total + "," + filterWidget("filter-single-select", "year", values("INTEGER", "1; DROP")), "", "", "", SkipCustom},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := plan1(t, dash(ordersDS, c.widgets, c.globals))
			if c.reason != "" {
				if len(p.Questions) != 0 || len(p.Skips) != 1 || p.Skips[0].Reason != c.reason {
					t.Fatalf("questions %+v skips %+v, want %s", p.Questions, p.Skips, c.reason)
				}
				return
			}
			if len(p.Questions) != 1 || p.Widgets != 1 {
				t.Fatalf("%+v %+v", p.Questions, p.Skips)
			}
			q := p.Questions[0]
			if !strings.HasSuffix(q.SQL, ") AS d"+map[bool]string{true: "\n" + c.where, false: ""}[c.where != ""]) {
				t.Errorf("SQL:\n%s\nwant it to end with %s", q.SQL, c.where)
			}
			if q.Question != c.question {
				t.Errorf("question %q, want %q", q.Question, c.question)
			}
		})
	}
	// A filter on another dataset doesn't touch this one.
	other := strings.Replace(filterWidget("filter-single-select", "region", values("STRING", "West")), `"datasetName": "o"`, `"datasetName": "x"`, 1)
	p := plan1(t, dash(ordersDS+`, {"name": "x", "query": "SELECT * FROM main.sales.orders"}`, total+","+other, ""))
	if len(p.Questions) != 1 || strings.Contains(p.Questions[0].SQL, "West") {
		t.Fatalf("%+v", p.Questions)
	}
}

func TestDashboardWidgetFilters(t *testing.T) {
	with := func(filters string) string {
		return strings.Replace(counter("Total amount", "o", "SUM(`amount`)"), `"disaggregated": false`, `"disaggregated": false, "filters": `+filters, 1)
	}
	p := plan1(t, dash(ordersDS, with(`[{"expression": "`+"`region`"+` = 'West'"}, {"expression": "`+"`year`"+` IN (2024, 2025)"}]`), ""))
	if len(p.Questions) != 1 || !strings.HasSuffix(p.Questions[0].SQL, "WHERE `region` = 'West'\n  AND `year` IN (2024, 2025)") ||
		p.Questions[0].Question != "What was the total amount in West in 2024 or 2025?" {
		t.Fatalf("%+v %+v", p.Questions, p.Skips)
	}
	for _, f := range []string{`[{"expression": "` + "`amount`" + ` > 100"}]`, `{"odd": true}`, `[{"expression": "` + "`channel`" + ` = 'x'"}]`} {
		if p := plan1(t, dash(ordersDS, with(f), "")); len(p.Questions) != 0 {
			t.Errorf("%s should be skipped: %+v", f, p.Questions)
		}
	}
}

func TestDashboardParameters(t *testing.T) {
	ds := func(sql, params string) string {
		return `{"name": "p", "displayName": "P", "query": ` + jsonText(sql) + `, "parameters": [` + params + `]}`
	}
	prm := func(kw, dataType, complex, def string) string {
		s := `{"keyword": "` + kw + `", "displayName": "` + kw + `", "dataType": "` + dataType + `"`
		if complex != "" {
			s += `, "complexType": "` + complex + `"`
		}
		if def != "" {
			s += `, "defaultSelection": ` + def
		}
		return s + "}"
	}
	for _, c := range []struct{ sql, params, want, question string }{
		{"SELECT * FROM main.sales.orders WHERE year = :year", prm("year", "INTEGER", "", values("INTEGER", "2025")),
			"WHERE year = 2025", "What was the total amount in 2025?"},
		{"SELECT * FROM main.sales.orders WHERE region = :region", prm("region", "STRING", "", values("STRING", `O'Hare\`)),
			"WHERE region = concat('O', char(39), 'Hare', char(92))", "What was the total amount in O'Hare\\?"},
		{"SELECT * FROM main.sales.orders WHERE order_date >= :start_date", prm("start_date", "DATE", "", values("DATE", "2025-01-01T00:00:00.000")),
			"WHERE order_date >= DATE '2025-01-01'", "What was the total amount in 2025-01-01?"},
		{"SELECT * FROM main.sales.orders WHERE array_contains(:regions, region)", prm("regions", "STRING", "MULTI", values("STRING", "West", "East")),
			"WHERE array_contains(ARRAY('West', 'East'), region)", "What was the total amount in West or East?"},
		// A cast, a parameter-looking word in a string and in a comment are left alone.
		{"SELECT * FROM main.sales.orders -- :year here\nWHERE year::int = :year AND note <> ':year'", prm("year", "INTEGER", "", values("INTEGER", "2024")),
			"-- :year here\nWHERE year::int = 2024 AND note <> ':year'", "What was the total amount in 2024?"},
	} {
		p := plan1(t, dash(ds(c.sql, c.params), counter("Total amount", "p", "SUM(`amount`)"), ""))
		if len(p.Questions) != 1 {
			t.Errorf("%s: %+v", c.sql, p.Skips)
			continue
		}
		if !strings.Contains(p.Questions[0].SQL, c.want+"\n) AS d") || p.Questions[0].Question != c.question {
			t.Errorf("%s:\n%s\n%q", c.sql, p.Questions[0].SQL, p.Questions[0].Question)
		}
	}
	// A filter widget bound to the parameter sets its value.
	bound := `{"widget": {"name": "fp", "queries": [{"name": "pq", "query": {"datasetName": "p", "parameters": [{"name": "yr", "keyword": "year"}]}}],
		"spec": {"version": 2, "widgetType": "filter-single-select", "encodings": {"fields": [{"parameterName": "yr", "queryName": "pq"}]},
		"selection": {"defaultSelection": ` + values("INTEGER", "2023") + `}}}}`
	p := plan1(t, dash(ds("SELECT * FROM main.sales.orders WHERE year = :year", prm("year", "INTEGER", "", values("INTEGER", "2025"))),
		counter("Total amount", "p", "SUM(`amount`)")+","+bound, ""))
	if len(p.Questions) != 1 || !strings.Contains(p.Questions[0].SQL, "WHERE year = 2023\n") || p.Questions[0].Question != "What was the total amount in 2023?" {
		t.Fatalf("%+v %+v", p.Questions, p.Skips)
	}
}

func chart(kind, x, y string, extra string) string {
	enc := `"x": {"fieldName": "x"}, "y": {"fieldName": "y", "displayName": "Total amount"}`
	if kind == "pie" {
		enc = `"color": {"fieldName": "x"}, "angle": {"fieldName": "y", "displayName": "Total amount"}`
	}
	if extra != "" {
		enc = extra
	}
	return `{"widget": {"name": "c", "queries": [{"name": "q", "query": {"datasetName": "o", "fields": [{"name": "x", "expression": ` + jsonText(x) +
		`}, {"name": "y", "expression": ` + jsonText(y) + `}], "disaggregated": false}}], "spec": {"version": 3, "widgetType": "` + kind +
		`", "encodings": {` + enc + `}, "frame": {"title": "Chart", "showTitle": true}}}}`
}

func TestDashboardCharts(t *testing.T) {
	for _, c := range []struct{ name, widget, question, name0, reason string }{
		{"bar", chart("bar", "`region`", "SUM(`amount`)", ""), "Which 3 regions had the highest total amount?", "CAST(`region` AS STRING)", ""},
		{"horizontal bar", chart("bar", "SUM(`amount`)", "`category`",
			`"x": {"fieldName": "x", "displayName": "Total amount"}, "y": {"fieldName": "y", "displayName": "Category"}`),
			"Which 3 categories had the highest total amount?", "CAST(`category` AS STRING)", ""},
		{"line by year", chart("line", "DATE_TRUNC('YEAR', `order_date`)", "SUM(`amount`)", ""), "Which 3 years had the highest total amount?",
			"DATE_FORMAT(DATE_TRUNC('YEAR', `order_date`), 'yyyy')", ""},
		{"area by day", chart("area", "`order_date`", "COUNT(`*`)", `"x": {"fieldName": "x"}, "y": {"fieldName": "y", "displayName": "Orders"}`),
			"Which 3 days had the highest orders?", "DATE_FORMAT(`order_date`, 'yyyy-MM-dd')", ""},
		{"pie", chart("pie", "`region`", "SUM(`amount`)", ""), "Which 3 regions had the highest total amount?", "CAST(`region` AS STRING)", ""},
		{"display name", chart("bar", "`region`", "SUM(`amount`)",
			`"x": {"fieldName": "x", "displayName": "Sales area"}, "y": {"fieldName": "y", "displayName": "Total amount"}`),
			"Which 3 sales areas had the highest total amount?", "CAST(`region` AS STRING)", ""},
		{"by week", chart("line", `DATE_TRUNC("WEEK", `+"`order_date`)", "SUM(`amount`)", ""), "", "", SkipCustom},
		{"by time", chart("line", "`ordered_at`", "SUM(`amount`)", ""), "", "", SkipCustom},
		{"binned", chart("bar", "BIN_FLOOR(`amount`, 10)", "COUNT(`*`)", ""), "", "", SkipCustom},
		{"unknown category", chart("bar", "`channel`", "SUM(`amount`)", ""), "", "", SkipUnknown},
		{"scatter", chart("scatter", "`amount`", "`customer_id`", ""), "", "", SkipNoNumber},
		{"no value field", chart("bar", "`region`", "SUM(`amount`)", `"x": {"fieldName": "x"}`), "", "", SkipNoNumber},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := plan1(t, dash(ordersDS, c.widget, ""))
			if c.reason != "" {
				if len(p.Questions) != 0 || len(p.Skips) != 1 || p.Skips[0].Reason != c.reason {
					t.Fatalf("questions %+v skips %+v, want %s", p.Questions, p.Skips, c.reason)
				}
				return
			}
			if len(p.Questions) != 1 {
				t.Fatalf("%+v", p.Skips)
			}
			q := p.Questions[0]
			if q.Question != c.question || !strings.HasPrefix(q.SQL, "SELECT "+c.name0+" AS name, ") || !q.List ||
				!strings.Contains(q.SQL, "WHERE "+c.name0+" IS NOT NULL") {
				t.Errorf("%q\n%s", q.Question, q.SQL)
			}
		})
	}
	// Several value fields on one chart: one question each.
	multi := `{"widget": {"name": "m", "queries": [{"name": "q", "query": {"datasetName": "o", "fields": [{"name": "x", "expression": "` + "`region`" + `"},
		{"name": "a", "expression": "SUM(` + "`amount`" + `)"}, {"name": "n", "expression": "COUNT(` + "`*`" + `)"}]}}],
		"spec": {"version": 3, "widgetType": "bar", "encodings": {"x": {"fieldName": "x"}, "y": {"fields": [{"fieldName": "a", "displayName": "Total amount"}, {"fieldName": "n", "displayName": "Orders"}]}}}}}`
	p := plan1(t, dash(ordersDS, multi, ""))
	if len(p.Questions) != 2 || p.Questions[1].Question != "Which 3 regions had the highest orders?" {
		t.Fatalf("%+v %+v", p.Questions, p.Skips)
	}
}

func table(disaggregated bool, cols string, fields string) string {
	return `{"widget": {"name": "t", "queries": [{"name": "q", "query": {"datasetName": "o", "fields": [` + fields + `], "disaggregated": ` +
		fmt.Sprint(disaggregated) + `}}], "spec": {"version": 2, "widgetType": "table", "encodings": {"columns": [` + cols + `]}, "frame": {"title": "Table"}}}}`
}

func TestDashboardTables(t *testing.T) {
	f := func(name, expr string) string {
		return `{"name": "` + name + `", "expression": ` + jsonText(expr) + `}`
	}
	c := func(name, display string) string {
		return `{"fieldName": "` + name + `", "displayName": "` + display + `"}`
	}
	p := plan1(t, dash(ordersDS, table(false, c("r", "Region")+","+c("s", "Total amount"), f("r", "`region`")+","+f("s", "SUM(`amount`)")), ""))
	if len(p.Questions) != 1 || p.Questions[0].Question != "Which 3 regions had the highest total amount?" {
		t.Fatalf("grouped: %+v %+v", p.Questions, p.Skips)
	}
	p = plan1(t, dash(ordersDS, table(false, c("s", "Total amount")+","+c("n", "Orders"), f("s", "SUM(`amount`)")+","+f("n", "COUNT(`*`)")), ""))
	if len(p.Questions) != 2 || p.Questions[0].Question != "What was the total amount?" || p.Questions[1].Question != "How many orders were there?" {
		t.Fatalf("totals: %+v %+v", p.Questions, p.Skips)
	}
	for name, w := range map[string]string{
		SkipNoNumber: table(true, c("a", "Amount"), f("a", "`amount`")),
		SkipCustom: table(false, c("r", "Region")+","+c("k", "Category")+","+c("s", "Total"),
			f("r", "`region`")+","+f("k", "`category`")+","+f("s", "SUM(`amount`)")),
	} {
		if p := plan1(t, dash(ordersDS, w, "")); len(p.Questions) != 0 || p.Skips[0].Reason != name {
			t.Errorf("%s: %+v %+v", name, p.Questions, p.Skips)
		}
	}
	if p := plan1(t, dash(ordersDS, table(false, c("r", "Region"), f("r", "`region`")), "")); len(p.Questions) != 0 || p.Skips[0].Reason != SkipNoNumber {
		t.Errorf("a table with no totals: %+v", p.Skips)
	}
}

func TestDashboardPick(t *testing.T) {
	s := fixture(t)
	p, err := PlanDashboard("Sales overview", s, DashboardRef{Pages: []string{"by YEAR"}}, testCols(nil))
	if err != nil || p.Widgets != 5 || len(p.Questions) != 2 {
		t.Fatalf("%v %+v", err, p)
	}
	p, err = PlanDashboard("Sales overview", s, DashboardRef{Widgets: []string{"Total amount", "c_year"}}, testCols(nil))
	if err != nil || p.Widgets != 2 || len(p.Questions) != 2 || len(p.Skips) != 0 {
		t.Fatalf("%v %+v", err, p)
	}
	_, err = PlanDashboard("Sales overview", s, DashboardRef{Pages: []string{"Nope"}}, testCols(nil))
	if err == nil || !strings.Contains(err.Error(), "Overview, By year") {
		t.Fatalf("%v", err)
	}
}

func TestDashboardID(t *testing.T) {
	for in, want := range map[string]string{
		"01ef0a1b2c3d4e5f60718293a4b5c6d7":     "01ef0a1b2c3d4e5f60718293a4b5c6d7",
		" 01EF0A1B2C3D4E5F60718293A4B5C6D7 ":   "01ef0a1b2c3d4e5f60718293a4b5c6d7",
		"01ef0a1b-2c3d-4e5f-6071-8293a4b5c6d7": "01ef0a1b2c3d4e5f60718293a4b5c6d7",
		"https://adb-1.7.azuredatabricks.net/dashboardsv3/01ef0a1b2c3d4e5f60718293a4b5c6d7/published?o=1": "01ef0a1b2c3d4e5f60718293a4b5c6d7",
		"https://x.cloud.databricks.com/sql/dashboardsv3/01ef0a1b2c3d4e5f60718293a4b5c6d7":                "01ef0a1b2c3d4e5f60718293a4b5c6d7",
	} {
		if got, err := DashboardID(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "sales", "01ef0a1b2c3d4e5f60718293a4b5c6d7/../x", "01ef0a1b2c3d4e5f60718293a4b5c6d"} {
		if _, err := DashboardID(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestClientDashboard(t *testing.T) {
	f := databrickstest.New(t)
	c := NewClient(f.URL, StaticToken(databrickstest.Token))
	c.HTTP = f.Client()
	ctx := context.Background()
	d, err := c.Dashboard(ctx, databrickstest.Dashboard)
	if err != nil || d.DisplayName != databrickstest.DashboardName || d.WarehouseID != databrickstest.Warehouse || d.Serialized == "" {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := c.Dashboard(ctx, "ffffffffffffffffffffffffffffffff"); !NotFound(err) {
		t.Fatalf("missing dashboard: %v", err)
	}
	f.DenyDashboard = true
	if _, err := c.Dashboard(ctx, databrickstest.Dashboard); !Denied(err) {
		t.Fatalf("denied: %v", err)
	}
	cols, err := c.Columns(ctx, databrickstest.Warehouse, ProbeSQL("SELECT region, amount FROM main.sales.orders"))
	if err != nil || len(cols) != 2 || cols[0] != (DashColumn{"region", "STRING"}) || cols[1].Type != "DECIMAL" {
		t.Fatalf("%+v %v", cols, err)
	}
	_, err = c.Columns(ctx, databrickstest.Warehouse, ProbeSQL("SELECT * FROM other.table"))
	var se *SQLError
	if !errors.As(err, &se) {
		t.Fatalf("a failing probe: %v", err)
	}
}
