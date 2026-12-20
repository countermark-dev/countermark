// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func pyResult(query string, got float64) model.Result {
	return model.Result{Verdict: model.Fail, AgentQuery: query, AgentDialect: "python", Got: num(got)}
}

func TestPythonCauses(t *testing.T) {
	measures := map[string]string{
		"Revenue":   "SUM(Sales[SalesAmount])",
		"Customers": "DISTINCTCOUNT(Sales[CustomerKey])",
	}
	revenue2026 := "EVALUATE ROW(\"v\", CALCULATE([Revenue], 'Customer'[Country] = \"Canada\", 'Date'[Year] = 2026))"
	cases := []struct {
		name     string
		test     model.Test
		expected string
		query    string
		key      string
		agent    string
		right    string
	}{
		{
			name: "wrong period", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[(df.Country=='Canada') & (df.OrderDate.dt.year==2025)]['SalesAmount'].sum()",
			key:   CausePeriod, agent: "calendar 2025", right: "calendar 2026",
		},
		{
			name: "relative period", expected: "EVALUATE ROW(\"v\", CALCULATE([Revenue], 'Date'[Quarter] = \"Q4\", 'Date'[Year] = 2026))",
			test: model.Test{Question: "Revenue last quarter", Unit: model.UnitCurrency, Expected: num(100),
				Relative: &model.Relative{Unit: "quarter", Offset: -1, Period: "2026-Q4"}},
			query: "start='2026-04-01'; end='2026-06-30'\nq=sales[(sales['OrderDate']>=start)&(sales['OrderDate']<=end)]\nq['SalesAmount'].sum()",
			key:   CausePeriod, agent: "Q2 2026", right: "Q4 2026",
		},
		{
			name: "fiscal year for a calendar year", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df['FY']=np.where(df['OrderDate'].dt.month>=4, df['OrderDate'].dt.year+1, df['OrderDate'].dt.year)\ndf[(df.Country=='Canada') & (df['FY']==2026)]['SalesAmount'].sum()",
			key:   CauseFiscal, agent: "fiscal 2026", right: "calendar 2026",
		},
		{
			name: "calendar year for a fiscal year", expected: "EVALUATE ROW(\"v\", CALCULATE([Revenue], 'Customer'[Country] = \"Canada\", 'Date'[Fiscal Year] = \"FY2026\"))",
			test:  model.Test{Question: "Revenue for Canada in fiscal 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[(df.Country=='Canada') & (df.OrderDate.dt.year==2026)]['SalesAmount'].sum()",
			key:   CauseFiscal, agent: "calendar 2026", right: "fiscal 2026",
		},
		{
			name: "wrong filter value", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[(df.Country=='CA') & (df.OrderDate.dt.year==2026)]['SalesAmount'].sum()",
			key:   CauseFilterValue, agent: "CA", right: "Canada",
		},
		{
			name: "filter value in the wrong case", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[(df.Country=='canada') & (df.OrderDate.dt.year==2026)]['SalesAmount'].sum()",
			key:   CauseFilterValue, agent: "canada", right: "Canada",
		},
		{
			name: "missing filter", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[df.OrderDate.dt.year==2026]['SalesAmount'].sum()",
			key:   CauseMissedFilter, right: "Country",
		},
		{
			name: "missing date filter", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[df.Country=='Canada']['SalesAmount'].sum()",
			key:   CauseMissedFilter, right: "Year",
		},
		{
			name: "wrong aggregation", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[(df.Country=='Canada') & (df.OrderDate.dt.year==2026)]['SalesAmount'].mean()",
			key:   CauseWrongMeasure, agent: "average of Sales Amount", right: "sum of Sales Amount",
		},
		{
			name: "wrong column", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[(df.Country=='Canada') & (df.OrderDate.dt.year==2026)]['TotalCost'].sum()",
			key:   CauseWrongMeasure, agent: "Total Cost", right: "Revenue",
		},
		{
			name: "rows counted, not distinct", expected: "EVALUATE ROW(\"v\", CALCULATE([Customers], 'Date'[Year] = 2026))",
			test:  model.Test{Question: "Customers in 2026", Unit: model.UnitCount, Expected: num(100)},
			query: "df[df.OrderDate.dt.year==2026]['CustomerKey'].count()",
			key:   CauseDoubleCount, agent: "Customer Key", right: "Customers",
		},
		{
			name: "change given as a count", expected: "EVALUATE ROW(\"v\", DIVIDE(CALCULATE([Revenue], 'Date'[Year] = 2026), CALCULATE([Revenue], 'Date'[Year] = 2025)) - 1)",
			test: model.Test{Question: "How much did revenue change from 2025 to 2026?", Unit: model.UnitPercent, Expected: num(0.1),
				Query: &model.Query{Measure: "Revenue", Change: &model.Change{On: "Date[Year]", From: "2025", To: "2026"}}},
			query: "a=df[df.OrderDate.dt.year==2026]['SalesAmount'].sum()\nb=df[df.OrderDate.dt.year==2025]['SalesAmount'].sum()\na-b",
			key:   CauseChangeCount, agent: "a count", right: "a percent",
		},
		{
			name:  "no expected query: fiscal year for the question's year",
			test:  model.Test{Question: "Customers in the United Kingdom in 2026", Unit: model.UnitCount, Expected: num(1321)},
			query: "df['FY']=np.where(df['OrderDate'].dt.month>=4, df['OrderDate'].dt.year+1, df['OrderDate'].dt.year)\nuk=df[(df['Country']=='United Kingdom') & (df['FY']==2026)]\nuk['CustomerKey'].nunique()",
			key:   CauseFiscal, agent: "fiscal 2026", right: "calendar 2026",
		},
		{
			name: "unreadable", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "total = 0\nfor r in rows:\n    total += r\ntotal",
			key:   CauseUnreadable,
		},
		{
			name: "not Python at all", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "SELECT SUM(amount) FROM sales WHERE country = 'Canada'",
			key:   CauseUnreadable,
		},
		{
			name: "no answer", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "prod = pd.read_csv('product.csv')\n# the customer file is missing",
			key:   CauseNoAnswer,
		},
		{
			name: "query matches", expected: revenue2026,
			test:  model.Test{Question: "Revenue for Canada in 2026", Unit: model.UnitCurrency, Expected: num(100)},
			query: "df[(df.Country=='Canada') & (df.OrderDate.dt.year==2026)]['SalesAmount'].sum()",
			key:   CauseUnclear,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ExplainFailure(c.test, c.expected, pyResult(c.query, 50), measures)
			if got.Key != c.key || got.Agent != c.agent || got.Right != c.right {
				t.Errorf("cause = %+v, want %s (%q, %q)", got, c.key, c.agent, c.right)
			}
		})
	}
}

func TestPythonCauseSpans(t *testing.T) {
	q := "df[(df.Country=='CA') & (df.OrderDate.dt.year==2026)]['SalesAmount'].sum()"
	c := ExplainFailure(model.Test{Question: "Revenue for Canada in 2026"},
		"EVALUATE ROW(\"v\", CALCULATE(SUM(Sales[SalesAmount]), 'Customer'[Country] = \"Canada\"))", pyResult(q, 5), nil)
	if len(c.Spans) != 1 || q[c.Spans[0].Start:c.Spans[0].End] != "(df.Country=='CA')" {
		t.Errorf("spans = %+v", c.Spans)
	}
}

func TestPythonUnknownMeasureIsNotGuessed(t *testing.T) {
	// The right query names a measure whose definition isn't known, so the
	// sums in the agent's code can't be compared with it.
	c := ExplainFailure(model.Test{Question: "Gross margin in 2026", Unit: model.UnitPercent, Expected: num(0.42)},
		"EVALUATE ROW(\"v\", CALCULATE([Gross Margin %], 'Date'[Year] = 2026))",
		pyResult("d=df[df.OrderDate.dt.year==2026]\nr=d['SalesAmount'].sum()\n(r-d['TotalCost'].sum())/r", 0.3), nil)
	if c.Key != CauseUnclear {
		t.Errorf("cause = %+v, want unclear", c)
	}
}

// TestLiveRun re-runs cause analysis offline on the seven failures from the
// live run of 2026-12-11, from the replies and queries it saved.
func TestLiveRun(t *testing.T) {
	b, err := os.ReadFile("testdata/live-run-2026-12-11.json")
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Tests   []model.Test   `json:"tests"`
		Results []model.Result `json:"results"`
	}
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	tests := map[string]model.Test{}
	for _, tt := range saved.Tests {
		tests[tt.ID] = tt
	}
	want := map[string]string{
		"t-0006": CauseFiscal,   // was fiscal-calendar, from the reply
		"t-0135": CauseNoAnswer, // was unknown
		"t-0150": CausePeriod,   // was other-period, from the alternates
		"t-0151": CausePeriod,   // was unknown
		"t-0159": CauseFiscal,   // was fiscal-calendar, from the reply
		"t-0161": CauseFiscal,   // was fiscal-calendar, from the reply
		"t-0163": CauseFiscal,   // was unknown
	}
	explain := Explainer(nil)
	for _, old := range saved.Results {
		tt := tests[old.TestID]
		reply := &model.Reply{Text: old.Reply, Query: old.AgentQuery, Dialect: old.AgentDialect}
		res := Judge(tt, reply, DefaultTolerance)
		if res.Verdict != old.Verdict {
			t.Errorf("%s: verdict %s, saved %s", old.TestID, res.Verdict, old.Verdict)
		}
		if res.Verdict == model.Fail && res.Cause == "" {
			c := explain(tt, res)
			res.Cause, res.CauseAgent, res.CauseRight = c.Key, c.Agent, c.Right
		}
		if res.Cause != want[old.TestID] {
			t.Errorf("%s: cause %s (%s, %s), want %s", old.TestID, res.Cause, res.CauseAgent, res.CauseRight, want[old.TestID])
		}
		t.Logf("%s: %s -> %s (%s / %s)", old.TestID, old.Cause, res.Cause, res.CauseAgent, res.CauseRight)
	}
}
