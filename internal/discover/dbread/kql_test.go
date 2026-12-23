// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package dbread

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/retailcal"
)

const kqlSchemaAnswer = `{"Databases":{"Sales":{"Name":"Sales","Tables":{
"Orders":{"Name":"Orders","OrderedColumns":[{"Name":"OrderId","Type":"System.Int64","CslType":"long"},{"Name":"OrderDate","Type":"System.DateTime","CslType":"datetime"},{"Name":"Status","Type":"System.String","CslType":"string"},{"Name":"Amount","Type":"System.Double","CslType":"real"},{"Name":"Props","Type":"System.Object","CslType":"dynamic"}]},
"Customers":{"Name":"Customers","OrderedColumns":[{"Name":"Id","CslType":"long"},{"Name":"IsCurrent","CslType":"bool"}]}},
"MaterializedViews":{"DailyRevenue":{"Name":"DailyRevenue","OrderedColumns":[{"Name":"Day","CslType":"datetime"},{"Name":"Revenue","CslType":"real"}]}}}}}`

func txt(s string) model.Value { return model.Value{Text: s} }

func TestKustoReader(t *testing.T) {
	var shown []string
	show := func(_ context.Context, cmd string) (*model.ResultTable, error) {
		if err := readonly.CheckKQLShow(cmd); err != nil {
			t.Fatalf("sent %q: %v", cmd, err)
		}
		shown = append(shown, cmd)
		switch cmd {
		case ".show database ['Sales'] schema as json":
			return &model.ResultTable{Columns: []string{"DatabaseSchema"}, Rows: [][]model.Value{{txt(kqlSchemaAnswer)}}}, nil
		case ".show functions":
			return &model.ResultTable{Columns: []string{"Name", "Parameters", "Body", "Folder", "DocString"}, Rows: [][]model.Value{
				{txt("NetRevenue"), txt("()"), txt("{\n Orders | where Status !in ('Cancelled', 'Returned') | summarize sum(Amount)\n}"), txt(""), txt("")},
				{txt("TopN"), txt("(n:long)"), txt("{ Orders | take n }"), txt(""), txt("")},
			}}, nil
		case ".show materialized-views":
			return &model.ResultTable{Columns: []string{"Name", "SourceTable", "Query"}, Rows: [][]model.Value{
				{txt("DailyRevenue"), txt("Orders"), txt("Orders | summarize Revenue = sum(Amount) by Day = bin(OrderDate, 1d)")},
			}}, nil
		case ".show queries":
			return nil, errors.New("forbidden: principal can't see other users' queries")
		}
		return nil, errors.New("unexpected")
	}
	var ran []string
	run := func(_ context.Context, q string) (*model.ResultTable, error) {
		if err := readonly.CheckKQL(q); err != nil {
			t.Fatalf("ran %q: %v", q, err)
		}
		ran = append(ran, q)
		n := 42.0
		return &model.ResultTable{Columns: []string{"countermark_n"}, Rows: [][]model.Value{{{Num: &n}}}}, nil
	}
	cat, err := Kusto("Sales", show)(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Tables) != 3 {
		t.Fatalf("tables %+v", cat.Tables)
	}
	o := cat.Table("Orders")
	if o == nil || o.Rows != 42 || len(o.Columns) != 5 || o.Columns[1].Kind != discover.KindDate || o.Columns[3].Kind != discover.KindNumber ||
		o.Columns[2].Kind != discover.KindText || o.Columns[4].Kind != discover.KindOther {
		t.Errorf("orders %+v", o)
	}
	if mv := cat.Table("DailyRevenue"); mv == nil || !mv.View {
		t.Errorf("materialized view %+v", mv)
	}
	if len(cat.Defs) != 2 || cat.Defs[0].Lang != "kql" || cat.Defs[0].SQL != "Orders | where Status !in ('Cancelled', 'Returned') | summarize sum(Amount)" ||
		cat.Defs[1].Kind != "view" {
		t.Errorf("defs %+v", cat.Defs)
	}
	unread := strings.Join(cat.Unread, "\n")
	if !strings.Contains(unread, "1 stored functions take parameters") || !strings.Contains(unread, ".show queries") {
		t.Errorf("unread %q", unread)
	}
	if len(ran) != 3 || ran[0] != "Customers | count | project countermark_n = Count" {
		t.Errorf("ran %v", ran)
	}
}

func TestKQLHistory(t *testing.T) {
	cols := []string{"ClientActivityId", "Text", "Database", "State", "Application"}
	row := func(text, db, state, app string) []model.Value {
		return []model.Value{txt("x"), txt(text), txt(db), txt(state), txt(app)}
	}
	sum := "Orders | where Status != 'Cancelled' | summarize revenue = sum(Amount) by bin(OrderDate, 1d)"
	tb := &model.ResultTable{Columns: cols, Rows: [][]model.Value{
		row(sum, "Sales", "Completed", "Kusto.Explorer"),
		row(sum, "Sales", "Completed", "Kusto.WebExplorer"),
		row("Orders | count", "Sales", "Completed", "Kusto.Explorer"),
		row("Orders | summarize v = sum(Amount)", "Sales", "Completed", "countermark"),
		row("Orders | summarize sum(Amount)", "Other", "Completed", "Kusto.Explorer"),
		row("Orders | summarize sum(Amount)", "Sales", "Failed", "Kusto.Explorer"),
		row(".show tables", "Sales", "Completed", "Kusto.Explorer"),
		row("Orders | where Status has 'x' | summarize sum(Amount)", "Sales", "Completed", "Kusto.Explorer"),
	}}
	defs := kqlHistory(tb, "Sales")
	if len(defs) != 3 || defs[0].SQL != sum || defs[0].Runs != 2 || defs[0].Lang != "kql" {
		t.Fatalf("history %+v", defs)
	}
	ps, skipped := KQLHistoryPatterns(tb, "Sales")
	if skipped != 1 || len(ps) != 2 {
		t.Fatalf("patterns %+v, skipped %d", ps, skipped)
	}
	p := ps[0]
	if p.Table != "Orders" || p.Agg != "SUM" || p.Arg != "Amount" || p.Alias != "revenue" || p.DateColumn != "OrderDate" || p.Bin != "1d" ||
		len(p.Filters) != 1 || p.Filters[0] != `Status != "Cancelled"` || p.Runs != 2 {
		t.Errorf("pattern %+v", p)
	}
	if ps[1].Agg != "COUNT" || ps[1].Arg != "" {
		t.Errorf("count pattern %+v", ps[1])
	}
}

func TestLogAnalyticsReader(t *testing.T) {
	meta := func(context.Context) (*Metadata, error) {
		return &Metadata{
			Tables: []MetaTable{{Name: "AppRequests", Columns: []MetaColumn{
				{Name: "TimeGenerated", Type: "datetime"}, {Name: "DurationMs", Type: "real"}, {Name: "Success", Type: "bool"}}}},
			Functions: []MetaFunction{{Name: "Failed", Body: "AppRequests | where Success == false | summarize count()"},
				{Name: "Slow", Body: "AppRequests | take 1", Parameters: "n:long"}},
		}, nil
	}
	run := func(_ context.Context, q string) (*model.ResultTable, error) {
		n := 9.0
		return &model.ResultTable{Rows: [][]model.Value{{{Num: &n}}}}, nil
	}
	cat, err := LogAnalytics(meta)(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	a := cat.Table("AppRequests")
	if a == nil || a.Rows != 9 || a.Columns[2].Kind != discover.KindBool || len(cat.Defs) != 1 || cat.Defs[0].Kind != "routine" {
		t.Errorf("catalog %+v", cat)
	}
	if u := strings.Join(cat.Unread, "\n"); !strings.Contains(u, "query history") || !strings.Contains(u, "1 saved functions take parameters") {
		t.Errorf("unread %q", u)
	}
}

func TestLogAnalyticsSkipsSystemColumns(t *testing.T) {
	meta := func(context.Context) (*Metadata, error) {
		return &Metadata{Tables: []MetaTable{{Name: "Sales_CL", Columns: []MetaColumn{
			{Name: "TenantId", Type: "string"}, {Name: "TimeGenerated", Type: "datetime"},
			{Name: "Amount", Type: "real"}, {Name: "Country", Type: "string"},
			{Name: "_BilledSize", Type: "real"}, {Name: "_IsBillable", Type: "string"},
			{Name: "_ResourceId", Type: "string"}, {Name: "_SubscriptionId", Type: "string"},
			{Name: "_TimeReceived", Type: "datetime"}, {Name: "Type", Type: "string"}}}}}, nil
	}
	run := func(_ context.Context, q string) (*model.ResultTable, error) {
		n := 3.0
		return &model.ResultTable{Rows: [][]model.Value{{{Num: &n}}}}, nil
	}
	cat, err := LogAnalytics(meta)(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range cat.Table("Sales_CL").Columns {
		got = append(got, c.Name)
	}
	if strings.Join(got, ",") != "TimeGenerated,Amount,Country" {
		t.Errorf("columns %v, want TimeGenerated, Amount and Country only", got)
	}
	for _, name := range []string{"_BilledSize", "_IsBillable", "_ResourceId", "_SubscriptionId", "_Anything", "TenantId", "Type"} {
		if !laSystemColumn(name) {
			t.Errorf("%s should be a system column", name)
		}
	}
	for _, name := range []string{"TimeGenerated", "Amount", "TypeCode", "Tenant"} {
		if laSystemColumn(name) {
			t.Errorf("%s isn't a system column", name)
		}
	}
}

func TestKQLProberQueries(t *testing.T) {
	var sent []string
	p := &KQLProber{Run: func(_ context.Context, q string) (*model.ResultTable, error) {
		if err := readonly.CheckKQL(q); err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		sent = append(sent, q)
		a, b := 10.0, 5.0
		return &model.ResultTable{Rows: [][]model.Value{{{Num: &a}, {Num: &b}, {Num: &b}, {Num: &b}}}}, nil
	}}
	orders := &discover.Table{Name: "Orders"}
	cust := &discover.Table{Name: "Customer List"}
	nn, err := p.NonNull(context.Background(), orders, []string{"Status"})
	if err != nil || nn["status"] != 0.5 {
		t.Errorf("non-null %v %v", nn, err)
	}
	if _, err := p.Distinct(context.Background(), orders, "Order Status", 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Unique(context.Background(), cust, []string{"Id"}, "is_current = TRUE"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Included(context.Background(), orders, []string{"CustomerId"}, cust, []string{"Id"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Orders | summarize countermark_n = count(), countermark_c0 = countif(isnotempty(Status))",
		"Orders | where isnotempty(['Order Status']) | summarize by countermark_d = ['Order Status'] | take 1001 | summarize countermark_n = count()",
		"['Customer List'] | where is_current == true | summarize countermark_k = count() by Id | where countermark_k > 1 | take 1 | summarize countermark_n = count()",
		"Orders | where isnotempty(CustomerId) | project countermark_k0 = tostring(CustomerId) | join kind=leftanti (['Customer List'] | project countermark_k0 = tostring(Id)) on countermark_k0 | take 1 | summarize countermark_n = count()",
	}
	for i, w := range want {
		if i >= len(sent) || sent[i] != w {
			t.Errorf("query %d:\n got %v\nwant %s", i, sent, w)
		}
	}
	if p.Queries != 4 {
		t.Errorf("counted %d", p.Queries)
	}
}

func TestKQLProberCalendar(t *testing.T) {
	var sent []string
	p := &KQLProber{Run: func(_ context.Context, q string) (*model.ResultTable, error) {
		if err := readonly.CheckKQL(q); err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		sent = append(sent, q)
		num := func(f float64) model.Value { return model.Value{Num: &f} }
		switch {
		case strings.Contains(q, "countermark_first"):
			return &model.ResultTable{Rows: [][]model.Value{{num(2025), num(1), {Text: "2024-06-30T00:00:00Z"}, {Text: "2024-07-27T00:00:00Z"}, num(28), num(28)}}}, nil
		case strings.Contains(q, "sort by countermark_day"):
			return &model.ResultTable{Rows: [][]model.Value{{{Text: "2026-07-01T00:00:00Z"}}}}, nil
		default:
			return &model.ResultTable{Rows: [][]model.Value{{num(3)}}}, nil
		}
	}}
	s := retailcal.Spec{Table: "ignored", Date: "Day", Year: "FiscalYear", Period: "FiscalPeriod"}
	rows, err := p.CalendarRows(context.Background(), &discover.Table{Name: "Retail Calendar"}, s)
	if err != nil || len(rows) != 1 || rows[0].Year != 2025 || rows[0].Period != 1 || rows[0].Days != 28 {
		t.Fatalf("rows %+v %v", rows, err)
	}
	n, first, err := p.Missing(context.Background(), &discover.Table{Name: "Orders"}, "OrderDate", retailcal.Spec{Table: "Retail Calendar", Date: "Day"}, 5)
	if err != nil || n != 3 || len(first) != 1 || first[0].Format("2006-01-02") != "2026-07-01" {
		t.Fatalf("missing %d %v %v", n, first, err)
	}
	want := []string{
		"['Retail Calendar'] | summarize countermark_first = min(startofday(Day)), countermark_last = max(startofday(Day)), countermark_n = count(), countermark_d = count_distinct(startofday(Day)) by countermark_y = FiscalYear, countermark_p = FiscalPeriod | sort by countermark_y asc, countermark_p asc | take 5001",
		"Orders | where isnotnull(OrderDate) | summarize by countermark_day = startofday(OrderDate) | where countermark_day !in ((['Retail Calendar'] | project startofday(Day))) | summarize countermark_n = count()",
		"Orders | where isnotnull(OrderDate) | summarize by countermark_day = startofday(OrderDate) | where countermark_day !in ((['Retail Calendar'] | project startofday(Day))) | sort by countermark_day asc | take 5",
	}
	if len(sent) != len(want) {
		t.Fatalf("sent %v", sent)
	}
	for i := range want {
		if sent[i] != want[i] {
			t.Errorf("query %d:\n got %s\nwant %s", i, sent[i], want[i])
		}
	}
	if p.Queries != 3 {
		t.Errorf("counted %d", p.Queries)
	}
}

// fakeKQLData answers the KQL prober's queries for one table of n rows
// where every column always has a value: every non-null count is n, a
// dimension has 4 values, and there are no duplicate or missing keys.
func fakeKQLData(t *testing.T, n float64, sent *[]string) func(context.Context, string) (*model.ResultTable, error) {
	return func(_ context.Context, q string) (*model.ResultTable, error) {
		if err := readonly.CheckKQL(q); err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		*sent = append(*sent, q)
		val := func(f float64) model.Value { return model.Value{Num: &f} }
		switch {
		case strings.Contains(q, "countermark_n = count(), countermark_c"):
			row := []model.Value{val(n)}
			for i := 0; strings.Contains(q, fmt.Sprintf("countermark_c%d =", i)); i++ {
				row = append(row, val(n))
			}
			return &model.ResultTable{Rows: [][]model.Value{row}}, nil
		case strings.Contains(q, "summarize by countermark_d"):
			return &model.ResultTable{Rows: [][]model.Value{{val(4)}}}, nil
		}
		return &model.ResultTable{Rows: [][]model.Value{{val(0)}}}, nil
	}
}

// TestKQLDiscoveryMixedCaseDate: a date column with capitals, like
// InvoiceDate, has values, so discovery proposes a measure on it. Before
// NonNull keyed its answer by lower-case name, discovery read InvoiceDate's
// share as 0 and declined the table.
func TestKQLDiscoveryMixedCaseDate(t *testing.T) {
	cat := &discover.Catalog{
		Tables: []discover.Table{{Name: "Sales", Rows: 1000, Columns: []discover.Column{
			{Name: "InvoiceNo", Type: "string", Kind: discover.KindText},
			{Name: "InvoiceDate", Type: "datetime", Kind: discover.KindDate},
			{Name: "Country", Type: "string", Kind: discover.KindText},
			{Name: "Amount", Type: "real", Kind: discover.KindNumber},
		}}},
		Defs: []discover.Def{{Kind: "routine", Lang: "kql", Name: "UKRevenue",
			SQL: `Sales | where Country == "United Kingdom" | summarize Revenue = sum(Amount) by bin(InvoiceDate, 1d)`}},
	}
	var sent []string
	p := &KQLProber{Run: fakeKQLData(t, 1000, &sent)}
	res, err := discover.Propose(context.Background(), cat, p, discover.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Declined {
		if strings.Contains(d.Why, "has no values") {
			t.Errorf("declined %s: %s", d.What, d.Why)
		}
	}
	found := false
	for _, pr := range res.Proposals {
		if pr.Table == "Sales" && pr.DateColumn == "InvoiceDate" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no proposal on Sales by InvoiceDate: %+v\ndeclined %+v\nqueries:\n%s", res.Proposals, res.Declined, strings.Join(sent, "\n"))
	}
}

// TestNonNullKeys: every prober keys NonNull by lower-case name, as
// discovery looks it up.
func TestNonNullKeys(t *testing.T) {
	var sent []string
	tb := &discover.Table{Name: "Sales"}
	kp := &KQLProber{Run: fakeKQLData(t, 10, &sent)}
	sp := &Prober{D: Of(sqlm.TSQL), Run: func(_ context.Context, q string) (*model.ResultTable, error) {
		a, b := 10.0, 10.0
		return &model.ResultTable{Rows: [][]model.Value{{{Num: &a}, {Num: &b}}}}, nil
	}}
	for name, p := range map[string]discover.Prober{"kql": kp, "sql": sp} {
		got, err := p.NonNull(context.Background(), tb, []string{"InvoiceDate"})
		if err != nil {
			t.Fatal(err)
		}
		if got["invoicedate"] != 1 || len(got) != 1 {
			t.Errorf("%s: %v, want invoicedate: 1", name, got)
		}
	}
}

// TestLogAnalyticsUncounted: in a workspace with more than laCountAll
// tables, a table no saved function names isn't counted, and says so, so
// discovery doesn't call it empty. Custom tables (_CL) are always counted.
func TestLogAnalyticsUncounted(t *testing.T) {
	cols := []MetaColumn{{Name: "TimeGenerated", Type: "datetime"}, {Name: "DurationMs", Type: "real"}}
	m := &Metadata{Functions: []MetaFunction{{Name: "Slow", Body: "AppRequests | where DurationMs > 1000 | summarize count()"}}}
	m.Tables = append(m.Tables, MetaTable{Name: "AppRequests", Columns: cols}, MetaTable{Name: "Sales_CL", Columns: cols})
	for i := 0; len(m.Tables) <= laCountAll; i++ {
		m.Tables = append(m.Tables, MetaTable{Name: fmt.Sprintf("Builtin%02d", i), Columns: cols})
	}
	var counted []string
	run := func(_ context.Context, q string) (*model.ResultTable, error) {
		counted = append(counted, strings.Fields(q)[0])
		n := 9.0
		return &model.ResultTable{Rows: [][]model.Value{{{Num: &n}}}}, nil
	}
	cat, err := LogAnalytics(func(context.Context) (*Metadata, error) { return m, nil })(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(counted, ",") != "AppRequests,Sales_CL" {
		t.Errorf("counted %v, want AppRequests and Sales_CL", counted)
	}
	for _, name := range []string{"AppRequests", "Sales_CL"} {
		if tb := cat.Table(name); tb == nil || tb.Rows != 9 || tb.Uncounted != "" {
			t.Errorf("%s: %+v", name, tb)
		}
	}
	b := cat.Table("Builtin00")
	if b == nil || b.Rows != 0 || !strings.Contains(b.Uncounted, "more than 50 tables") || !strings.Contains(b.Uncounted, "tables: Builtin00") {
		t.Fatalf("Builtin00: %+v", b)
	}
	if u := strings.Join(cat.Unread, "\n"); !strings.Contains(u, fmt.Sprintf("%d tables that no saved function names weren't counted", len(m.Tables)-2)) || !strings.Contains(u, "_CL") {
		t.Errorf("unread %q", u)
	}

	// Discovery says it wasn't counted, not that it has no rows.
	var sent []string
	res, err := discover.Propose(context.Background(), cat, &KQLProber{Run: fakeKQLData(t, 9, &sent)}, discover.Options{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range res.Declined {
		if strings.Contains(d.Why, "no rows") {
			t.Errorf("declined %s: %s", d.What, d.Why)
		}
		if d.What == "Builtin00" {
			found = strings.HasPrefix(d.Why, "It wasn't counted, so nothing is proposed on it: the workspace has more than 50 tables")
		}
	}
	if !found {
		t.Errorf("Builtin00 isn't declined as not counted: %+v", res.Declined)
	}
}
