// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package tsql

import (
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestCompile(t *testing.T) {
	cases := []struct {
		q    model.Query
		opt  Options
		want string
	}{
		{model.Query{Table: "Sales", Agg: model.AggCount}, Options{}, "SELECT COUNT_BIG(*) AS v FROM [Sales]"},
		{model.Query{Table: "dbo.Sales", Agg: model.AggSum, Column: "Net Amount"}, Options{}, "SELECT SUM(CAST([Net Amount] AS float)) AS v FROM [dbo].[Sales]"},
		{model.Query{Table: "Sales", Agg: model.AggDistinct, Column: "Customer]Id"}, Options{}, "SELECT COUNT_BIG(DISTINCT [Customer]]Id]) AS v FROM [Sales]"},
		{model.Query{Table: "Sales", Agg: model.AggCount, Filters: map[string]string{"Sales[Country]": "Côte d'Ivoire", "Sales[Year]": "2025"}},
			Options{Numeric: map[string]bool{"Sales[Year]": true}},
			"SELECT COUNT_BIG(*) AS v FROM [Sales]\nWHERE [Country] = N'Côte d''Ivoire'\n  AND [Year] = 2025"},
	}
	for _, c := range cases {
		got, err := Compile(c.q, c.opt)
		if err != nil || got != c.want {
			t.Errorf("Compile(%+v)\n got %q, %v\nwant %q", c.q, got, err, c.want)
		}
	}
	if _, err := Compile(model.Query{Measure: "Revenue"}, Options{}); err == nil {
		t.Error("a measure query compiled")
	}
	if _, err := Compile(model.Query{Table: "Sales", Agg: model.AggCount, Filters: map[string]string{"Other[C]": "x"}}, Options{}); err == nil {
		t.Error("a filter on another table compiled")
	}
}
