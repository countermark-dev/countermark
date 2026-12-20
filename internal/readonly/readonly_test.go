// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package readonly

import (
	"errors"
	"testing"
)

func TestCheckLetsReadsThrough(t *testing.T) {
	for _, q := range []string{
		"SELECT SUM(amount) FROM sales WHERE year = 2026",
		"  select 1;",
		"WITH t AS (SELECT * FROM sales) SELECT COUNT(*) FROM t",
		"SHOW TABLES IN `main`.`sales`",
		"LIST @models/sales.yaml",
		"DESCRIBE TABLE EXTENDED `main`.`sales`.`orders` AS JSON",
		"EVALUATE ROW(\"v\", CALCULATE([Returns Rate], 'Date'[Year] = 2026))",
		"DEFINE MEASURE Sales[x] = 1 EVALUATE ROW(\"v\", [x])",
		// Write words inside strings, quoted names and comments are fine.
		"SELECT \"update\", [Delete], `insert` FROM t WHERE note = 'drop table; delete'",
		"SELECT 1 -- then DELETE everything\n",
		"SELECT /* DROP */ 1",
		"SELECT 'it''s; fine'",
		"EVALUATE 'Update Log' // DELETE",
		"SELECT updated_at, deleted FROM t",
	} {
		if err := Check(q); err != nil {
			t.Errorf("Check(%q) = %v, want nil", q, err)
		}
	}
}

func TestCheckRefusesWrites(t *testing.T) {
	for _, q := range []string{
		"DELETE FROM sales",
		"delete from sales",
		"UPDATE sales SET amount = 0",
		"INSERT INTO sales VALUES (1)",
		"MERGE INTO a USING b ON a.id = b.id WHEN MATCHED THEN DELETE",
		"DROP TABLE sales",
		"CREATE TABLE x AS SELECT 1",
		"ALTER TABLE sales ADD COLUMN x INT",
		"TRUNCATE TABLE sales",
		"GRANT SELECT ON sales TO role x",
		"CALL system.cleanup()",
		"WITH t AS (SELECT 1) INSERT INTO sales SELECT * FROM t",
		"SELECT 1; DELETE FROM sales",
		"SELECT 1; SELECT 2",
		"SELECT 1 /* never closed",
		"SELECT 'never closed",
		"COPY INTO sales FROM @stage",
		"",
		"   ",
		"USE ROLE accountadmin",
		"SET x = 1",
	} {
		err := Check(q)
		var e *Error
		if !errors.As(err, &e) {
			t.Errorf("Check(%q) = %v, want a refusal", q, err)
		}
	}
}

func FuzzCheck(f *testing.F) {
	for _, s := range []string{"SELECT 1", "DELETE FROM t", "SELECT 'a''b' -- x", "EVALUATE [x]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, q string) {
		_ = Check(q) // never panics
	})
}

func TestCheckSelectLetsSelectsThrough(t *testing.T) {
	for _, q := range []string{
		"SELECT SUM(amount) AS v FROM [dbo].[orders] WHERE [order_date] >= '2025-01-01'",
		"WITH t AS (SELECT * FROM sales) SELECT COUNT(*) FROM t",
		"SELECT \"into\", 'insert into' FROM t",
		"select 1;",
		`SELECT 'C:\path' AS p`,
	} {
		if err := CheckSelect(q); err != nil {
			t.Errorf("CheckSelect(%q) = %v, want nil", q, err)
		}
	}
}

func TestCheckSelectRefusesTheRest(t *testing.T) {
	for _, q := range []string{
		"SHOW TABLES",
		"DESCRIBE orders",
		"EVALUATE ROW(\"v\", 1)",
		"SELECT * INTO copy FROM orders",
		"WITH t AS (SELECT 1 AS a) SELECT a INTO x FROM t",
		"SELECT * FROM OPENROWSET('SQLNCLI', 'Server=x;', 'SELECT 1')",
		"SELECT setval('orders_id_seq', 1)",
		"SELECT pg_terminate_backend(42)",
		"SELECT 1; DELETE FROM orders",
		// Standard SQL has no backslash escape: the string ends at \' and
		// the DELETE is a second statement.
		`SELECT 'a\'; DELETE FROM orders; --'`,
		"UPDATE orders SET amount = 0",
		"",
	} {
		var e *Error
		if err := CheckSelect(q); !errors.As(err, &e) {
			t.Errorf("CheckSelect(%q) = %v, want *Error", q, err)
		}
	}
}

// FuzzCheckSelect checks the guard's promise: whatever it lets through,
// it refuses once a write is appended, and CheckSelect is never looser
// than Check.
func FuzzCheckSelect(f *testing.F) {
	for _, s := range []string{
		"SELECT 1", "WITH a AS (SELECT 1) SELECT * FROM a", "SELECT 'x;DROP' FROM t", "SELECT /* ; */ 1",
		"SELECT \"a;b\" FROM [t;u]", "select 1 -- ; delete", "SELECT 1;", "SELECT $$;$$",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, q string) {
		if CheckSelect(q) != nil {
			return
		}
		if err := Check(q); err != nil {
			t.Fatalf("CheckSelect let %q through but Check refused it: %v", q, err)
		}
		for _, w := range []string{"\n; DELETE FROM t", "\n; DROP TABLE t", "\n; UPDATE t SET a = 1"} {
			if CheckSelect(q+w) == nil {
				t.Fatalf("CheckSelect let %q through", q+w)
			}
		}
	})
}
