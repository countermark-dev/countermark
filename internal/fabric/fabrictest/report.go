// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabrictest

import (
	"fmt"
	"sort"
	"strings"
)

// Report is the fake Power BI report's ID.
const Report = "77777777-7777-7777-7777-777777777777"

// Field expressions, as visual.json writes them.
func col(entity, prop string) string {
	return fmt.Sprintf(`{"Column":{"Expression":{"SourceRef":{"Entity":%q}},"Property":%q}}`, entity, prop)
}

func measure(entity, prop string) string {
	return fmt.Sprintf(`{"Measure":{"Expression":{"SourceRef":{"Entity":%q}},"Property":%q}}`, entity, prop)
}

// Field expressions, as a filter writes them: through an alias in From.
func aliasCol(alias, prop string) string {
	return fmt.Sprintf(`{"Column":{"Expression":{"SourceRef":{"Source":%q}},"Property":%q}}`, alias, prop)
}

func projections(fields ...string) string {
	var out []string
	for _, f := range fields {
		out = append(out, fmt.Sprintf(`{"field":%s,"queryRef":"q%d"}`, f, len(out)))
	}
	return `{"projections":[` + strings.Join(out, ",") + `]}`
}

func title(t string) string {
	if t == "" {
		return ""
	}
	return fmt.Sprintf(`,"visualContainerObjects":{"title":[{"properties":{"text":{"expr":{"Literal":{"Value":"'%s'"}}}}}]}`, t)
}

// visual writes a visual.json. roles maps a field well to its projections.
func visual(name, typ, titleText string, roles map[string]string, extra string) string {
	var keys []string
	for k := range roles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var qs []string
	for _, k := range keys {
		qs = append(qs, fmt.Sprintf("%q:%s", k, roles[k]))
	}
	return fmt.Sprintf(`{
  "$schema": "https://developer.microsoft.com/json-schemas/fabric/item/report/definition/visualContainer/2.9.0/schema.json",
  "name": %q,
  "position": {"x": 10, "y": 10, "z": 1000, "height": 200, "width": 300, "tabOrder": 1000},
  "visual": {"visualType": %q, "query": {"queryState": {%s}}%s}%s
}`, name, typ, strings.Join(qs, ","), title(titleText), extra)
}

// ReportFiles is a PBIR report on the fake Sales Model, built from the
// documented format. It has one of each case Countermark handles:
//
//	Overview: a card a slicer doesn't reach, a new card the slicer filters,
//	  a slicer at a saved selection, a column chart with a filter on a
//	  measure, a table with a visual calculation, a custom visual, a pie
//	  chart, a text box, a card on a report-level measure.
//	Trends: a relative date page filter, a line chart, a matrix with a Top N
//	  filter, a KPI on a text axis, a KPI on a date axis, a bar chart on a
//	  hierarchy level.
//	Details: a drillthrough page.
//
// The report filter keeps fiscal 2026; the Overview page leaves out Germany.
func ReportFiles() map[string]string {
	fy := `{"name":"f-fy","field":` + col("Date", "Fiscal Year") + `,"type":"Categorical","filter":{"Version":2,"From":[{"Name":"d","Entity":"Date","Type":0}],"Where":[{"Condition":{"In":{"Expressions":[` + aliasCol("d", "Fiscal Year") + `],"Values":[[{"Literal":{"Value":"'FY2026'"}}]]}}}]},"howCreated":"User"}`
	notGermany := `{"name":"f-country","field":` + col("Customer", "Country") + `,"type":"Categorical","filter":{"Version":2,"From":[{"Name":"c","Entity":"Customer","Type":0}],"Where":[{"Condition":{"Not":{"Expression":{"In":{"Expressions":[` + aliasCol("c", "Country") + `],"Values":[[{"Literal":{"Value":"'Germany'"}}]]}}}}}]},"howCreated":"User"}`
	lastThreeMonths := `{"name":"f-rel","field":` + col("Date", "Date") + `,"type":"RelativeDate","filter":{"Version":2,"From":[{"Name":"d","Entity":"Date","Type":0}],"Where":[{"Condition":{"Between":{"Expression":` + aliasCol("d", "Date") + `,` +
		`"LowerBound":{"DateSpan":{"Expression":{"DateAdd":{"Expression":{"DateAdd":{"Expression":{"Now":{}},"Amount":1,"TimeUnit":0}},"Amount":-3,"TimeUnit":2}},"TimeUnit":0}},` +
		`"UpperBound":{"DateSpan":{"Expression":{"Now":{}},"TimeUnit":0}}}}}]},"howCreated":"User"}`
	overMeasure := `,"filterConfig":{"filters":[{"name":"f-big","field":` + measure("Sales", "Revenue") + `,"type":"Advanced","filter":{"Version":2,"From":[{"Name":"s","Entity":"Sales","Type":0}],"Where":[{"Condition":{"Comparison":{"ComparisonKind":1,"Left":{"Measure":{"Expression":{"SourceRef":{"Source":"s"}},"Property":"Revenue"}},"Right":{"Literal":{"Value":"100D"}}}}}]}}]}`
	topN := `,"filterConfig":{"filters":[{"name":"f-top","field":` + col("Product", "Category") + `,"type":"TopN","filter":{"Version":2,"From":[{"Name":"subquery","Expression":{"Subquery":{"Query":{"Version":2,"From":[{"Name":"p","Entity":"Product","Type":0}],"Select":[` + aliasCol("p", "Category") + `],"Top":2}}},"Type":2},{"Name":"p","Entity":"Product","Type":0}],"Where":[{"Condition":{"In":{"Expressions":[` + aliasCol("p", "Category") + `],"Table":{"SourceRef":{"Source":"subquery"}}}}}]}}]}`
	bikes := `,"objects":{"general":[{"properties":{"filter":{"filter":{"Version":2,"From":[{"Name":"p","Entity":"Product","Type":0}],"Where":[{"Condition":{"In":{"Expressions":[` + aliasCol("p", "Category") + `],"Values":[[{"Literal":{"Value":"'Bikes'"}}]]}}}]}}}}]}`
	visualCalc := `{"NativeVisualCalculation":{"Language":"dax","Expression":"RUNNINGSUM([Revenue])","Name":"Running revenue"}}`
	level := `{"HierarchyLevel":{"Expression":{"Hierarchy":{"Expression":{"SourceRef":{"Entity":"Date"}},"Hierarchy":"Calendar"}},"Level":"Year"}}`

	files := map[string]string{
		"definition.pbir": `{
  "$schema": "https://developer.microsoft.com/json-schemas/fabric/item/report/definitionProperties/2.0.0/schema.json",
  "version": "4.0",
  "datasetReference": {"byConnection": {"connectionString": "Data Source=\"powerbi://api.powerbi.com/v1.0/myorg/Sales%20Analytics\";initial catalog=Sales Model;access mode=readonly;integrated security=ClaimsToken;semanticmodelid=` + Model + `"}}
}`,
		"definition/version.json": `{"$schema":"https://developer.microsoft.com/json-schemas/fabric/item/report/definition/versionMetadata/1.0.0/schema.json","version":"2.0.0"}`,
		"definition/report.json": `{
  "$schema": "https://developer.microsoft.com/json-schemas/fabric/item/report/definition/report/3.1.0/schema.json",
  "themeCollection": {"baseTheme": {"name": "CY25SU12", "type": "SharedResources"}},
  "publicCustomVisuals": ["Gantt1448688115699"],
  "filterConfig": {"filters": [` + fy + `]}
}`,
		"definition/reportExtensions.json": `{"$schema":"https://developer.microsoft.com/json-schemas/fabric/item/report/definition/reportExtension/1.0.0/schema.json","name":"extension","entities":[{"name":"Sales","measures":[{"name":"Revenue Target","dataType":"Double","expression":"[Revenue] * 1.1"}]}]}`,
		"definition/pages/pages.json":      `{"$schema":"https://developer.microsoft.com/json-schemas/fabric/item/report/definition/pagesMetadata/1.0.0/schema.json","pageOrder":["overview","trends","details"],"activePageName":"overview"}`,
		"definition/pages/overview/page.json": `{
  "$schema": "https://developer.microsoft.com/json-schemas/fabric/item/report/definition/page/2.1.0/schema.json",
  "name": "overview", "displayName": "Overview", "displayOption": "FitToPage", "height": 720, "width": 1280,
  "filterConfig": {"filters": [` + notGermany + `]},
  "visualInteractions": [{"source": "slicer1", "target": "card1", "type": "NoFilter"}]
}`,
		"definition/pages/overview/visuals/card1/visual.json":   visual("card1", "card", "Total revenue", map[string]string{"Values": projections(measure("Sales", "Revenue"))}, ""),
		"definition/pages/overview/visuals/card2/visual.json":   visual("card2", "cardVisual", "", map[string]string{"Data": projections(measure("Sales", "Orders"))}, ""),
		"definition/pages/overview/visuals/slicer1/visual.json": strings.Replace(visual("slicer1", "slicer", "Category", map[string]string{"Values": projections(col("Product", "Category"))}, ""), `"query"`, strings.TrimPrefix(bikes, ",")+`,"query"`, 1),
		"definition/pages/overview/visuals/chart1/visual.json": visual("chart1", "clusteredColumnChart", "Revenue by country",
			map[string]string{"Category": projections(col("Customer", "Country")), "Y": projections(measure("Sales", "Revenue"))}, overMeasure),
		"definition/pages/overview/visuals/table1/visual.json": visual("table1", "tableEx", "Running revenue",
			map[string]string{"Values": projections(col("Product", "Category"), measure("Sales", "Revenue"), visualCalc)}, ""),
		"definition/pages/overview/visuals/custom1/visual.json": visual("custom1", "Gantt1448688115699", "Delivery plan", map[string]string{"Task": projections(col("Product", "Category"))}, ""),
		"definition/pages/overview/visuals/pie1/visual.json": visual("pie1", "pieChart", "Revenue share",
			map[string]string{"Category": projections(col("Product", "Category")), "Y": projections(measure("Sales", "Revenue"))}, ""),
		"definition/pages/overview/visuals/text1/visual.json": `{"name":"text1","position":{"x":0,"y":0,"z":0,"height":40,"width":300},"visual":{"visualType":"textbox"}}`,
		"definition/pages/overview/visuals/card4/visual.json": visual("card4", "card", "Revenue target", map[string]string{"Values": projections(measure("Sales", "Revenue Target"))}, ""),
		"definition/pages/trends/page.json": `{
  "$schema": "https://developer.microsoft.com/json-schemas/fabric/item/report/definition/page/2.1.0/schema.json",
  "name": "trends", "displayName": "Trends", "displayOption": "FitToPage", "height": 720, "width": 1280,
  "filterConfig": {"filters": [` + lastThreeMonths + `]}
}`,
		"definition/pages/trends/visuals/line1/visual.json": visual("line1", "lineChart", "Revenue by month",
			map[string]string{"Category": projections(col("Date", "Month")), "Y": projections(measure("Sales", "Revenue"))}, ""),
		"definition/pages/trends/visuals/matrix1/visual.json": visual("matrix1", "pivotTable", "Orders by category",
			map[string]string{"Rows": projections(col("Product", "Category")), "Columns": projections(col("Date", "Fiscal Quarter")), "Values": projections(measure("Sales", "Orders"))}, topN),
		"definition/pages/trends/visuals/kpi1/visual.json": visual("kpi1", "kpi", "Revenue this month",
			map[string]string{"Indicator": projections(measure("Sales", "Revenue")), "TrendLine": projections(col("Date", "Month"))}, ""),
		"definition/pages/trends/visuals/kpi2/visual.json": visual("kpi2", "kpi", "Revenue today",
			map[string]string{"Indicator": projections(measure("Sales", "Revenue")), "TrendLine": projections(col("Date", "Date"))}, ""),
		"definition/pages/trends/visuals/bar1/visual.json": visual("bar1", "clusteredBarChart", "",
			map[string]string{"Category": projections(level), "Y": projections(measure("Sales", "Orders"))}, ""),
		"definition/pages/details/page.json": `{
  "$schema": "https://developer.microsoft.com/json-schemas/fabric/item/report/definition/page/2.1.0/schema.json",
  "name": "details", "displayName": "Country details", "type": "Drillthrough", "height": 720, "width": 1280,
  "pageBinding": {"name": "b1", "type": "Drillthrough", "parameters": [{"name": "p1", "boundFilter": "f-dt"}]}
}`,
		"definition/pages/details/visuals/card3/visual.json": visual("card3", "card", "Country revenue", map[string]string{"Values": projections(measure("Sales", "Revenue"))}, ""),
	}
	return files
}

// ReportParts is the report's definition as getDefinition returns it.
func ReportParts(files map[string]string) []map[string]string {
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := []map[string]string{{"path": ".platform", "payload": b64(`{"metadata":{"type":"Report","displayName":"Sales Overview"}}`), "payloadType": "InlineBase64"}}
	for _, p := range paths {
		out = append(out, map[string]string{"path": p, "payload": b64(files[p]), "payloadType": "InlineBase64"})
	}
	return out
}
