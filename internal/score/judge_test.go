// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"math"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func num(v float64) model.Answer { return model.NumAnswer(v) }

func TestParseTolerance(t *testing.T) {
	cases := map[string]Tolerance{"": DefaultTolerance, "0.5%": {Rel: 0.005}, " 2 % ": {Rel: 0.02}, "10": {Abs: 10}, "0.01": {Abs: 0.01}}
	for in, want := range cases {
		got, err := ParseTolerance(in)
		if err != nil || got != want {
			t.Errorf("ParseTolerance(%q) = %+v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"abc", "-1", "150%", "x%"} {
		if _, err := ParseTolerance(bad); err == nil {
			t.Errorf("ParseTolerance(%q) accepted", bad)
		}
	}
	if s := (Tolerance{Rel: 0.005}).String(); s != "0.5%" {
		t.Errorf("String = %q", s)
	}
	if s := (Tolerance{Abs: 2}).String(); s != "2" {
		t.Errorf("String = %q", s)
	}
}

func TestAllowed(t *testing.T) {
	tol := DefaultTolerance
	if a := tol.Allowed(1000, model.UnitCurrency); a != 5 {
		t.Errorf("0.5%% of 1000 = %v", a)
	}
	if a := tol.Allowed(0, model.UnitCount); a != 0.005 {
		t.Errorf("floor = %v", a)
	}
	if a := tol.Allowed(0.02, model.UnitPercent); a != 0.0005 {
		t.Errorf("percent floor = %v", a)
	}
	if a := (Tolerance{Abs: 3}).Allowed(1e9, model.UnitNumber); a != 3 {
		t.Errorf("absolute = %v", a)
	}
}

func TestJudge(t *testing.T) {
	rev := model.Test{ID: "t-1", Question: "What was revenue for Bikes in 2025?", Unit: model.UnitCurrency, Expected: num(4812336.52)}
	pct := model.Test{ID: "t-2", Question: "What was gross margin in Q3?", Unit: model.UnitPercent, Expected: num(0.389)}
	cnt := model.Test{ID: "t-3", Question: "How many orders from Canada in 2025?", Unit: model.UnitCount, Expected: num(1204)}
	zero := model.Test{ID: "t-4", Question: "How many returns in 2025?", Unit: model.UnitCount, Expected: num(0)}
	aov := model.Test{ID: "t-6", Question: "By what percent did the average order value change from calendar year 2024 to 2025?", Unit: model.UnitPercent, Expected: num(0.009995779310751204)}
	growth := model.Test{ID: "t-5", Question: "By what percent did revenue change from calendar year 2025 to 2026?", Unit: model.UnitPercent, Expected: num(0.1394221975891545)}
	rows := func(v float64) *model.ResultTable {
		return &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{model.Value{Num: ptr(v)}}}}
	}
	cases := []struct {
		name  string
		t     model.Test
		reply model.Reply
		want  model.Verdict
		got   string
	}{
		{"exact", rev, model.Reply{Text: "Revenue was $4,812,336.52."}, model.Pass, "$4,812,336.52"},
		{"rounded within tolerance", rev, model.Reply{Text: "About $4.81M in 2025."}, model.Pass, "$4.81M"},
		{"too far", rev, model.Reply{Text: "Bikes brought in about $4.6M in 2025."}, model.Fail, "$4.6M"},
		{"year in question skipped", rev, model.Reply{Text: "In 2025 it was 4,812,336.52"}, model.Pass, "4,812,336.52"},
		{"percent", pct, model.Reply{Text: "Gross margin was 38.9%."}, model.Pass, "38.9%"},
		{"percent wrong", pct, model.Reply{Text: "It was 41.2%"}, model.Fail, "41.2%"},
		{"percent as fraction", pct, model.Reply{Text: "0.389"}, model.Pass, "0.389"},
		{"count", cnt, model.Reply{Text: "There were 1,204 orders."}, model.Pass, "1,204"},
		{"structured beats text", cnt, model.Reply{Text: "There were 5 orders.", Rows: &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{model.Value{Num: ptr(1204)}}}}}, model.Pass, ""},
		{"zero", zero, model.Reply{Text: "There were 0 returns."}, model.Pass, "0"},
		// A live Genie reply: the query returned percentage points, and the
		// text says the same value with a % sign.
		{"row in percentage points", growth, model.Reply{Text: "Revenue increased by **13.94%** from calendar year 2025 to calendar year 2026. With the single result shown, the reported revenue change percentage is **13.94221975891545**.",
			Rows: rows(13.94221975891545)}, model.Pass, "13.94%"},
		{"row in points, rounded percent", growth, model.Reply{Text: "It grew about 14%.", Rows: rows(13.94221975891545)}, model.Pass, "14%"},
		{"row as fraction stays", growth, model.Reply{Text: "Revenue rose 13.94%.", Rows: rows(0.1394221975891545)}, model.Pass, ""},
		{"row in points, under one", aov, model.Reply{Text: "The average order value increased by **0.9996%** from calendar year 2024 to 2025.", Rows: rows(0.9995779310751204)}, model.Pass, "0.9996%"},
		{"row in points, other percent", growth, model.Reply{Text: "Up 2.5% on last quarter.", Rows: rows(13.94221975891545)}, model.Fail, ""},
		{"no number", cnt, model.Reply{Text: "Lots of orders."}, model.Unclear, ""},
		{"refusal", cnt, model.Reply{Text: "Sorry, I can't answer that."}, model.Unclear, ""},
		{"asks back", cnt, model.Reply{Text: "Which year do you mean?"}, model.Unclear, ""},
	}
	for _, c := range cases {
		r := c.reply
		res := Judge(c.t, &r, DefaultTolerance)
		if res.Verdict != c.want {
			t.Errorf("%s: verdict %s, want %s (got %q)", c.name, res.Verdict, c.want, res.GotText)
		}
		if c.got != "" && res.GotText != c.got {
			t.Errorf("%s: picked %q, want %q", c.name, res.GotText, c.got)
		}
	}
	if res := Judge(cnt, nil, DefaultTolerance); res.Verdict != model.Unclear {
		t.Error("nil reply")
	}
	if res := Judge(model.Test{Question: "x"}, &model.Reply{Text: "5"}, DefaultTolerance); res.Verdict != model.Errored {
		t.Error("test with no expected answer")
	}
	res := Judge(rev, &model.Reply{Text: "$4.6M"}, DefaultTolerance)
	if res.OffBy < 0.04 || res.OffBy > 0.05 {
		t.Errorf("off by %v", res.OffBy)
	}
	if res := Judge(zero, &model.Reply{Text: "3 returns"}, DefaultTolerance); res.OffBy != 0 || res.Verdict != model.Fail {
		t.Errorf("zero expected: %+v", res)
	}
}

func ptr(v float64) *float64 { return &v }

func TestJudgeList(t *testing.T) {
	top := model.Test{ID: "t-9", Question: "Top 3 countries by orders in 2025?", Unit: model.UnitList,
		Expected: model.Answer{List: []string{"United States", "Germany", "Canada"}}}
	cases := map[string]model.Verdict{
		"1. United States 2. Germany 3. Canada":            model.Pass,
		"United States, then Germany and Canada.":          model.Pass,
		"Germany, United States and Canada":                model.Fail,
		"United States and Germany":                        model.Fail,
		"I don't know which countries had the most orders": model.Unclear,
	}
	for text, want := range cases {
		res := Judge(top, &model.Reply{Text: text}, DefaultTolerance)
		if res.Verdict != want {
			t.Errorf("%q: %s, want %s", text, res.Verdict, want)
		}
	}
}

func TestExplainFailure(t *testing.T) {
	right := "EVALUATE ROW(\"v\",\n  CALCULATE([Revenue],\n    'Product'[Category] = \"Bikes\",\n    'Date'[Year] = 2025))"
	rev := model.Test{Unit: model.UnitCurrency, Expected: num(100)}
	measures := map[string]string{"Customers": "DISTINCTCOUNT(Sales[CustomerKey])", "Revenue": "SUM(Sales[NetAmount])"}
	cases := []struct {
		name, agent string
		t           model.Test
		got         float64
		want        string
		agentSaid   string
	}{
		{"wrong measure", strings.Replace(right, "[Revenue]", "SUM(Sales[SalesAmount])", 1), rev, 104, CauseWrongMeasure, "Sales Amount"},
		{"filter value", strings.Replace(right, `"Bikes"`, `"Bike"`, 1), rev, 50, CauseFilterValue, "Bike"},
		{"missed filter", strings.Replace(right, "    'Product'[Category] = \"Bikes\",\n", "", 1), rev, 300, CauseMissedFilter, ""},
		{"units", right, rev, 100000, CauseUnits, ""},
		{"rounding", right, rev, 103, CauseRounding, ""},
		{"unknown", right, rev, 170, CauseUnknown, ""},
	}
	for _, c := range cases {
		res := model.Result{AgentQuery: c.agent, Got: num(c.got)}
		got := ExplainFailure(c.t, right, res, measures)
		if got.Key != c.want {
			t.Errorf("%s: cause %s, want %s", c.name, got.Key, c.want)
			continue
		}
		if c.agentSaid != "" && got.Agent != c.agentSaid {
			t.Errorf("%s: agent part %q", c.name, got.Agent)
		}
		for _, s := range got.Spans {
			if s.Start < 0 || s.End > len(c.agent) || s.Start >= s.End {
				t.Errorf("%s: bad span %+v", c.name, s)
			}
		}
	}

	fiscalRight := "EVALUATE ROW(\"v\",\n  CALCULATE([Revenue],\n    'Date'[Fiscal Year] = \"FY2025\"))"
	fiscalAgent := "EVALUATE ROW(\"v\",\n  CALCULATE([Revenue],\n    'Date'[Year] = 2025))"
	if c := ExplainFailure(rev, fiscalRight, model.Result{AgentQuery: fiscalAgent}, nil); c.Key != CauseFiscal {
		t.Errorf("fiscal: %s", c.Key)
	}
	cust := "EVALUATE ROW(\"v\", CALCULATE([Customers], 'Date'[Year] = 2025))"
	rows := "EVALUATE ROW(\"v\", CALCULATE(COUNT(Sales[CustomerKey]), 'Date'[Year] = 2025))"
	if c := ExplainFailure(model.Test{Unit: model.UnitCount}, cust, model.Result{AgentQuery: rows}, measures); c.Key != CauseDoubleCount {
		t.Errorf("double count: %s", c.Key)
	}
	written := "EVALUATE ROW(\"v\", CALCULATE(DISTINCTCOUNT(Sales[CustomerKey]), 'Date'[Year] = 2025))"
	if c := ExplainFailure(model.Test{Unit: model.UnitCount, Expected: num(10)}, cust, model.Result{AgentQuery: written, Got: num(10.2)}, measures); c.Key == CauseWrongMeasure {
		t.Error("a measure written out by hand counted as the wrong measure")
	}
	// Rounding only when the number as written is the right one rounded:
	// a different number close by is not. Found in the HTTP live test,
	// where "43.99%" for 43.59% and "13.86%" for 13.94% were called rounding.
	for _, c := range []struct {
		right, got float64
		text, want string
	}{
		{96.4, 100, "100", CauseRounding},
		{9_460_000, 9_500_000, "$9.5M", CauseRounding},
		{0.4359, 0.44, "44%", CauseRounding},
		{0.4359, 0.4399, "43.99%", CauseUnknown},
		{0.1394, 0.1386, "13.86%", CauseUnknown},
		{100, 103, "103", CauseUnknown},
		{100, 103, "", CauseRounding},
	} {
		tt := model.Test{Unit: model.UnitCurrency, Expected: num(c.right)}
		if got := ExplainFailure(tt, right, model.Result{AgentQuery: right, Got: num(c.got), GotText: c.text}, nil); got.Key != c.want {
			t.Errorf("%v written %q for %v: %s, want %s", c.got, c.text, c.right, got.Key, c.want)
		}
	}
	if c := ExplainFailure(rev, right, model.Result{}, nil); c.Key != CauseUnknown {
		t.Errorf("no agent query: %s", c.Key)
	}
}

func TestCauseText(t *testing.T) {
	for _, c := range []Cause{
		{Key: CauseWrongMeasure, Agent: "Sales Amount", Right: "Revenue"}, {Key: CauseFilterValue, Agent: "UK", Right: "United Kingdom"},
		{Key: CauseFiscal}, {Key: CauseMissedFilter, Right: "Category"}, {Key: CauseUnits}, {Key: CauseUnits, Agent: "a count", Right: "a rate"},
		{Key: CauseDoubleCount}, {Key: CauseRounding}, {Key: CauseUnknown},
	} {
		why, fix := c.Explain()
		for name, s := range map[string]string{"short": c.Short(), "long": c.Long(), "label": c.Label(), "why": why, "fix": fix} {
			if s == "" || strings.Contains(s, "—") || strings.Contains(s, "!") {
				t.Errorf("%s %s: %q", c.Key, name, s)
			}
		}
	}
	if got := (Cause{Key: CauseWrongMeasure, Agent: "Sales Amount", Right: "Revenue"}).Long(); got != "Wrong measure: Sales Amount used for revenue" {
		t.Errorf("long = %q", got)
	}
}

func TestSummarize(t *testing.T) {
	headline := []model.Grade{model.GradeA, model.GradeB}
	tests := []model.Test{
		{ID: "1", Grade: "A"}, {ID: "2", Grade: "A"}, {ID: "3", Grade: "B"}, {ID: "4", Grade: "B"},
		{ID: "5", Grade: "C"}, {ID: "6", Grade: "A", Status: model.StatusConflict, ConflictOf: "7"},
		{ID: "7", Grade: "A", Status: model.StatusConflict, ConflictOf: "6"}, {ID: "8", Grade: "A"}, {ID: "9", Grade: "A"},
	}
	results := []model.Result{
		{TestID: "1", Verdict: model.Pass}, {TestID: "2", Verdict: model.Pass}, {TestID: "3", Verdict: model.Fail},
		{TestID: "4", Verdict: model.Unclear}, {TestID: "5", Verdict: model.Pass}, {TestID: "8", Verdict: model.Errored},
	}
	c, sc := Summarize(tests, results, headline)
	want := model.Counts{Pass: 2, Fail: 1, Unclear: 1, Errors: 1, GradeC: 1, Conflicts: 1, Skipped: 2}
	if c != want || sc != 50 {
		t.Errorf("got %+v score %d, want %+v 50", c, sc, want)
	}
	if Percent(1, 0) != 0 || Percent(2, 3) != 67 {
		t.Error("Percent")
	}
}

func TestGroupsAndWeakest(t *testing.T) {
	results := []model.Result{
		{TestID: "1", Verdict: model.Fail, Cause: CauseUnknown}, {TestID: "2", Verdict: model.Fail, Cause: CauseFiscal},
		{TestID: "3", Verdict: model.Fail}, {TestID: "4", Verdict: model.Fail, Cause: CauseFiscal},
		{TestID: "5", Verdict: model.Fail, Cause: CauseRounding}, {TestID: "6", Verdict: model.Pass},
	}
	g := GroupFailures(results)
	if len(g) != 3 || g[0].Cause.Key != CauseFiscal || len(g[0].TestIDs) != 2 {
		t.Fatalf("groups %+v", g)
	}
	if g[1].Cause.Key != CauseUnknown || len(g[1].TestIDs) != 2 || g[2].Cause.Key != CauseRounding {
		t.Errorf("unknown should come after equal-sized groups, rounding last: %+v", g)
	}
	q := func(m string) *model.Query { return &model.Query{Measure: m} }
	tests := []model.Test{
		{ID: "1", Grade: "A", Query: q("Revenue")}, {ID: "2", Grade: "A", Query: q("Revenue")}, {ID: "3", Grade: "A", Query: q("Orders")},
		{ID: "4", Grade: "A", Query: q("Orders")}, {ID: "5", Grade: "C", Query: q("Margin")}, {ID: "6", Grade: "A", Query: q("Orders")},
	}
	w := WeakestMeasures(tests, results, []model.Grade{"A"}, 5)
	if len(w) != 2 || w[0].Measure != "Revenue" || w[0].Percent != 0 || w[1].Percent != 33 {
		t.Errorf("weakest %+v", w)
	}
	if len(WeakestMeasures(tests, results, []model.Grade{"A"}, 1)) != 1 {
		t.Error("limit ignored")
	}
	for s, want := range map[int]string{100: "85-100", 85: "85-100", 84: "70-84", 50: "50-69", 49: "0-49"} {
		if Band(s) != want {
			t.Errorf("Band(%d) = %s", s, Band(s))
		}
	}
}

// A rate whose definition starts with the same SUM the agent used is still a units mistake.
func TestRateIsNotWrittenOut(t *testing.T) {
	measures := map[string]string{"Returns Rate": "DIVIDE(SUM(Sales[ReturnQty]), SUM(Sales[Qty]))"}
	right := "EVALUATE ROW(\"v\", CALCULATE([Returns Rate], 'Date'[Year] = 2026))"
	agent := "EVALUATE ROW(\"v\", CALCULATE(SUM(Sales[ReturnQty]), 'Date'[Year] = 2026))"
	tt := model.Test{Unit: model.UnitPercent, Expected: num(0.04155)}
	if c := ExplainFailure(tt, right, model.Result{AgentQuery: agent, Got: num(387)}, measures); c.Key != CauseUnits {
		t.Errorf("cause %s, want units", c.Key)
	}
}

// Two replies from a live Foundry run, whose code interpreter writes Python.
// Both answers are rates, so neither is a units mistake, and nothing in
// Python can show a wrong measure.
func TestLiveRateRepliesAreNotUnits(t *testing.T) {
	measures := map[string]string{
		"Returns Rate":   "DIVIDE(SUM(Sales[ReturnQty]), SUM(Sales[Quantity]))",
		"Gross Margin %": "DIVIDE([Revenue] - [Cost], [Revenue])",
	}
	cases := []struct {
		name, right, agent, reply string
		test                      model.Test
	}{
		{
			name:  "returns rate for clothing in 2026",
			right: "EVALUATE ROW(\"v\",\n  CALCULATE([Returns Rate],\n    'Product'[Category] = \"Clothing\",\n    'Date'[Year] = 2026))",
			agent: "import pandas as pd, os, glob, numpy as np\nsales=pd.read_csv('/mnt/data/assistant-2njciJTa2wJofB5jd8R7Ud-sales.csv')\ncust=pd.read_csv('/mnt/data/assistant-3wUF77ytnm7FzJxZGV1Pq7-customer.csv')\nprod=pd.read_csv('/mnt/data/assistant-9zY99EKmzhUx51SAxJuvTS-product.csv')\nsales.head(), cust.head(), prod.head(), sales.columns, cust.columns, prod.columns\n",
			reply: "3.78%",
			test:  model.Test{ID: "t-0006", Question: "What was the returns rate for clothing in 2026?", Unit: model.UnitPercent, Expected: num(0.04155)},
		},
		{
			name:  "gross margin last month",
			right: "EVALUATE ROW(\"v\",\n  CALCULATE([Gross Margin %],\n    'Date'[Month] = \"2027-01\"))",
			agent: "import pandas as pd, os, json, numpy as np\nsales=pd.read_csv('/mnt/data/assistant-2njciJTa2wJofB5jd8R7Ud-sales.csv')\nsales['OrderDate']=pd.to_datetime(sales['OrderDate'])\nsales.head(), sales['OrderDate'].max(), sales['OrderDate'].min(), sales.columns.tolist()\n",
			reply: "39.0% was the gross margin last month.",
			test:  model.Test{ID: "t-0152", Question: "What was the gross margin last month?", Unit: model.UnitPercent, Expected: num(0.363022)},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.test.QueryText = c.right
			res := Judge(c.test, &model.Reply{Text: c.reply, Query: c.agent, Dialect: "python"}, DefaultTolerance)
			if res.Verdict != model.Fail {
				t.Fatalf("verdict %s, want fail", res.Verdict)
			}
			cause := ExplainFailure(c.test, c.right, res, measures)
			if cause.Key == CauseUnits || cause.Key == CauseWrongMeasure {
				t.Errorf("cause %s (%s, not %s), but the agent answered with a rate and its query is Python", cause.Key, cause.Agent, cause.Right)
			}
		})
	}

	// The same mistake in DAX, answered with a rate, is a wrong measure, not units.
	right := "EVALUATE ROW(\"v\", CALCULATE([Returns Rate], 'Date'[Year] = 2026))"
	agent := "EVALUATE ROW(\"v\", CALCULATE(SUM(Sales[ReturnQty]), 'Date'[Year] = 2026))"
	tt := model.Test{Unit: model.UnitPercent, Expected: num(0.04155)}
	if c := ExplainFailure(tt, right, model.Result{AgentQuery: agent, Got: num(0.0378), GotText: "3.78%"}, measures); c.Key == CauseUnits {
		t.Errorf("cause units for an answer written as a rate")
	}
}

// A bare number on a percent test is read as written, never scaled.
func TestBareNumberOnPercentTest(t *testing.T) {
	tt := model.Test{ID: "t-0121", Question: "How much did the number of customers change in 2025 compared with 2024?",
		Unit: model.UnitPercent, Expected: num(0.052511)}
	for reply, want := range map[string]float64{
		"345 more customers in 2025 than in 2024 (6,915 vs 6,570).": 345,
		"The change was 0.0525.":                                    0.0525,
		"Up 5.25%.":                                                 0.0525,
		"Up 5.25 percent.":                                          0.0525,
	} {
		res := Judge(tt, &model.Reply{Text: reply}, DefaultTolerance)
		if res.Got.Num == nil || math.Abs(*res.Got.Num-want) > 1e-12 {
			t.Errorf("%q read as %v (%q), want %v", reply, res.Got, res.GotText, want)
		}
	}
}

func TestFiscalInReply(t *testing.T) {
	for _, c := range []struct {
		q, reply string
		want     bool
	}{
		{"Revenue in 2026", "Revenue was $5M in FY2026.", true},
		{"Revenue in 2026", "Revenue was $5M in FY26.", true},
		{"Revenue in 2026", "Revenue for fiscal year 2026 was $5M.", true},
		{"Revenue in 2026", "Revenue was $5M in 2026.", false},
		{"Revenue in 2026", "Revenue was $5M; FY2025 was $4M.", false},
		{"Revenue in fiscal 2026", "Revenue was $5M in FY2026.", false},
		{"Revenue in FY2026", "Revenue was $5M in FY2026.", false},
	} {
		if _, got := fiscalInReply(c.q, c.reply); got != c.want {
			t.Errorf("%q / %q: %v", c.q, c.reply, got)
		}
	}
}
