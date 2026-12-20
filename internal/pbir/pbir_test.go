// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pbir

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/model"
)

var now = time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC)

// fixtureOptions knows the fake model: its Calendar hierarchy, its column
// types and its measures' units.
func fixtureOptions() Options {
	return Options{ReportName: "Sales Overview", Now: now,
		Level: func(table, h, level string) (string, bool) {
			if table == "Date" && h == "Calendar" && (level == "Year" || level == "Month") {
				return level, true
			}
			return "", false
		},
		CalcGroup: func(table string) bool { return table == "Time Intelligence" },
		Unit: func(table, m string) (model.Unit, bool) {
			switch m {
			case "Revenue":
				return model.UnitCurrency, true
			case "Orders":
				return model.UnitCount, true
			}
			return "", false
		},
		ColumnType: func(table, column string) string {
			switch table + "." + column {
			case "Date.Date":
				return "dateTime"
			case "Date.Year":
				return "int64"
			}
			return "string"
		},
	}
}

func mustParse(t *testing.T, files map[string]string) *Report {
	t.Helper()
	r, err := Parse(files)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestParseFixture(t *testing.T) {
	r := mustParse(t, fabrictest.ReportFiles())
	if r.Model.ID != fabrictest.Model || r.Model.Name != "Sales Model" || r.Model.Workspace != "Sales Analytics" {
		t.Fatalf("model %+v", r.Model)
	}
	var pages []string
	for _, p := range r.Pages {
		pages = append(pages, p.DisplayName)
	}
	if strings.Join(pages, ",") != "Overview,Trends,Country details" {
		t.Fatalf("pages %v", pages)
	}
	if len(r.Filters) != 1 || !r.CustomVisuals["Gantt1448688115699"] || !r.ReportMeasures["sales|revenue target"] {
		t.Fatalf("report filters %d, custom %v, measures %v", len(r.Filters), r.CustomVisuals, r.ReportMeasures)
	}
	ov := r.Pages[0]
	if len(ov.Visuals) != 9 || ov.Applies("slicer1", "card1") || !ov.Applies("slicer1", "card2") {
		t.Fatalf("overview: %d visuals", len(ov.Visuals))
	}
	for _, v := range ov.Visuals {
		if v.Name == "slicer1" && (v.Selection == nil || v.Title != "Category") {
			t.Fatalf("slicer %+v", v)
		}
		if v.Name == "card1" && v.Title != "Total revenue" {
			t.Fatalf("card title %q", v.Title)
		}
	}
}

func TestParseModelReferences(t *testing.T) {
	base := map[string]string{"definition/report.json": `{}`, "definition/pages/p/page.json": `{"name":"p","displayName":"P"}`}
	with := func(pbir string) map[string]string {
		m := map[string]string{"definition.pbir": pbir}
		for k, v := range base {
			m[k] = v
		}
		return m
	}
	r := mustParse(t, with(`{"version":"4.0","datasetReference":{"byPath":{"path":"../Sales.SemanticModel"}}}`))
	if r.Model.Name != "Sales" || r.Model.ID != "" {
		t.Fatalf("byPath %+v", r.Model)
	}
	r = mustParse(t, with(`{"version":"4.0","datasetReference":{"byConnection":{"connectionString":"semanticmodelid=abc"}}}`))
	if r.Model.ID != "abc" {
		t.Fatalf("short byConnection %+v", r.Model)
	}
	r = mustParse(t, with(`{"version":"1.0","datasetReference":{"byConnection":{"connectionString":"Data Source=powerbi://api.powerbi.com/v1.0/myorg/Finance;Initial Catalog=Budget;Integrated Security=ClaimsToken","pbiModelDatabaseName":"def","connectionType":"pbiServiceXmlaStyleLive"}}}`))
	if r.Model.ID != "def" || r.Model.Name != "Budget" || r.Model.Workspace != "Finance" {
		t.Fatalf("version 1 byConnection %+v", r.Model)
	}
	if _, err := Parse(with(`{"version":"4.0","datasetReference":{}}`)); err == nil || !strings.Contains(err.Error(), "doesn't name a semantic model") {
		t.Fatalf("no reference: %v", err)
	}
}

func TestParseLegacyRefused(t *testing.T) {
	_, err := Parse(map[string]string{"definition.pbir": `{"version":"1.0","datasetReference":{"byPath":{"path":"../S.Dataset"}}}`, "report.json": `{"sections":[]}`})
	if !errors.Is(err, ErrLegacy) || !strings.Contains(err.Error(), "PBIR-Legacy") {
		t.Fatalf("legacy: %v", err)
	}
}

func byTitle(plans []*Plan) map[string]*Plan {
	out := map[string]*Plan{}
	for _, p := range plans {
		out[p.Title] = p
	}
	return out
}

func TestPlanFixture(t *testing.T) {
	plans, skips := Build(mustParse(t, fabrictest.ReportFiles()), fixtureOptions())
	why := map[string]string{}
	for _, s := range skips {
		why[s.Visual] = s.Reason
	}
	for visual, want := range map[string]string{
		"Running revenue":    "visual calculation",
		"Delivery plan":      "custom visual",
		"Revenue share":      "pie charts into questions yet",
		"Orders by category": "top or bottom items",
		"Country revenue":    "drillthrough page",
		"Revenue target":     "defined in the report itself",
	} {
		if !strings.Contains(why[visual], want) {
			t.Errorf("%s: skipped for %q, want %q", visual, why[visual], want)
		}
	}
	if len(skips) != 6 {
		t.Errorf("%d skipped: %v", len(skips), skips)
	}
	p := byTitle(plans)

	card := p["Total revenue"]
	if card == nil {
		t.Fatalf("no plan for the card: %v", plans)
	}
	qs, why1 := card.Questions(nil)
	if why1 != "" || len(qs) != 1 {
		t.Fatalf("card: %v %s", qs, why1)
	}
	if qs[0].Phrasings[0] != "What was revenue in FY2026 where Country isn't Germany?" {
		t.Errorf("card question %q", qs[0].Phrasings[0])
	}
	for _, want := range []string{`TREATAS({"FY2026"}, 'Date'[Fiscal Year])`, `FILTER(ALL('Customer'[Country]), NOT ('Customer'[Country] IN {"Germany"}))`, "[Revenue]"} {
		if !strings.Contains(qs[0].DAX, want) {
			t.Errorf("card DAX lacks %s:\n%s", want, qs[0].DAX)
		}
	}
	if strings.Contains(qs[0].DAX, "Bikes") {
		t.Errorf("the slicer reached a card its interaction says it doesn't:\n%s", qs[0].DAX)
	}
	if qs[0].Unit != model.UnitCurrency || qs[0].Evidence != "Report Sales Overview, page Overview, visual Total revenue (card)" {
		t.Errorf("unit %s, evidence %q", qs[0].Unit, qs[0].Evidence)
	}
	if !strings.Contains(qs[0].Notes, "report filter: in FY2026") || !strings.Contains(qs[0].Notes, "page filter: Country isn't Germany") {
		t.Errorf("notes %q", qs[0].Notes)
	}

	newCard := p["an untitled card of Orders"]
	if newCard == nil {
		t.Fatalf("no plan for the new card: %v", plans)
	}
	qs, _ = newCard.Questions(nil)
	if qs[0].Phrasings[0] != "How many orders were there for Bikes in FY2026 where Country isn't Germany?" || !strings.Contains(qs[0].DAX, `TREATAS({"Bikes"}, 'Product'[Category])`) {
		t.Errorf("slicer at its saved state: %q\n%s", qs[0].Phrasings[0], qs[0].DAX)
	}
	if !strings.Contains(qs[0].Notes, "slicer Category: for Bikes") {
		t.Errorf("notes %q", qs[0].Notes)
	}

	chart := p["Revenue by country"]
	mq := chart.MembersQuery()
	for _, want := range []string{"SUMMARIZECOLUMNS('Customer'[Country], \"@v\", [Revenue], \"@f0\", [Revenue])", "NOT ISBLANK([@v]) && [@f0] > 100", "TOPN(3,", "ORDER BY [@v] DESC, 'Customer'[Country] ASC"} {
		if !strings.Contains(mq, want) {
			t.Errorf("members query lacks %s:\n%s", want, mq)
		}
	}
	us := "United States"
	v := 1000.0
	qs, why1 = chart.Questions([][]model.Value{{{Text: us}, {Num: &v}}, {{}, {Num: &v}}})
	if why1 != "" || len(qs) != 1 {
		t.Fatalf("chart: %v %s", qs, why1)
	}
	if qs[0].Phrasings[0] != "What was revenue in the United States for Bikes in FY2026 where Country isn't Germany?" ||
		!strings.Contains(qs[0].DAX, `TREATAS({"United States"}, 'Customer'[Country])`) {
		t.Errorf("chart question %q\n%s", qs[0].Phrasings[0], qs[0].DAX)
	}
	if _, why1 := chart.Questions(nil); !strings.Contains(why1, "nothing to ask") {
		t.Errorf("no rows: %q", why1)
	}

	line := p["Revenue by month"]
	if !strings.Contains(strings.Join(line.Args, "\n"), "FILTER(ALL('Date'[Date]), ('Date'[Date] >= DATE(2026, 9, 21) && 'Date'[Date] < DATE(2026, 12, 21)))") {
		t.Errorf("relative date filter: %v", line.Args)
	}
	m := "2025-03"
	qs, _ = line.Questions([][]model.Value{{{Text: m}, {Num: &v}}})
	if qs[0].Phrasings[0] != "What was revenue in March 2025 in FY2026 from 21 September 2026 to 20 December 2026?" {
		t.Errorf("line question %q", qs[0].Phrasings[0])
	}

	kpi := p["Revenue this month"]
	if !kpi.Trend || !strings.Contains(kpi.MembersQuery(), "TOPN(1,") || !strings.Contains(kpi.MembersQuery(), "'Date'[Month], DESC") {
		t.Fatalf("kpi: %+v\n%s", kpi, kpi.MembersQuery())
	}
	if _, why1 := kpi.Questions([][]model.Value{{{Text: m}, {Num: &v}}}); !strings.Contains(why1, "trend axis holds text") {
		t.Errorf("kpi on text: %q", why1)
	}
	qs, _ = p["Revenue today"].Questions([][]model.Value{{{Text: "2026-12-18T00:00:00"}, {Num: &v}}})
	if len(qs) != 1 || !strings.Contains(qs[0].Phrasings[0], "on 18 December 2026") || !strings.Contains(qs[0].DAX, "TREATAS({DATE(2026, 12, 18)}, 'Date'[Date])") {
		t.Errorf("kpi on dates: %+v", qs)
	}

	bar := p["an untitled bar chart of Orders by Year"]
	if bar == nil || bar.Groups[0].Ref() != "Date[Year]" {
		t.Fatalf("hierarchy level: %+v", bar)
	}
	y := 2026.0
	qs, _ = bar.Questions([][]model.Value{{{Num: &y}, {Num: &v}}})
	if !strings.Contains(qs[0].DAX, "TREATAS({2026}, 'Date'[Year])") || !strings.Contains(qs[0].Phrasings[0], "in 2026") {
		t.Errorf("bar: %q\n%s", qs[0].Phrasings[0], qs[0].DAX)
	}
	if !strings.Contains(qs[0].Evidence, "visual an untitled bar chart of Orders by Year") {
		t.Errorf("untitled evidence %q", qs[0].Evidence)
	}

	// Without the model's definition, the hierarchy level can't be matched.
	opt := fixtureOptions()
	opt.Level = nil
	_, skips = Build(mustParse(t, fabrictest.ReportFiles()), opt)
	found := false
	for _, s := range skips {
		if strings.Contains(s.Reason, "hierarchy level Year of Calendar") {
			found = true
		}
	}
	if !found {
		t.Errorf("no hierarchy skip: %v", skips)
	}
}

// one is a report with a single page holding the given visuals, with page
// filters.
func one(pageFilters string, visuals ...string) map[string]string {
	f := map[string]string{
		"definition.pbir":              `{"version":"4.0","datasetReference":{"byConnection":{"connectionString":"semanticmodelid=m1"}}}`,
		"definition/report.json":       `{}`,
		"definition/pages/p/page.json": `{"name":"p","displayName":"Page","filterConfig":{"filters":[` + pageFilters + `]}}`,
	}
	for i, v := range visuals {
		f[fmt.Sprintf("definition/pages/p/visuals/v%d/visual.json", i)] = v
	}
	return f
}

const cardJSON = `{"name":"c","visual":{"visualType":"card","query":{"queryState":{"Values":{"projections":[{"field":{"Measure":{"Expression":{"SourceRef":{"Entity":"Sales"}},"Property":"Revenue"}},"queryRef":"r"}]}}}}}`

func filterJSON(typ, where string) string {
	return `{"name":"f","type":"` + typ + `","filter":{"Version":2,"From":[{"Name":"s","Entity":"Sales","Type":0},{"Name":"g","Entity":"Geo","Type":0}],"Where":[{"Condition":` + where + `}]}}`
}

const (
	amount = `{"Column":{"Expression":{"SourceRef":{"Source":"s"}},"Property":"Amount"}}`
	city   = `{"Column":{"Expression":{"SourceRef":{"Source":"g"}},"Property":"City"}}`
	rev    = `{"Measure":{"Expression":{"SourceRef":{"Source":"s"}},"Property":"Revenue"}}`
)

func lit(v string) string { return `{"Literal":{"Value":"` + v + `"}}` }

func cmp(kind int, left, right string) string {
	return fmt.Sprintf(`{"Comparison":{"ComparisonKind":%d,"Left":%s,"Right":%s}}`, kind, left, right)
}

func TestFilterKinds(t *testing.T) {
	for _, c := range []struct {
		name, filter, dax, words, skip string
	}{
		{"categorical", filterJSON("Categorical", `{"In":{"Expressions":[`+city+`],"Values":[[`+lit("'Lagos'")+`],[`+lit("'Abuja'")+`]]}}`),
			`TREATAS({"Lagos", "Abuja"}, 'Geo'[City])`, "What was revenue in Lagos or Abuja?", ""},
		{"not in", filterJSON("Categorical", `{"Not":{"Expression":{"In":{"Expressions":[`+city+`],"Values":[[`+lit("'Lagos'")+`]]}}}}`),
			`FILTER(ALL('Geo'[City]), NOT ('Geo'[City] IN {"Lagos"}))`, "What was revenue where City isn't Lagos?", ""},
		{"blank", filterJSON("Categorical", `{"In":{"Expressions":[`+city+`],"Values":[[`+lit("null")+`]]}}`),
			`TREATAS({BLANK()}, 'Geo'[City])`, "What was revenue where City is blank?", ""},
		{"advanced and", filterJSON("Advanced", `{"And":{"Left":`+cmp(2, amount, lit("10L"))+`,"Right":`+cmp(3, amount, lit("20.5D"))+`}}`),
			`FILTER(ALL('Sales'[Amount]), ('Sales'[Amount] >= 10 && 'Sales'[Amount] < 20.5))`, "What was revenue where Amount is at least 10 and Amount is less than 20.5?", ""},
		{"contains", filterJSON("Advanced", `{"Contains":{"Left":`+city+`,"Right":`+lit("'ago'")+`}}`),
			`FILTER(ALL('Geo'[City]), CONTAINSSTRING('Geo'[City], "ago"))`, `What was revenue where City contains "ago"?`, ""},
		{"starts with", filterJSON("Advanced", `{"StartsWith":{"Left":`+city+`,"Right":`+lit("'La'")+`}}`),
			`FILTER(ALL('Geo'[City]), LEFT('Geo'[City], 2) = "La")`, `What was revenue where City starts with "La"?`, ""},
		{"range", filterJSON("Range", `{"Between":{"Expression":`+amount+`,"LowerBound":`+lit("5L")+`,"UpperBound":`+lit("9L")+`}}`),
			`FILTER(ALL('Sales'[Amount]), ('Sales'[Amount] >= 5 && 'Sales'[Amount] <= 9))`, "What was revenue where Amount is from 5 to 9?", ""},
		{"date", filterJSON("Advanced", cmp(4, `{"Column":{"Expression":{"SourceRef":{"Source":"s"}},"Property":"OrderDate"}}`, lit("datetime'2025-06-30T00:00:00'"))),
			`'Sales'[OrderDate] <= DATE(2025, 6, 30)`, "What was revenue where OrderDate is on or before 30 June 2025?", ""},
		{"tuple", filterJSON("Tuple", `{"In":{"Expressions":[`+city+`,`+amount+`],"Values":[[`+lit("'Lagos'")+`,`+lit("1L")+`]]}}`),
			`TREATAS({("Lagos", 1)}, 'Geo'[City], 'Sales'[Amount])`, "What was revenue where City is Lagos and Amount is 1?", ""},
		{"two columns", filterJSON("Advanced", `{"Or":{"Left":`+cmp(0, city, lit("'Lagos'"))+`,"Right":`+cmp(1, amount, lit("1L"))+`}}`), "", "", "more than one column"},
		{"top n", `{"name":"t","type":"TopN","filter":{"Version":2,"From":[],"Where":[]}}`, "", "", "top or bottom items"},
		{"relative time", `{"name":"t","type":"RelativeTime","filter":{"Version":2,"From":[],"Where":[]}}`, "", "", "hours or minutes"},
		{"weeks", filterJSON("RelativeDate", `{"Between":{"Expression":`+amount+`,"LowerBound":{"DateSpan":{"Expression":{"Now":{}},"TimeUnit":1}},"UpperBound":{"DateSpan":{"Expression":{"Now":{}},"TimeUnit":0}}}}`), "", "", "weeks"},
		{"arithmetic", filterJSON("Advanced", cmp(1, `{"Arithmetic":{"Left":`+amount+`,"Right":`+lit("2L")+`,"Operator":2}}`, lit("1L"))), "", "", "Arithmetic"},
		{"measure on a card", filterJSON("Advanced", cmp(1, rev, lit("1L"))), "", "", "this visual has no rows"},
		{"too many values", filterJSON("Categorical", `{"In":{"Expressions":[`+city+`],"Values":[`+strings.Repeat("["+lit("'x'")+"],", 8)+"["+lit("'y'")+`]]}}`), "", "", "more values than a question can list"},
		{"unknown type", `{"name":"t","type":"Fancy","filter":{"Version":2,"From":[],"Where":[]}}`, "", "", "type Fancy"},
		{"nothing selected", `{"name":"t","type":"Categorical","field":` + city + `}`, "[Revenue]", "What was revenue overall?", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			plans, skips := Build(mustParse(t, one(c.filter, cardJSON)), Options{Now: now})
			if c.skip != "" {
				if len(skips) != 1 || !strings.Contains(skips[0].Reason, c.skip) {
					t.Fatalf("skips %v, want %q", skips, c.skip)
				}
				return
			}
			if len(plans) != 1 {
				t.Fatalf("plans %d, skips %v", len(plans), skips)
			}
			qs, _ := plans[0].Questions(nil)
			if !strings.Contains(qs[0].DAX, c.dax) {
				t.Errorf("DAX lacks %s:\n%s", c.dax, qs[0].DAX)
			}
			if qs[0].Phrasings[0] != c.words {
				t.Errorf("question %q, want %q", qs[0].Phrasings[0], c.words)
			}
		})
	}
}

func TestRelativeDates(t *testing.T) {
	d := `{"Column":{"Expression":{"SourceRef":{"Source":"s"}},"Property":"OrderDate"}}`
	span := func(inner string, unit int) string {
		return fmt.Sprintf(`{"DateSpan":{"Expression":%s,"TimeUnit":%d}}`, inner, unit)
	}
	add := func(inner string, amount, unit int) string {
		return fmt.Sprintf(`{"DateAdd":{"Expression":%s,"Amount":%d,"TimeUnit":%d}}`, inner, amount, unit)
	}
	nowE := `{"Now":{}}`
	for _, c := range []struct{ name, cond, dax string }{
		{"this year", cmp(0, d, span(nowE, 3)), "('Sales'[OrderDate] >= DATE(2026, 1, 1) && 'Sales'[OrderDate] < DATE(2027, 1, 1))"},
		{"last month", `{"Between":{"Expression":` + d + `,"LowerBound":` + span(add(nowE, -1, 2), 2) + `,"UpperBound":` + span(add(nowE, -1, 2), 2) + `}}`,
			"('Sales'[OrderDate] >= DATE(2026, 11, 1) && 'Sales'[OrderDate] < DATE(2026, 12, 1))"},
		{"before today", cmp(3, d, span(nowE, 0)), "'Sales'[OrderDate] < DATE(2026, 12, 20)"},
		{"after today", cmp(1, d, span(nowE, 0)), "'Sales'[OrderDate] >= DATE(2026, 12, 21)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			plans, skips := Build(mustParse(t, one(filterJSON("RelativeDate", c.cond), cardJSON)), Options{Now: now})
			if len(plans) != 1 {
				t.Fatalf("skips %v", skips)
			}
			if !strings.Contains(plans[0].Args[0], c.dax) {
				t.Errorf("got %s, want %s", plans[0].Args[0], c.dax)
			}
		})
	}
}

func visualOf(typ, roles string) string {
	return `{"name":"x","visual":{"visualType":"` + typ + `","query":{"queryState":{` + roles + `}}}}`
}

const (
	revenueY  = `"Y":{"projections":[{"field":{"Measure":{"Expression":{"SourceRef":{"Entity":"Sales"}},"Property":"Revenue"}},"queryRef":"r"}]}`
	cityCat   = `"Category":{"projections":[{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Geo"}},"Property":"City"}},"queryRef":"c"}]}`
	sumAmount = `"Values":{"projections":[{"field":{"Aggregation":{"Expression":{"Column":{"Expression":{"SourceRef":{"Entity":"Sales"}},"Property":"Amount"}},"Function":0}},"queryRef":"a"}]}`
)

func TestVisualKinds(t *testing.T) {
	for _, c := range []struct{ name, visual, page, want, skip string }{
		{"bar", visualOf("clusteredBarChart", cityCat+","+revenueY), "", "SUMMARIZECOLUMNS('Geo'[City], \"@v\", [Revenue])", ""},
		{"stacked column", visualOf("columnChart", cityCat+","+revenueY), "", "TOPN(3,", ""},
		{"line", visualOf("lineChart", cityCat+","+revenueY), "", "'Geo'[City] ASC", ""},
		{"table", visualOf("tableEx", `"Values":{"projections":[{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Geo"}},"Property":"City"}},"queryRef":"c"},{"field":{"Aggregation":{"Expression":{"Column":{"Expression":{"SourceRef":{"Entity":"Sales"}},"Property":"Amount"}},"Function":0}},"queryRef":"a"}]}`), "", "SUM('Sales'[Amount])", ""},
		{"matrix", visualOf("pivotTable", `"Rows":{"projections":[{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Geo"}},"Property":"City"}},"queryRef":"c"}]},"Columns":{"projections":[{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Date"}},"Property":"Year"}},"queryRef":"y"}]},`+strings.Replace(revenueY, `"Y"`, `"Values"`, 1)), "", "SUMMARIZECOLUMNS('Geo'[City], 'Date'[Year], \"@v\"", ""},
		{"multi-row card", visualOf("multiRowCard", sumAmount), "", "SUM('Sales'[Amount])", ""},
		{"kpi without a trend", visualOf("kpi", strings.Replace(revenueY, `"Y"`, `"Indicator"`, 1)), "", "[Revenue]", ""},
		{"distinct count", visualOf("card", strings.Replace(sumAmount, `"Function":0`, `"Function":2`, 1)), "", "DISTINCTCOUNT('Sales'[Amount])", ""},
		{"r visual", visualOf("scriptVisual", sumAmount), "", "", "R or Python"},
		{"python visual", visualOf("pythonVisual", sumAmount), "", "", "R or Python"},
		{"100 percent", visualOf("hundredPercentStackedBarChart", cityCat+","+revenueY), "", "", "percent of its total"},
		{"unknown type", visualOf("sparkleChart", revenueY), "", "", "may be a custom visual"},
		{"custom by name", visualOf("PBI_CV_1234", revenueY), "", "", "custom visual"},
		{"field parameter", `{"name":"x","visual":{"visualType":"barChart","query":{"queryState":{"Category":{"projections":[],"fieldParameters":[{"parameterExpr":{},"index":0}]},` + revenueY + `}}}}`, "", "", "field parameter"},
		{"hidden", `{"name":"x","isHidden":true,"visual":{"visualType":"card","query":{"queryState":{` + sumAmount + `}}}}`, "", "", "hidden"},
		{"tooltip page", visualOf("card", sumAmount), `,"type":"Tooltip"`, "", "tooltip page"},
		{"no number", visualOf("tableEx", `"Values":{"projections":[{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Geo"}},"Property":"City"}},"queryRef":"c"}]}`), "", "", "no measure"},
		{"card on a column", visualOf("card", `"Values":{"projections":[{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Geo"}},"Property":"City"}},"queryRef":"c"},{"field":{"Measure":{"Expression":{"SourceRef":{"Entity":"Sales"}},"Property":"Revenue"}},"queryRef":"r"}]}`), "", "", "column's value"},
		{"auto date", visualOf("barChart", `"Category":{"projections":[{"field":{"Column":{"Expression":{"PropertyVariationSource":{"Expression":{"SourceRef":{"Entity":"Sales"}},"Name":"Variation","Property":"OrderDate"}},"Property":"Year"}},"queryRef":"y"}]},`+revenueY), "", "", "auto date/time"},
		{"std dev", visualOf("card", strings.Replace(sumAmount, `"Function":0`, `"Function":7`, 1)), "", "", "standard deviation"},
		{"calculation group", visualOf("barChart", `"Category":{"projections":[{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Time Intelligence"}},"Property":"Name"}},"queryRef":"t"}]},`+revenueY), "", "", "calculation group"},
		{"inactive drill level", visualOf("barChart", `"Category":{"projections":[{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Geo"}},"Property":"Country"}},"queryRef":"k","active":false},{"field":{"Column":{"Expression":{"SourceRef":{"Entity":"Geo"}},"Property":"City"}},"queryRef":"c","active":true}]},`+revenueY), "", "SUMMARIZECOLUMNS('Geo'[City], \"@v\"", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := one("", c.visual)
			if c.page != "" {
				files["definition/pages/p/page.json"] = `{"name":"p","displayName":"Page"` + c.page + `}`
			}
			opt := fixtureOptions()
			plans, skips := Build(mustParse(t, files), opt)
			if c.skip != "" {
				if len(skips) != 1 || !strings.Contains(skips[0].Reason, c.skip) {
					t.Fatalf("skips %v, plans %d, want %q", skips, len(plans), c.skip)
				}
				return
			}
			if len(plans) != 1 {
				t.Fatalf("skips %v", skips)
			}
			text := plans[0].MembersQuery()
			if text == "" {
				qs, _ := plans[0].Questions(nil)
				text = qs[0].DAX
			}
			if !strings.Contains(text, c.want) {
				t.Errorf("lacks %s:\n%s", c.want, text)
			}
		})
	}
}

func TestQuietVisualsAreNotCounted(t *testing.T) {
	plans, skips := Build(mustParse(t, one("", `{"name":"t","visual":{"visualType":"textbox"}}`, `{"name":"g","visualGroup":{"displayName":"Group"}}`,
		`{"name":"s","visual":{"visualType":"slicer","query":{"queryState":{}}}}`)), Options{Now: now})
	if len(plans)+len(skips) != 0 {
		t.Fatalf("plans %d skips %v", len(plans), skips)
	}
}

func TestLiterals(t *testing.T) {
	for in, want := range map[string]string{
		"'O''Brien'": `"O'Brien"`, `'say "hi"'`: `"say ""hi"""`, "2025L": "2025", "2.5D": "2.5", "1.25M": "1.25",
		"datetime'2025-01-31T00:00:00'": "DATE(2025, 1, 31)", "datetime'2025-01-31T13:05:09'": "DATE(2025, 1, 31) + TIME(13, 5, 9)",
		"true": "TRUE()", "false": "FALSE()", "null": "BLANK()", "plain": `"plain"`,
	} {
		l, err := parseLiteral(in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got := litDAX(l); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if _, err := parseLiteral("datetime'soon'"); err == nil {
		t.Error("a bad date was read")
	}
}

func TestMeasureNamesAndUnits(t *testing.T) {
	v := visualOf("card", `"Values":{"projections":[{"field":{"Measure":{"Expression":{"SourceRef":{"Entity":"Sales"}},"Property":"Return Rate %"}},"queryRef":"r","displayName":"Return rate"}]}`)
	plans, _ := Build(mustParse(t, one("", v)), Options{Now: now})
	qs, _ := plans[0].Questions(nil)
	if qs[0].Unit != model.UnitPercent || qs[0].Phrasings[0] != "What was the return rate overall?" {
		t.Errorf("%s %q", qs[0].Unit, qs[0].Phrasings[0])
	}
	plans, _ = Build(mustParse(t, one("", visualOf("card", sumAmount))), Options{Now: now})
	qs, _ = plans[0].Questions(nil)
	if qs[0].Phrasings[0] != "What was the sum of amount overall?" || qs[0].Unit != model.UnitNumber || len(qs[0].Phrasings) != 2 {
		t.Errorf("%q %s", qs[0].Phrasings, qs[0].Unit)
	}
}

// A month is said the way gen says months, and a year it already carries
// isn't said again.
func TestMonthWords(t *testing.T) {
	for in, want := range map[string]string{"2025-04": "April 2025", "2025-13": "2025-13", "Bikes": "Bikes", "2025": "2025"} {
		if got := monthText(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	for _, c := range []struct{ in, want []string }{
		{[]string{"in April 2025", "in 2025"}, []string{"in April 2025"}},
		{[]string{"on 18 December 2026", "in 2026"}, []string{"on 18 December 2026"}},
		{[]string{"in April 2025", "in 2024"}, []string{"in April 2025", "in 2024"}},
		{[]string{"for Bikes", "in 2025"}, []string{"for Bikes", "in 2025"}},
		{[]string{"from 1 December 2025 to 31 January 2026", "in 2026"}, []string{"from 1 December 2025 to 31 January 2026", "in 2026"}},
	} {
		if got := dropImpliedYears(c.in); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%v: got %v, want %v", c.in, got, c.want)
		}
	}
}
