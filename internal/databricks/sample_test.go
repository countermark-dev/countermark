// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/readonly"
)

func sampleCols(t *testing.T) ColumnsFunc {
	return func(sql string) ([]DashColumn, error) {
		if err := readonly.CheckSelect(sql); err != nil {
			t.Errorf("probe fails the check: %v", err)
		}
		if strings.Contains(sql, "WHERE o_orderpriority") {
			return []DashColumn{{"o_totalprice", "DECIMAL"}}, nil
		}
		return []DashColumn{{"o_orderkey", "LONG"}, {"o_custkey", "LONG"}, {"o_orderstatus", "STRING"},
			{"o_totalprice", "DECIMAL"}, {"o_orderdate", "DATE"}, {"o_orderpriority", "STRING"}}, nil
	}
}

func readSample(t *testing.T) string {
	b, err := os.ReadFile("../../testdata/databricks-dashboards/sample.lvdash.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestPlanSampleDashboard plans the dashboard that
// testdata/databricks-dashboards/create-sample.sh creates for the live
// test, so a change that breaks it shows here first.
func TestPlanSampleDashboard(t *testing.T) {
	plan, err := PlanDashboard("Countermark sample", readSample(t), DashboardRef{}, sampleCols(t))
	if err != nil {
		t.Fatal(err)
	}
	var widgets []string
	for _, q := range plan.Questions {
		widgets = append(widgets, q.Widget)
		if err := readonly.CheckSelect(q.SQL); err != nil {
			t.Errorf("%s: %v\n%s", q.Widget, err, q.SQL)
		}
		if !strings.Contains(q.SQL, "samples.tpch.orders") {
			t.Errorf("%s doesn't read samples.tpch.orders:\n%s", q.Widget, q.SQL)
		}
		if q.Widget == "Finished orders" && !strings.Contains(q.SQL, "`o_orderstatus` = 'F'") {
			t.Errorf("the filtered counter lost its filter:\n%s", q.SQL)
		}
		t.Logf("%s | %s", q.Evidence(plan.Name), q.Question)
	}
	sort.Strings(widgets)
	if got := strings.Join(widgets, ", "); got != "Customers, Finished orders, Number of orders, Order value by month, Order value by priority, Total order value" {
		t.Errorf("questions from %s", got)
	}
	reasons := map[string]bool{}
	for _, s := range plan.Skips {
		reasons[s.Reason] = true
		t.Logf("skipped %s: %s (%s)", s.Widget, s.Reason, s.Detail)
	}
	if !reasons[SkipParam] || !reasons[SkipNoNumber] || len(plan.Skips) != 2 {
		t.Errorf("skips %+v", plan.Skips)
	}
	wantQuestions(t, plan, map[string]string{
		"Total order value":       "What was the total order value?",
		"Number of orders":        "How many orders were there?",
		"Customers":               "How many customers were there?",
		"Order value by priority": "Which 3 priorities had the highest total price?",
		"Order value by month":    "Which 3 months had the highest total price?",
		"Finished orders":         "How many finished orders were there with order status F?",
	})
}

// TestSampleWordingFromColumns takes the display names off the sample's
// fields and the title off its filter, so the questions name the columns:
// o_orderpriority is "order priorities", o_totalprice is "total price",
// o_orderstatus is "order status".
func TestSampleWordingFromColumns(t *testing.T) {
	s := readSample(t)
	for _, r := range [][2]string{
		{`"displayName": "Priority"`, `"displayName": "o_orderpriority"`},
		{`"displayName": "Total price"`, `"displayName": ""`},
		{`"title": "Order status"`, `"title": ""`},
	} {
		if !strings.Contains(s, r[0]) {
			t.Fatalf("the sample has no %s", r[0])
		}
		s = strings.ReplaceAll(s, r[0], r[1])
	}
	plan, err := PlanDashboard("Countermark sample", s, DashboardRef{}, sampleCols(t))
	if err != nil {
		t.Fatal(err)
	}
	wantQuestions(t, plan, map[string]string{
		"Order value by priority": "Which 3 order priorities had the highest total price?",
		"Order value by month":    "Which 3 months had the highest total price?",
		"Finished orders":         "How many finished orders were there with order status F?",
	})
}

func wantQuestions(t *testing.T, plan *DashPlan, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for _, q := range plan.Questions {
		got[q.Widget] = q.Question
	}
	for w, q := range want {
		if got[w] != q {
			t.Errorf("%s: got %q, want %q", w, got[w], q)
		}
	}
}
