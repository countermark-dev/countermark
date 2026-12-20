// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package discover

import "testing"

func TestSnake(t *testing.T) {
	for in, want := range map[string]string{
		"customer_email": "customer_email",
		"CustomerEmail":  "customer_email",
		"Customer Email": "customer_email",
		"IPAddress":      "ip_address",
		"DeletedAt":      "deleted_at",
		"IsCurrent":      "is_current",
		"Phone2":         "phone2",
		"amount":         "amount",
	} {
		if got := snake(in); got != want {
			t.Errorf("snake(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestToKQL(t *testing.T) {
	quote := func(s string) string {
		if s == "Unit Price" {
			return "['Unit Price']"
		}
		return s
	}
	res := &Result{Proposals: []Proposal{
		{Name: "net", Table: "Sales", Expr: "SUM(amount)", Filter: "status NOT IN ('Cancelled', 'Returned') AND amount > 0",
			Joins:        []Join{{Table: "Customers", Filter: "is_current = TRUE"}},
			Alternatives: []Alt{{Label: "all", Expr: "SUM(amount)", Filter: ""}, {Label: "paid", Filter: "status = 'Paid'"}}},
		{Name: "price", Table: "Order Lines", Expr: `AVG("Unit Price")`},
		{Name: "pattern", Table: "Sales", Expr: "SUM(amount)", Filter: "name LIKE 'a%'"},
	}}
	ToKQL(res, quote)
	if len(res.Proposals) != 2 || len(res.Declined) != 1 {
		t.Fatalf("%+v", res)
	}
	p := res.Proposals[0]
	if p.Expr != "sum(amount)" || p.Filter != `status !in ("Cancelled", "Returned") and amount > 0` || p.Joins[0].Filter != "is_current == true" ||
		p.Alternatives[0].Expr != "sum(amount)" || p.Alternatives[1].Filter != `status == "Paid"` {
		t.Errorf("%+v", p)
	}
	if e := res.Proposals[1].Expr; e != "avg(['Unit Price'])" {
		t.Errorf("quoted %s", e)
	}
}
