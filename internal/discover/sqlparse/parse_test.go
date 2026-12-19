// SPDX-License-Identifier: Apache-2.0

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
		"SELECT a::int FROM t",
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
