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

// TestPlanSampleDashboard plans the dashboard that
// testdata/databricks-dashboards/create-sample.sh creates for the live
// test, so a change that breaks it shows here first.
func TestPlanSampleDashboard(t *testing.T) {
	b, err := os.ReadFile("../../testdata/databricks-dashboards/sample.lvdash.json")
	if err != nil {
		t.Fatal(err)
	}
	cols := func(sql string) ([]DashColumn, error) {
		if err := readonly.CheckSelect(sql); err != nil {
			t.Errorf("probe fails the check: %v", err)
		}
		if strings.Contains(sql, "WHERE o_orderpriority") {
			return []DashColumn{{"o_totalprice", "DECIMAL"}}, nil
		}
		return []DashColumn{{"o_orderkey", "LONG"}, {"o_custkey", "LONG"}, {"o_orderstatus", "STRING"},
			{"o_totalprice", "DECIMAL"}, {"o_orderdate", "DATE"}, {"o_orderpriority", "STRING"}}, nil
	}
	plan, err := PlanDashboard("Countermark sample", string(b), DashboardRef{}, cols)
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
		if q.Widget == "Finished orders" && !strings.Contains(q.SQL, "o_orderstatus") {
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
	if !reasons[SkipParam] || len(plan.Skips) != 2 {
		t.Errorf("skips %+v", plan.Skips)
	}
}
