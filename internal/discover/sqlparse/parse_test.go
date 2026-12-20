// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlparse

import (
	"errors"
	"strings"
	"testing"
)

func TestParseReadsAnAggregateQuery(t *testing.T) {
	s, err := Parse(`SELECT c.segment, SUM(o.net_amount) AS revenue
FROM sales.orders o
LEFT JOIN sales.customers AS c ON o.customer_id = c.id
WHERE o.status <> 'cancelled' AND o.deleted_at IS NULL
GROUP BY c.segment
ORDER BY revenue DESC
LIMIT 10;`)
	if err != nil {
		t.Fatal(err)
	}
	if s.From.Name != "sales.orders" || s.From.Ref() != "o" {
		t.Errorf("from: %+v", s.From)
	}
	if len(s.Joins) != 1 || s.Joins[0].Kind != "LEFT" || s.Joins[0].Table.Name != "sales.customers" || s.Joins[0].On.String() != "(o.customer_id = c.id)" {
		t.Errorf("joins: %+v", s.Joins)
	}
	if got := s.Items[1].Expr.String(); got != "SUM(o.net_amount)" || s.Items[1].Alias != "revenue" {
		t.Errorf("item: %s %s", got, s.Items[1].Alias)
	}
	conj := Conjuncts(s.Where)
	if len(conj) != 2 || conj[0].String() != "(o.status <> 'cancelled')" || conj[1].String() != "o.deleted_at IS NULL" {
		t.Errorf("where: %v", conj)
	}
	if len(s.GroupBy) != 1 || s.GroupBy[0].String() != "c.segment" {
		t.Errorf("group by: %v", s.GroupBy)
	}
}

func TestParseNormalizesSpellings(t *testing.T) {
	a, err := Parse(`select sum([Amount]) from [dbo].[Orders] where [Status] != 'x'`)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse(`SELECT SUM("amount") FROM "dbo"."Orders" WHERE "status" <> 'x'`)
	if err != nil {
		t.Fatal(err)
	}
	if a.Items[0].Expr.String() != b.Items[0].Expr.String() || a.Where.String() != b.Where.String() {
		t.Errorf("%s / %s, %s / %s", a.Items[0].Expr, b.Items[0].Expr, a.Where, b.Where)
	}
}

func TestParseDialects(t *testing.T) {
	for _, q := range []string{
		"SELECT TOP (5) region, COUNT_BIG(*) FROM dbo.orders GROUP BY region",
		"SELECT TOP 5 region FROM dbo.orders",
		"SELECT SUM(amount) FROM `proj.ds.orders` WHERE order_date >= DATE '2025-01-01'",
		"SELECT SUM(amount) FROM orders WHERE region = $1 AND channel = @p2 AND x = ? AND y = :name",
		"SELECT SUM(CASE WHEN status = 'paid' THEN amount ELSE 0 END) FROM orders",
		"SELECT COUNT(DISTINCT customer_id) FROM orders",
		"SELECT CAST(SUM(amount) AS DECIMAL(18,2)) FROM orders",
		"SELECT SUM(amount) / NULLIF(COUNT(*), 0) FROM orders",
		"SELECT a FROM t WHERE b IN ('x', 'y') AND c NOT BETWEEN 1 AND 2 AND d NOT LIKE 'z%'",
		"SELECT a FROM t ORDER BY a OFFSET 10 ROWS FETCH NEXT 5 ROWS ONLY",
		"SELECT SUM(amount) FROM orders o, customers c WHERE o.cid = c.id",
		"SELECT x FROM t -- comment\n /* block */ WHERE y = 1",
		"SELECT \"Größe\", SUM(\"order\") FROM \"Ünïcode\".\"select\" GROUP BY \"Größe\"",
	} {
		if _, err := Parse(q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// Every one of these must be refused as unsupported, never half read.
func TestParseRefusesWhatItCantReadWithCertainty(t *testing.T) {
	for _, q := range []string{
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"SELECT a FROM t UNION SELECT a FROM u",
		"SELECT a FROM (SELECT a FROM t) s",
		"SELECT a FROM t WHERE b IN (SELECT b FROM u)",
		"SELECT SUM(a) OVER (PARTITION BY b) FROM t",
		"SELECT a INTO new_t FROM t",
		"SELECT a FROM (t JOIN (u JOIN v ON u.a = v.a) ON t.a = u.a)",
		"SELECT a FROM t WHERE b = 'it\\'s'",
		"SELECT a FROM t JOIN u USING (id)",
		"SELECT a FROM t NATURAL JOIN u",
		"SELECT a FROM t CROSS APPLY f(t.x)",
		"SELECT SUM(SUM(a)) FROM t",
		"SELECT a FROM t; DROP TABLE t",
		"SELECT myfunc(a) FROM t",
		"SELECT a FROM t GROUP BY ROLLUP(a)",
		"SELECT EXTRACT(YEAR FROM d) FROM t",
		"SELECT a FROM t WITH (NOLOCK)",
		"SELECT t.* FROM t",
		"SELECT a FROM generate_series(1, 3)",
		"SELECT @@version FROM t",
		"SELECT a FROM t WHERE",
		"SELECT 'open",
		"SELECT /* open",
		"",
		"DELETE FROM t",
		"SELECT a FROM t QUALIFY x = 1",
	} {
		_, err := Parse(q)
		if err == nil || !errors.Is(err, ErrUnsupported) {
			t.Errorf("%q: %v", q, err)
		}
	}
}

func TestParseRefusesDeepNesting(t *testing.T) {
	q := "SELECT " + strings.Repeat("(", 500) + "1" + strings.Repeat(")", 500) + " FROM t"
	if _, err := Parse(q); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestViewBody(t *testing.T) {
	for def, want := range map[string]string{
		"CREATE VIEW dbo.v AS SELECT 1 AS a FROM t":              "SELECT 1 AS a FROM t",
		"create or alter view [dbo].[v] (a) as\nselect a from t": "select a from t",
		" SELECT a FROM t": " SELECT a FROM t",
		"CREATE VIEW v WITH SCHEMABINDING AS SELECT a FROM dbo.t": "SELECT a FROM dbo.t",
	} {
		got, ok := ViewBody(def)
		if !ok || got != want {
			t.Errorf("%q: %q %v", def, got, ok)
		}
	}
	if _, ok := ViewBody("ALTER TABLE t ADD c int"); ok {
		t.Error("read a non-view")
	}
}

func TestStatements(t *testing.T) {
	sel, skipped := Statements(`BEGIN
  SET NOCOUNT ON;
  SELECT SUM(amount) FROM orders WHERE status = 'a;b';
  UPDATE x SET y = 1;
  RETURN (SELECT COUNT(*) FROM orders)
END`)
	if len(sel) != 2 || skipped != 2 {
		t.Fatalf("%q %d", sel, skipped)
	}
	if sel[1] != "SELECT COUNT(*) FROM orders" {
		t.Errorf("%q", sel[1])
	}
}

// TestParsePostgresViewDefinitions reads view definitions as Postgres
// stores them in pg_views: casts written ::type, joins in parentheses,
// every condition in parentheses and columns named by their table.
func TestParsePostgresViewDefinitions(t *testing.T) {
	for in, want := range map[string]string{
		" SELECT sum(orders.amount) AS revenue\n   FROM shop.orders\n  WHERE (orders.deleted_at IS NULL);":                                                      `SUM("amount") where "deleted_at" IS NULL`,
		" SELECT sum(o.amount) AS revenue\n   FROM (shop.orders o\n     JOIN shop.order_lines l ON ((l.order_id = o.id)));":                                     `SUM("amount") join shop.order_lines`,
		" SELECT sum(orders.net_amount) AS revenue\n   FROM shop.orders\n  WHERE (orders.status <> 'cancelled'::text);":                                         `SUM("net_amount") where "status" <> 'cancelled'`,
		" SELECT sum(\nCASE\n    WHEN (orders.status = 'paid'::text) THEN orders.amount\n    ELSE NULL::numeric\nEND) AS paid\n   FROM shop.orders;":            `SUM(CASE WHEN "status" = 'paid' THEN "amount" ELSE NULL END)`,
		" SELECT sum(orders.amount) AS r\n   FROM shop.orders\n  WHERE ((orders.order_date >= '2024-01-01'::date) AND ((orders.region)::text = 'EMEA'::text));": `SUM("amount") where "order_date" >= DATE '2024-01-01' AND CAST("region" AS TEXT) = 'EMEA'`,
		" SELECT sum(((a.x)::numeric(12,2))) AS s\n   FROM ((shop.a\n     JOIN shop.b ON ((b.id = a.b_id)))\n     LEFT JOIN shop.c ON ((c.id = a.c_id)));":      `SUM(CAST("x" AS NUMERIC(12,2))) join shop.b join shop.c`,
	} {
		s, err := Parse(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		got := Render(s.Items[0].Expr, ansi)
		if s.Where != nil {
			got += " where " + Render(s.Where, ansi)
		}
		for _, j := range s.Joins {
			got += " join " + j.Table.Name
		}
		if got != want {
			t.Errorf("%q:\n got %s\nwant %s", in, got, want)
		}
	}
}

func ansi(n string) string { return `"` + strings.ReplaceAll(n, `"`, `""`) + `"` }

// TestDateTruncOnlyGroups: date_trunc is read where it groups rows, as in
// a Postgres monthly report or view, and nowhere it could change which
// rows count or what's added up.
func TestDateTruncOnlyGroups(t *testing.T) {
	for _, q := range []string{
		"SELECT date_trunc('month', rental_date) AS month, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-05-01' GROUP BY date_trunc('month', rental_date) ORDER BY month",
		" SELECT date_trunc('month'::text, rental.return_date) AS month,\n    count(*) AS rentals\n   FROM rental\n  WHERE (rental.return_date >= '2022-01-01'::date)\n  GROUP BY (date_trunc('month'::text, rental.return_date));",
	} {
		s, err := Parse(q)
		if err != nil {
			t.Errorf("%q: %v", q, err)
			continue
		}
		if len(s.Items) != 2 {
			t.Errorf("%q: %d items", q, len(s.Items))
		}
	}
	for _, q := range []string{
		"SELECT COUNT(*) FROM rental WHERE date_trunc('month', rental_date) = '2022-05-01'",
		"SELECT COUNT(DISTINCT date_trunc('day', rental_date)) FROM rental",
		"SELECT SUM(CASE WHEN date_trunc('month', d) = '2022-05-01' THEN amount END) FROM t",
		"SELECT COUNT(*) FROM t JOIN u ON date_trunc('day', t.d) = u.d",
		"SELECT month, COUNT(*) FROM t GROUP BY month HAVING date_trunc('month', MAX(d)) = '2022-05-01'",
	} {
		if _, err := Parse(q); err == nil || !errors.Is(err, ErrUnsupported) {
			t.Errorf("%q: %v, want it refused", q, err)
		}
	}
}

// TestParseDateParts: date part functions are read only by ParseDateParts,
// and only in WHERE.
func TestParseDateParts(t *testing.T) {
	where := []string{
		"SELECT SUM(amount) FROM t WHERE YEAR(d) = 2025 AND MONTH(d) = 3",
		"SELECT SUM(amount) FROM t WHERE DATEPART(quarter, d) = 2",
		"SELECT SUM(amount) FROM t WHERE date_part('year', d) = 2025",
	}
	for _, q := range where {
		if _, err := ParseDateParts(q); err != nil {
			t.Errorf("%q: %v", q, err)
		}
		if _, err := Parse(q); !errors.Is(err, ErrUnsupported) {
			t.Errorf("Parse(%q): %v, want it refused", q, err)
		}
	}
	for _, q := range []string{
		"SELECT YEAR(d), SUM(amount) FROM t GROUP BY YEAR(d)",
		"SELECT SUM(YEAR(d)) FROM t",
		"SELECT COUNT(*) FROM t JOIN u ON YEAR(t.d) = u.y",
		"SELECT y, COUNT(*) FROM t GROUP BY y HAVING MAX(MONTH(d)) = 3",
	} {
		if _, err := ParseDateParts(q); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%q: %v, want it refused", q, err)
		}
	}
}
