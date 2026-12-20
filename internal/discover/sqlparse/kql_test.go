// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlparse

import (
	"errors"
	"strings"
	"testing"
)

func quoteKQL(s string) string { return s }

func TestParseKQLReadsSummarizePatterns(t *testing.T) {
	cases := []struct {
		q                      string
		from, where, items, by string
		joins                  int
	}{
		{q: "Orders | where Status != 'Cancelled' | summarize revenue = sum(Amount)",
			from: "Orders", where: "(status <> 'Cancelled')", items: "SUM(amount) AS revenue"},
		{q: "Orders\n| where OrderDate >= datetime(2025-01-01) and OrderDate < datetime(2025-04-01)\n| summarize v = sum(Amount)",
			from: "Orders", where: "((orderdate >= DATE '2025-01-01') AND (orderdate < DATE '2025-04-01'))", items: "SUM(amount) AS v"},
		{q: "Orders | summarize revenue = sum(Amount) by Region, bin(OrderDate, 1d) | top 3 by revenue desc",
			from: "Orders", items: "region, BIN(orderdate, 1d), SUM(amount) AS revenue", by: "region, BIN(orderdate, 1d)"},
		{q: "Orders | where Status in ('Paid', 'Shipped') | summarize orders = count() by k = tostring(Region) | sort by orders desc | take 5",
			from: "Orders", where: "status IN ('Paid', 'Shipped')", items: "CAST(region AS VARCHAR) AS k, COUNT(*) AS orders", by: "CAST(region AS VARCHAR)"},
		{q: "Orders | count", from: "Orders", items: "COUNT(*) AS Count"},
		{q: "Orders | summarize returned = countif(Status == 'Returned'), net = sumif(Amount, Status != 'Returned')",
			from: "Orders", items: "COUNT(CASE WHEN (status = 'Returned') THEN 1 END) AS returned, SUM(CASE WHEN (status <> 'Returned') THEN amount END) AS net"},
		{q: "let start = datetime(2025-01-01);\nOrders | where OrderDate >= start | summarize sum(Amount)",
			from: "Orders", where: "(orderdate >= DATE '2025-01-01')", items: "SUM(amount)"},
		{q: "Orders | where OrderDate > ago(30d) | summarize customers = dcount(CustomerId)",
			from: "Orders", where: "(orderdate > ?)", items: "COUNT(DISTINCT customerid) AS customers"},
		{q: "['Order Lines'] | where isnotempty(['Ship Date']) and not(Status == 'x') | summarize avg(['Unit Price'])",
			from: "Order Lines", where: "(ship date IS NOT NULL AND NOT (status = 'x'))", items: "AVG(unit price)"},
		{q: "database('Sales').Orders | where Amount between (10 .. 20) | summarize sum(Amount)",
			from: "Sales.Orders", where: "amount BETWEEN 10 AND 20", items: "SUM(amount)"},
		{q: "Orders | lookup kind=leftouter (Customers | where IsCurrent == true | project CustomerId, Segment) on CustomerId | summarize sum(Amount) by Segment",
			from: "Orders", items: "segment, SUM(amount)", by: "segment", joins: 1},
		{q: "Orders | join kind=inner (Stores) on $left.StoreId == $right.Id | summarize sum(Amount)",
			from: "Orders", items: "SUM(amount)", joins: 1},
		{q: "ValidOrders() | summarize v = sum(Amount) // a function", from: "ValidOrders", items: "SUM(amount) AS v"},
		{q: "Orders | project Amount, Region | summarize sum(Amount) by Region | project-rename Total = sum_Amount | render barchart",
			from: "Orders", items: "region, SUM(amount)", by: "region"},
		{q: "Orders | where Note == 'it''s' 'joined' | summarize count()",
			from: "Orders", where: "(note = 'itsjoined')", items: "COUNT(*)"},
	}
	for _, c := range cases {
		s, err := ParseKQL(c.q)
		if err != nil {
			t.Errorf("%q: %v", c.q, err)
			continue
		}
		var items, by []string
		for _, it := range s.Items {
			x := it.Expr.String()
			if it.Alias != "" {
				x += " AS " + it.Alias
			}
			items = append(items, x)
		}
		for _, g := range s.GroupBy {
			by = append(by, g.String())
		}
		where := ""
		if s.Where != nil {
			where = s.Where.String()
		}
		if s.From.Name != c.from || where != c.where || strings.Join(items, ", ") != c.items || strings.Join(by, ", ") != c.by || len(s.Joins) != c.joins {
			t.Errorf("%q:\n from %q where %q\n items %q\n by %q, %d joins", c.q, s.From.Name, where, strings.Join(items, ", "), strings.Join(by, ", "), len(s.Joins))
		}
	}
}

func TestParseKQLJoinsReadAsSQLWould(t *testing.T) {
	s, err := ParseKQL("Orders | lookup (Customers | where IsCurrent == true) on $left.CustomerId == $right.Id | summarize sum(Amount)")
	if err != nil {
		t.Fatal(err)
	}
	j := s.Joins[0]
	if j.Kind != "LEFT" || j.Table.Name != "Customers" || j.On.String() != "((orders.customerid = customers.id) AND (customers.iscurrent = TRUE))" {
		t.Errorf("join %s %s on %s", j.Kind, j.Table.Name, j.On)
	}
	s, err = ParseKQL("Orders | lookup Customers on CustomerId | summarize sum(Amount)")
	if err != nil || s.Joins[0].On.String() != "(orders.customerid = customers.customerid)" {
		t.Errorf("lookup on one column: %v %v", s, err)
	}
}

func TestParseKQLRefuses(t *testing.T) {
	for _, q := range []string{
		"Orders | join (Customers) on CustomerId | summarize sum(Amount)", // innerunique by default
		"Orders | join kind=fullouter (Customers) on CustomerId | summarize sum(Amount)",
		"Orders | take 100 | summarize sum(Amount)",
		"Orders | extend Net = Amount - Tax | summarize sum(Net)",
		"Orders | summarize sum(Amount) | summarize count()",
		"Orders | summarize v = sum(Amount) by Region | where v > 10",
		"Orders | where Status has 'paid' | summarize sum(Amount)",
		"Orders | where Status =~ 'paid' | summarize sum(Amount)",
		"Orders | where Status !has 'paid' | summarize sum(Amount)",
		"Orders | where Props.kind == 'x' | summarize count()",
		"Orders | where bin(OrderDate, 1d) == datetime(2025-01-01) | summarize count()",
		"Orders | summarize sum(sum(Amount))",
		"Orders | summarize Region",
		"Orders | mv-expand Tags | summarize count()",
		"Orders | evaluate pivot(Region)",
		"union Orders, Returns | summarize count()",
		"print 1",
		"Orders(10) | summarize count()",
		"let T = Orders | where x == 1; T | summarize count()",
		"let f = (n:long) { Orders | take n }; f(3) | count",
		"Orders | where Note == h'secret' | count",
		"Orders | where x == 'open",
		"Orders | where x == datetime(yesterday) | count",
		"Orders | where Amount > 0 | summarize sum(Amount); Returns | count",
		"Orders | summarize percentile(Amount, 50)",
		"Orders | where Amount > 0",
		".show tables",
		"",
	} {
		s, err := ParseKQL(q)
		if err == nil && len(s.Items) > 0 {
			t.Errorf("%q: read as %+v", q, s)
			continue
		}
		if err != nil && !errors.Is(err, ErrUnsupported) {
			t.Errorf("%q: an error that isn't ErrUnsupported: %v", q, err)
		}
	}
}

func TestRenderKQL(t *testing.T) {
	cases := map[string]string{
		"SUM(amount)":                         "sum(amount)",
		"COUNT(*)":                            "count()",
		"COUNT(DISTINCT customer_id)":         "count_distinct(customer_id)",
		"COUNT(shipped_at)":                   "countif(isnotnull(shipped_at))",
		"AVG(CAST(rate AS DOUBLE PRECISION))": "avg(todouble(rate))",
	}
	for sql, want := range cases {
		s, err := Parse("SELECT " + sql + " FROM t")
		if err != nil {
			t.Fatal(err)
		}
		got, err := RenderKQL(s.Items[0].Expr, quoteKQL)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", sql, got, err, want)
		}
	}
	filters := map[string]string{
		"status <> 'cancelled'":           `status != "cancelled"`,
		"status = 'it''s' AND amount > 0": `status == "it's" and amount > 0`,
		"(a = 1 OR b = 2) AND c IS NULL":  `(a == 1 or b == 2) and isempty(c)`,
		"deleted_at IS NOT NULL":          `isnotempty(deleted_at)`,
		"region NOT IN ('x', 'y')":        `region !in ("x", "y")`,
		"amount BETWEEN 1 AND 5":          `amount between (1 .. 5)`,
		"is_current = TRUE":               `is_current == true`,
		"NOT (LOWER(status) = 'x')":       `not(tolower(status) == "x")`,
		"order_date >= DATE '2025-01-01'": `order_date >= datetime(2025-01-01)`,
	}
	for sql, want := range filters {
		s, err := Parse("SELECT 1 FROM t WHERE " + sql)
		if err != nil {
			t.Fatal(err)
		}
		got, err := RenderKQL(s.Where, quoteKQL)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", sql, got, err, want)
		}
	}
	for _, sql := range []string{"name LIKE 'a%'", "x = ?", "x = NULL"} {
		s, err := Parse("SELECT 1 FROM t WHERE " + sql)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := RenderKQL(s.Where, quoteKQL); err == nil {
			t.Errorf("%s: wrote %q", sql, got)
		}
	}
}

// TestKQLRoundTrip: a filter read from KQL and written back reads the same.
func TestKQLRoundTrip(t *testing.T) {
	for _, q := range []string{
		"T | where Status != 'Cancelled' and Amount > 0 | summarize sum(Amount)",
		"T | where (A == 1 or B == 2) and isempty(C) | summarize count()",
		"T | where Region !in ('x', 'y') and Amount between (1 .. 5) | summarize count()",
	} {
		s, err := ParseKQL(q)
		if err != nil {
			t.Fatal(err)
		}
		w, err := RenderKQL(s.Where, quoteKQL)
		if err != nil {
			t.Fatal(err)
		}
		again, err := ParseKQL("T | where " + w + " | summarize count()")
		if err != nil || again.Where.String() != s.Where.String() {
			t.Errorf("%q: wrote %q, read back %v %v", q, w, again, err)
		}
	}
}
