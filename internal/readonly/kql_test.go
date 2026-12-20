// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package readonly

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckKQLAllowsReads(t *testing.T) {
	for _, q := range []string{
		"Orders | where OrderDate >= datetime(2025-01-01) and OrderDate < datetime(2025-04-01) | summarize v = sum(Amount)",
		"Orders | summarize v = sum(Amount) by k = Region | sort by v desc nulls last, k asc | take 3",
		"  \n// a comment first\nOrders | count",
		"let a = toscalar(Orders | summarize todouble(sum(Amount))); let b = toscalar(Orders | summarize todouble(count())); print v = iff(b == 0, real(null), (a - b) / b)",
		"Orders | lookup kind=leftouter (Customers | project CustomerId, Segment) on $left.CustomerId == $right.CustomerId | summarize v = sum(Amount) by Segment",
		"database('Sales').Orders | summarize count()",
		"['Order Lines'] | summarize v = sum(['Net Amount'])",
		"Orders | evaluate pivot(Region, sum(Amount))",
		"Orders | evaluate hint.distribution = per_node bag_unpack(Props)",
		"Orders | evaluate autocluster()",
		"Orders | summarize v = sum(Amount);",
		"let f = () { let x = 1; Orders | take x }; f()",
		// Refused words inside strings and comments, and as members, are fine.
		"Orders | where Note == '.drop table Orders; .set x <| y' | count",
		"Orders | where Note == \"evaluate http_request('x')\" | count // evaluate python()",
		"Orders | where Note == @'externaldata \\' | count",
		"Orders | where Note has h'cluster(\"x\")' | count",
		"Orders | where Note == ```\n.drop table Orders\n``` | count",
		"Orders | where Customer == 'Zoë' | count",
		"Orders | extend c = $left.cluster | count",
		"Orders | project ['set'], ['evaluate'] | count",
		"Orders | where x == \"a\\\"b\" | count",
		"Orders | where Amount between (1 .. 5) | count",
	} {
		if err := CheckKQL(q); err != nil {
			t.Errorf("CheckKQL(%q) = %v, want nil", q, err)
		}
	}
}

func TestCheckKQLRefuses(t *testing.T) {
	cases := map[string]string{
		// Control commands, however they are dressed up.
		".drop table Orders":                                           "control command",
		"   .drop table Orders":                                        "control command",
		"\n\t.set-or-append Orders <| print 1":                         "control command",
		"// harmless\n.delete table Orders records <| Orders":          "control command",
		"// one\n// two\n  .alter table Orders policy retention @'{}'": "control command",
		".show tables": "control command",
		".ingest into table Orders (h'https://x/y.csv')":     "control command",
		".ingest inline into table Orders <| 1,2":            "control command",
		".append Orders <| print 1":                          "control command",
		".set Orders <| print 1":                             "control command",
		"Orders | count; .drop table Orders":                 "control command",
		"Orders | count\n;\n.purge table Orders":             "control command",
		"Orders | where x == toscalar(.show tables) | count": "control command",
		// Set and other statements.
		"set notruncation; Orders | count":                      "set statement",
		"set request_readonly = false; Orders | count":          "set statement",
		"SET notruncation; Orders | count":                      "set statement",
		"declare query_parameters(n:long); Orders | take n":     "declare statement",
		"alias database x = cluster('y').database('z'); Orders": "alias statement",
		"restrict access to (Orders); Orders | count":           "restrict statement",
		// More than one query, or none.
		"Orders | count; Customers | count": "more than one query",
		"Orders | count;\nOrders | count;":  "more than one query",
		"let x = 1;":                        "no query",
		"":                                  "no query",
		"   // only a comment":              "no query",
		";;":                                "no query",
		// Plugins that reach outside, and any not on the list.
		"evaluate http_request('https://example.com')":                                                   "http_request",
		"evaluate http_request_post('https://example.com', dynamic({}), 'x')":                            "http_request_post",
		"evaluate sql_request('Server=x', 'select 1')":                                                   "sql_request",
		"evaluate cosmosdb_sql_request('x', 'select 1')":                                                 "cosmosdb_sql_request",
		"evaluate mysql_request('x', 'select 1')":                                                        "mysql_request",
		"evaluate postgresql_request('x', 'select 1')":                                                   "postgresql_request",
		"evaluate azure_digital_twins_query_request('x', 'y')":                                           "azure_digital_twins_query_request",
		"Orders | evaluate python(typeof(*), 'result = df')":                                             "python",
		"Orders | evaluate r(typeof(*), 'result <- df')":                                                 "plugin r",
		"Orders | evaluate ai_chat_completion_prompt('x', 'y')":                                          "ai_chat_completion_prompt",
		"Orders | evaluate ai_embeddings(Text, 'x')":                                                     "ai_embeddings",
		"evaluate infer_storage_schema(dynamic({}))":                                                     "infer_storage_schema",
		"Orders | evaluate some_new_plugin()":                                                            "some_new_plugin",
		"Orders | EVALUATE http_request('x')":                                                            "http_request",
		"Orders | evaluate hint.distribution = single http_request('x')":                                 "http_request",
		"Orders | evaluate hint.pass_filters = true hint.distribution = per_node python(typeof(*), 'x')": "python",
		"Orders | evaluate ['http_request']('x')":                                                        "evaluate without a plugin",
		"Orders | evaluate": "evaluate without a plugin",
		// Lets that hide a refused call.
		"let x = evaluate http_request('https://example.com'); x":                  "http_request",
		"let f = () { evaluate sql_request('x', 'y') }; f()":                       "sql_request",
		"let t = externaldata(a:string) [h@'https://x/y.csv']; t | count":          "externaldata",
		"let t = materialize(Orders | evaluate python(typeof(*), 'x')); t | count": "python",
		// External data and other clusters.
		"externaldata (a:string) ['https://example.com/x.csv'] | count": "externaldata",
		"EXTERNALDATA (a:string) ['https://example.com/x.csv'] | count": "externaldata",
		"external_table('x') | count":                                   "external table",
		"cluster('other').database('db').Orders | count":                "another cluster",
		// Unicode tricks: look-alike letters and invisible characters.
		"\uff0edrop table Orders":                  "ASCII",
		"\u200b.drop table Orders":                 "ASCII",
		"\ufeff.drop table Orders":                 "ASCII",
		"Orders | \u0435valuate http_request('x')": "ASCII",
		"Orders | count \u2028 .drop table Orders": "ASCII",
		"Orders\x00 | count":                       "control character",
		// Strings that aren't closed can hide anything after them.
		"Orders | where x == 'open":               "isn't closed",
		"Orders | where x == \"open\n.drop table": "isn't closed",
		"Orders | where x == ```open":             "isn't closed",
		"Orders | project ['open":                 "isn't closed",
	}
	for q, want := range cases {
		err := CheckKQL(q)
		var e *Error
		if !errors.As(err, &e) {
			t.Errorf("CheckKQL(%q) = %v, want a refusal", q, err)
			continue
		}
		if !strings.Contains(e.Error(), want) {
			t.Errorf("CheckKQL(%q) = %q, want it to say %q", q, e.Error(), want)
		}
	}
}

func TestCheckKQLShowAllowsOnlyItsOwnCommands(t *testing.T) {
	for _, c := range []string{".show tables", ".show functions", ".show materialized-views", ".show queries",
		".show database ['Sales'] schema as json", ".show database ['Sales DB-2.x_y'] schema as json"} {
		if err := CheckKQLShow(c); err != nil {
			t.Errorf("CheckKQLShow(%q) = %v", c, err)
		}
	}
	for _, c := range []string{
		".show tables | where TableName == 'x'", ".show  tables", ".SHOW TABLES", " .show tables", ".show tables\n",
		".show database principals", ".show database ['Sales'] schema as csl script",
		".show database ['Sales'] schema as json with (ShowObfuscatedStrings = true)",
		".show database ['a']'] schema as json", ".show database ['a'];.drop table x;['b'] schema as json",
		".show database Sales schema as json", ".drop table Orders", "Orders | count", "",
		".show tables; .drop table Orders",
	} {
		if err := CheckKQLShow(c); err == nil {
			t.Errorf("CheckKQLShow(%q) allowed it", c)
		}
	}
	if got, err := KQLSchemaCommand("Sales"); err != nil || got != ".show database ['Sales'] schema as json" || CheckKQLShow(got) != nil {
		t.Errorf("KQLSchemaCommand(Sales) = %q, %v", got, err)
	}
	for _, bad := range []string{"", "a'b", "a]b", "Sales\n.drop", "Säles", strings.Repeat("a", 261)} {
		if _, err := KQLSchemaCommand(bad); err == nil {
			t.Errorf("KQLSchemaCommand(%q) wrote a command", bad)
		}
	}
}
