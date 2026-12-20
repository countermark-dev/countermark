// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databrickstest

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// Dashboard is the fake AI/BI dashboard's ID.
const Dashboard = "01ef0a1b2c3d4e5f60718293a4b5c6d7"

// DashboardName is its display name.
const DashboardName = "Sales overview"

var reDashboard = regexp.MustCompile(`^/api/2.0/lakeview/dashboards/([^/]+)$`)

// dashboard answers GET /api/2.0/lakeview/dashboards/{id} with the shape
// of the Lakeview API reference: the draft, with its definition as JSON
// text in serialized_dashboard.
func (s *Server) dashboard(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		apiError(w, 405, "METHOD_NOT_ALLOWED", "Only GET is used.")
		return
	}
	if id != Dashboard {
		apiError(w, 404, "RESOURCE_DOES_NOT_EXIST", "Unable to find dashboard ["+id+"]")
		return
	}
	if s.DenyDashboard {
		apiError(w, 403, "PERMISSION_DENIED", "User does not have permission to view this dashboard.")
		return
	}
	def := s.DashboardJSON
	if def == nil {
		def = DashboardJSON()
	}
	b, _ := json.Marshal(def)
	writeJSON(w, 200, map[string]any{
		"dashboard_id": Dashboard, "display_name": DashboardName,
		"path":        "/Users/someone@example.com/" + DashboardName + ".lvdash.json",
		"parent_path": "/Users/someone@example.com", "warehouse_id": Warehouse,
		"create_time": "2026-10-01T09:00:00.000Z", "update_time": "2026-11-20T16:30:00.000Z",
		"etag": "80611980", "lifecycle_state": "ACTIVE", "serialized_dashboard": string(b),
	})
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.SplitAfter(s, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func field(name, expr string) map[string]any { return map[string]any{"name": name, "expression": expr} }

func query(dataset string, disaggregated bool, fields ...map[string]any) []any {
	fs := make([]any, len(fields))
	for i, f := range fields {
		fs[i] = f
	}
	return []any{map[string]any{"name": "main_query", "query": map[string]any{"datasetName": dataset, "fields": fs, "disaggregated": disaggregated}}}
}

func enc(field, display string) map[string]any {
	m := map[string]any{"fieldName": field}
	if display != "" {
		m["displayName"] = display
	}
	return m
}

func widget(name string, queries []any, spec map[string]any, x, y int) map[string]any {
	w := map[string]any{"name": name, "queries": queries, "spec": spec}
	return map[string]any{"widget": w, "position": map[string]any{"x": x, "y": y, "width": 2, "height": 3}}
}

func spec(kind, title string, version int, encodings map[string]any) map[string]any {
	return map[string]any{"version": version, "widgetType": kind, "encodings": encodings,
		"frame": map[string]any{"showTitle": title != "", "title": title}}
}

// DashboardJSON is the fake dashboard's definition, modelled on an
// exported .lvdash.json file: datasets with queryLines and parameters,
// pages with a layout of widgets, each with its queries and spec.
//
// Overview has a region filter saved at West, three counters, a bar chart,
// a line chart, a text box, a counter with a calculation and one with a
// field the dataset lacks. By year has a dataset parameter saved at 2025,
// a table, a counter whose parameter has no saved value, a counter whose
// dataset writes, and a scatter chart.
func DashboardJSON() map[string]any {
	region := "datasets/ds_orders_region"
	return map[string]any{
		"datasets": []any{
			map[string]any{"name": "ds_orders", "displayName": "Paid orders",
				"queryLines": lines("SELECT order_date, region, category, amount, customer_id\nFROM main.sales.orders\nWHERE status = 'paid'")},
			map[string]any{"name": "ds_year", "displayName": "Orders in a year",
				"queryLines": lines("SELECT region, amount\nFROM main.sales.orders\nWHERE YEAR(order_date) = :year"),
				"parameters": []any{map[string]any{"displayName": "year", "keyword": "year", "dataType": "INTEGER",
					"defaultSelection": map[string]any{"values": map[string]any{"dataType": "INTEGER", "values": []any{map[string]any{"value": "2025"}}}}}}},
			map[string]any{"name": "ds_open", "displayName": "Open orders by region",
				"queryLines": lines("SELECT amount\nFROM main.sales.orders\nWHERE status = 'open' AND region = :region"),
				"parameters": []any{map[string]any{"displayName": "region", "keyword": "region", "dataType": "STRING"}}},
			map[string]any{"name": "ds_cleanup", "displayName": "Cleanup",
				"queryLines": lines("SELECT amount FROM main.sales.orders;\nDELETE FROM main.sales.orders WHERE amount < 0")},
		},
		"pages": []any{
			map[string]any{"name": "a1b2c3d4", "displayName": "Overview", "pageType": "PAGE_TYPE_CANVAS", "layout": []any{
				map[string]any{"widget": map[string]any{"name": "f_region",
					"queries": []any{map[string]any{"name": region, "query": map[string]any{"datasetName": "ds_orders",
						"fields":        []any{field("region", "`region`"), field("region_associativity", "COUNT_IF(`associative_filter_predicate_group`)")},
						"disaggregated": false}}},
					"spec": map[string]any{"version": 2, "widgetType": "filter-single-select",
						"encodings": map[string]any{"fields": []any{map[string]any{"fieldName": "region", "displayName": "region", "queryName": region}}},
						"selection": map[string]any{"defaultSelection": map[string]any{"values": map[string]any{"dataType": "STRING", "values": []any{map[string]any{"value": "West"}}}}},
						"frame":     map[string]any{"showTitle": true, "title": "Region"}}},
					"position": map[string]any{"x": 0, "y": 0, "width": 6, "height": 1}},
				widget("c_amount", query("ds_orders", false, field("sum(amount)", "SUM(`amount`)")),
					spec("counter", "Total amount", 2, map[string]any{"value": map[string]any{"fieldName": "sum(amount)", "displayName": "Sum of amount",
						"format": map[string]any{"type": "number-currency", "currencyCode": "USD"}}}), 0, 1),
				widget("c_orders", query("ds_orders", false, field("count(*)", "COUNT(`*`)")),
					spec("counter", "Number of orders", 2, map[string]any{"value": enc("count(*)", "Count of Records")}), 2, 1),
				widget("c_customers", query("ds_orders", false, field("countdistinct(customer_id)", "COUNT(DISTINCT `customer_id`)")),
					spec("counter", "", 2, map[string]any{"value": enc("countdistinct(customer_id)", "Customers")}), 4, 1),
				widget("b_category", query("ds_orders", false, field("category", "`category`"), field("sum(amount)", "SUM(`amount`)")),
					spec("bar", "Amount by category", 3, map[string]any{"x": enc("category", "Category"), "y": enc("sum(amount)", "Total amount")}), 0, 4),
				widget("l_month", query("ds_orders", false, field("monthly(order_date)", "DATE_TRUNC(\"MONTH\", `order_date`)"), field("sum(amount)", "SUM(`amount`)")),
					spec("line", "Amount by month", 3, map[string]any{"x": enc("monthly(order_date)", "Month"), "y": enc("sum(amount)", "Total amount")}), 2, 4),
				map[string]any{"widget": map[string]any{"name": "t_note", "multilineTextboxSpec": map[string]any{"lines": []any{"## Paid orders only\n"}}},
					"position": map[string]any{"x": 4, "y": 4, "width": 2, "height": 3}},
				widget("c_average", query("ds_orders", false, field("avg_amount", "SUM(`amount`) / COUNT(`*`)")),
					spec("counter", "Average order", 2, map[string]any{"value": enc("avg_amount", "")}), 0, 7),
				widget("c_discount", query("ds_orders", false, field("sum(discount)", "SUM(`discount`)")),
					spec("counter", "Total discount", 2, map[string]any{"value": enc("sum(discount)", "")}), 2, 7),
			}},
			map[string]any{"name": "e5f6a7b8", "displayName": "By year", "pageType": "PAGE_TYPE_CANVAS", "layout": []any{
				widget("c_year", query("ds_year", false, field("sum(amount)", "SUM(`amount`)")),
					spec("counter", "Yearly amount", 2, map[string]any{"value": enc("sum(amount)", "Total amount")}), 0, 0),
				widget("t_region", query("ds_year", false, field("region", "`region`"), field("sum(amount)", "SUM(`amount`)")),
					spec("table", "Amount by region", 2, map[string]any{"columns": []any{enc("region", "Region"), enc("sum(amount)", "Total amount")}}), 2, 0),
				widget("c_open", query("ds_open", false, field("sum(amount)", "SUM(`amount`)")),
					spec("counter", "Open amount", 2, map[string]any{"value": enc("sum(amount)", "")}), 4, 0),
				widget("c_cleanup", query("ds_cleanup", false, field("sum(amount)", "SUM(`amount`)")),
					spec("counter", "Cleaned amount", 2, map[string]any{"value": enc("sum(amount)", "")}), 0, 3),
				widget("s_points", query("ds_year", true, field("region", "`region`"), field("amount", "`amount`")),
					spec("scatter", "Orders", 3, map[string]any{"x": enc("region", ""), "y": enc("amount", "")}), 2, 3),
			}},
		},
		"uiSettings": map[string]any{"theme": map[string]any{"widgetHeaderAlignment": "ALIGNMENT_UNSPECIFIED"}},
	}
}

// probe answers a column probe, SELECT * FROM (dataset) AS d LIMIT 0,
// with the columns the dataset's SELECT names and no rows.
func probe(id, q string) (map[string]any, bool) {
	if !strings.HasPrefix(q, "SELECT *\nFROM (") || !strings.HasSuffix(q, ") AS d\nLIMIT 0") {
		return nil, false
	}
	types := map[string]string{"order_date": "DATE", "region": "STRING", "category": "STRING", "amount": "DECIMAL",
		"customer_id": "LONG", "status": "STRING"}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(q, "SELECT *\nFROM ("), ") AS d\nLIMIT 0"))
	if !strings.Contains(inner, "main.sales.orders") {
		return failed(id, "[TABLE_OR_VIEW_NOT_FOUND] The table or view cannot be found. SQLSTATE: 42P01"), true
	}
	sel := strings.TrimPrefix(inner, "SELECT ")
	if i := strings.Index(sel, "FROM"); i > 0 {
		sel = sel[:i]
	}
	var cols []column
	for _, c := range strings.Split(sel, ",") {
		c = strings.TrimSpace(c)
		if t, ok := types[c]; ok {
			cols = append(cols, column{c, t})
		}
	}
	return succeeded(id, cols, nil), true
}

// topList answers a ranked dashboard question with three names.
func (s *Server) topList(id, q string) (map[string]any, bool) {
	if !strings.Contains(q, " AS name, ") || !strings.Contains(q, ") AS d") {
		return nil, false
	}
	names := []any{"West", "East", "North"}
	switch {
	case strings.Contains(q, "DATE_TRUNC('MONTH'"):
		names = []any{"2025-11", "2025-12", "2026-03"}
	case strings.Contains(q, "`category`"):
		names = []any{"Bikes", "Components", "Clothing"}
	}
	var rows [][]any
	for i, n := range names {
		rows = append(rows, []any{n, float64(300 - 100*i)})
	}
	return succeeded(id, []column{{"name", "STRING"}, {"v", "DECIMAL"}}, rows), true
}
