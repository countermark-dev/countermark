// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestFilterWords(t *testing.T) {
	for _, c := range []struct {
		d    model.Dimension
		v    string
		want string
	}{
		{model.Dimension{Table: "Date", Column: "Year"}, "2025", "in 2025"},
		{model.Dimension{Table: "Date", Column: "Fiscal Quarter"}, "FQ1", "in FQ1"},
		{model.Dimension{Table: "Date", Column: "Month Name"}, "March", "in March"},
	} {
		if got := FilterWords(c.d, c.v); got != c.want {
			t.Errorf("%s = %q: got %q, want %q", c.d.Column, c.v, got, c.want)
		}
	}
	// Other columns use the same words as every other question.
	d := model.Dimension{Table: "Product", Column: "Category", Noun: "category"}
	if got := FilterWords(d, "Bikes"); got != filterFor(d, "Bikes") || !strings.Contains(got, "Bikes") {
		t.Errorf("got %q", got)
	}
}

func TestMeasureQuestion(t *testing.T) {
	revenue := model.Measure{Name: "Revenue", Unit: model.UnitCurrency}
	q := MeasureQuestion(revenue, []string{"for Bikes", "in 2025"})
	if len(q) != 2 || !strings.HasPrefix(q[0], "What was ") || !strings.HasSuffix(q[0], "revenue for Bikes in 2025?") || q[1] != "Revenue for Bikes in 2025?" {
		t.Errorf("revenue: %q", q)
	}
	q = MeasureQuestion(revenue, nil)
	if !strings.HasSuffix(q[0], "revenue overall?") {
		t.Errorf("no filters: %q", q)
	}
	q = MeasureQuestion(model.Measure{Name: "Orders", Unit: model.UnitCount}, []string{"in 2025"})
	if !strings.HasPrefix(q[0], "How many ") || !strings.HasSuffix(q[0], " were there in 2025?") {
		t.Errorf("count: %q", q)
	}
	// The same measure and filters always give the same words.
	if a, b := MeasureQuestion(revenue, []string{"in 2025"}), MeasureQuestion(revenue, []string{"in 2025"}); a[0] != b[0] || a[1] != b[1] {
		t.Errorf("not deterministic: %q %q", a, b)
	}
}
