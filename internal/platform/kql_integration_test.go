// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/kusto"
	"github.com/countermark-dev/countermark/internal/kusto/kustotest"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/score"
)

// kustoDB is the database the Kusto emulator starts with.
const kustoDB = "NetDefaultDB"

// noToken signs in to nothing: the Kusto emulator has no sign-in.
type noToken struct{}

func (noToken) Token(context.Context, string) (string, error) { return "", nil }

// kustoHarness sends what Countermark never sends, to set up the emulator:
// control commands to create tables and functions and load rows, and
// queries that stand in for the ones people ran. It talks to the emulator
// directly, outside the product and its guard.
type kustoHarness struct {
	t        *testing.T
	endpoint string
}

func (h kustoHarness) post(path, csl, app string) ([]byte, error) {
	b, _ := json.Marshal(map[string]any{"db": kustoDB, "csl": csl, "properties": map[string]any{"Options": map[string]any{"request_app_name": app}}})
	req, err := http.NewRequest(http.MethodPost, h.endpoint+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-ms-app", app)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		return body, fmt.Errorf("%d %s", res.StatusCode, body)
	}
	return body, nil
}

// mgmt sends a control command, and fails the test if it fails.
func (h kustoHarness) mgmt(cmd string) {
	h.t.Helper()
	if _, err := h.post("/v1/rest/mgmt", cmd, "countermark-test-harness"); err != nil {
		h.t.Fatalf("%.120s: %v", cmd, err)
	}
}

// wait waits for the emulator to answer, up to three minutes.
func (h kustoHarness) wait() {
	h.t.Helper()
	var err error
	for i := 0; i < 90; i++ {
		if _, err = h.post("/v1/rest/mgmt", ".show cluster", "countermark-test-harness"); err == nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
	h.t.Fatalf("the Kusto emulator didn't answer: %v", err)
}

// load creates orders, customers, a stored function, a materialized view
// and some history.
func (h kustoHarness) load() {
	h.mgmt(".drop table orders ifexists")
	h.mgmt(".create table orders (id:long, order_date:datetime, region:string, channel:string, amount:real, customer_id:long)")
	rows := testOrders()
	for i := 0; i < len(rows); i += 200 {
		var b strings.Builder
		for _, r := range rows[i:min(i+200, len(rows))] {
			fmt.Fprintf(&b, "%d,%s,%s,%s,%.2f,%d\n", r.ID, r.Date.Format("2006-01-02"), r.Region, r.Channel, r.Amount, 1+r.ID%25)
		}
		h.mgmt(".ingest inline into table orders <|\n" + b.String())
	}
	h.mgmt(".drop table customers ifexists")
	h.mgmt(".create table customers (id:long, segment:string)")
	var b strings.Builder
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&b, "%d,%s\n", i, []string{"Retail", "Wholesale", "Online"}[i%3])
	}
	h.mgmt(".ingest inline into table customers <|\n" + b.String())
	h.mgmt(`.create-or-alter function with (folder = "finance") WebRevenue() { orders | where channel == "Web" | summarize revenue = sum(amount) by bin(order_date, 1d) }`)
	h.mgmt(`.create-or-alter function ByCustomer(n:long) { orders | take n }`)
}

func TestKQLIntegration(t *testing.T) {
	endpoint := os.Getenv("COUNTERMARK_TEST_KUSTO")
	if endpoint == "" {
		t.Skip("COUNTERMARK_TEST_KUSTO isn't set")
	}
	h := kustoHarness{t: t, endpoint: strings.TrimRight(endpoint, "/")}
	h.wait()
	h.load()
	// A materialized view, where the emulator has them.
	mv := true
	if _, err := h.post("/v1/rest/mgmt", `.create-or-alter materialized-view WebDaily on table orders { orders | where channel == "Web" | summarize revenue = sum(amount) by region, bin(order_date, 1d) }`, "countermark-test-harness"); err != nil {
		mv = false
		t.Logf("the emulator made no materialized view: %v", err)
	}
	// History: queries people ran, sent as another application.
	for i := 0; i < 3; i++ {
		for _, q := range []string{
			`orders | where channel == "Web" | summarize revenue = sum(amount) by region`,
			`orders | where channel == "Web" and order_date >= datetime(2025-01-01) | summarize revenue = sum(amount)`,
		} {
			if _, err := h.post("/v2/rest/query", q, "Kusto.Explorer"); err != nil {
				t.Fatal(err)
			}
		}
	}

	KQLEnv.Tokens = noToken{}
	t.Cleanup(func() { KQLEnv.Tokens, KQLEnv.LogAnalyticsEndpoint = nil, "" })
	base := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  kql:
    cluster: ` + h.endpoint + `
    database: ` + kustoDB + `
`
	t.Run("measures", func(t *testing.T) { checkSQLSource(t, base+kqlTestMeasures()) })
	t.Run("definitions", func(t *testing.T) { checkSQLDefinitions(t, base+kqlDefinitionMeasures()) })
	t.Run("table mode", func(t *testing.T) { checkSQLTables(t, base) })
	t.Run("retail calendar", func(t *testing.T) { checkKQLCalendar(t, h, base) })

	// gen --from-history reads .show queries. The emulator keeps little
	// query history (in CI it kept one of the queries above), so this
	// checks that reading it works and that every statement read is a pick
	// or left out with a reason. TestKQLHistory, on a fake server, covers
	// the picks.
	t.Run("history", func(t *testing.T) {
		c, err := openData(context.Background(), parseConfig(t, base+kqlTestMeasures()), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		if c.History == nil {
			t.Fatal("no history on KQL")
		}
		r, err := c.History.Source.Read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		p := history.PlanFor(r, c.History.Measures)
		t.Logf("history: %d statements, dropped %v, unread %v, picks %+v", r.Statements, p.Dropped, r.Unread, p.Picks)
		dropped := 0
		for _, n := range p.Dropped {
			dropped += n
		}
		if p.Matched+dropped < r.Statements {
			t.Errorf("%d statements read, but only %d picked and %d left out", r.Statements, p.Matched, dropped)
		}
	})

	t.Run("discovery", func(t *testing.T) {
		// A table with capitals in its names, like InvoiceDate in the
		// Online Retail data: its date column has values, so it gets a
		// proposal and isn't declined.
		h.mgmt(".drop table RetailSales ifexists")
		h.mgmt(".create table RetailSales (InvoiceNo:string, InvoiceDate:datetime, Country:string, Amount:real)")
		t.Cleanup(func() {
			h.mgmt(".drop function UKSales ifexists")
			h.mgmt(".drop table RetailSales ifexists")
		})
		var rb strings.Builder
		for i := 0; i < 120; i++ {
			fmt.Fprintf(&rb, "INV%d,%s,%s,%.2f\n", i, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("2006-01-02"),
				[]string{"United Kingdom", "France", "Germany"}[i%3], 10+float64(i%7))
		}
		h.mgmt(".ingest inline into table RetailSales <|\n" + rb.String())
		h.mgmt(`.create-or-alter function UKSales() { RetailSales | where Country == "United Kingdom" | summarize sales = sum(Amount) by bin(InvoiceDate, 1d) }`)

		c, err := openData(context.Background(), parseConfig(t, base), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		d := c.Discovery
		cat, err := d.Read(context.Background(), d.Run)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("read %d tables, %d definitions; unread: %v", len(cat.Tables), len(cat.Defs), cat.Unread)
		for _, def := range cat.Defs {
			t.Logf("%s %s (%d runs): %.140s", def.Kind, def.Name, def.Runs, def.SQL)
		}
		pr := d.Prober()
		res, err := discover.Propose(context.Background(), cat, pr, discover.Options{})
		if err != nil {
			t.Fatal(err)
		}
		d.Finish(res)
		var found bool
		for _, p := range res.Proposals {
			t.Logf("%s | expr %s | filter %s | grade %s | %s", p.Name, p.Expr, p.Filter, p.Grade, discover.EvidenceText(p.Evidence))
			if p.Expr == "sum(amount)" && p.Filter == `channel == "Web"` && p.Grade == "B" {
				found = true
			}
		}
		for _, dcl := range res.Declined {
			t.Logf("declined %s: %s", dcl.What, dcl.Why)
		}
		t.Logf("parsed %d, skipped %d %v, %d probe queries, materialized view made: %v", res.Parsed, res.Skipped, res.Why, pr.(*dbread.KQLProber).Queries, mv)
		if !found {
			t.Fatalf("no revenue for the Web channel: %+v", res.Proposals)
		}
		retail := false
		for _, p := range res.Proposals {
			if p.Table == "RetailSales" && p.DateColumn == "InvoiceDate" {
				retail = true
			}
		}
		for _, dcl := range res.Declined {
			if dcl.What == "RetailSales" {
				t.Errorf("declined RetailSales: %s", dcl.Why)
			}
		}
		if !retail {
			t.Errorf("no proposal on RetailSales by InvoiceDate: %+v", res.Proposals)
		}
		// Discovery sent only queries the guard allows and .show commands
		// on its list: the emulator saw nothing else from Countermark.
	})

	t.Run("read only", func(t *testing.T) {
		c := &kusto.Client{Kind: kusto.KindKusto, Cluster: h.endpoint, Database: kustoDB, Tokens: noToken{}}
		for _, q := range []string{".drop table orders", ".set-or-append orders <| orders | take 1", "orders | count; .drop table orders",
			"evaluate sql_request('Server=x', 'select 1')", `.show database ['` + kustoDB + `'] principals`} {
			if _, err := c.Query(context.Background(), q); err == nil {
				t.Fatalf("%s ran", q)
			}
		}
		// Kusto refuses a write sent with request_readonly, as Countermark
		// sends every request: this one goes straight to the emulator.
		b, _ := json.Marshal(map[string]any{"db": kustoDB, "csl": ".create table countermark_should_not_exist (a:long)",
			"properties": map[string]any{"Options": map[string]any{"request_readonly": true}}})
		res, err := http.Post(h.endpoint+"/v1/rest/mgmt", "application/json", bytes.NewReader(b))
		if err == nil {
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			t.Logf("a control command with request_readonly: HTTP %d %.200s", res.StatusCode, body)
			if res.StatusCode == http.StatusOK {
				t.Errorf("the emulator ran a control command sent with request_readonly")
			}
		}
		r, err := c.Query(context.Background(), "orders | count")
		if err != nil || len(r.Rows) != 1 || r.Rows[0][0].Num == nil || *r.Rows[0][0].Num != 1200 {
			t.Fatalf("rows: %+v %v", r, err)
		}
		t.Log("rows still 1200")
	})

	// Log Analytics: the emulator has no Log Analytics API, so a fake server
	// built from the documented shapes answers it, running each query on
	// the emulator and building the metadata from the emulator's schema.
	t.Run("log analytics", func(t *testing.T) {
		emu := &kusto.Client{Kind: kusto.KindKusto, Cluster: h.endpoint, Database: kustoDB, Tokens: noToken{}}
		fake := kustotest.New()
		defer fake.Close()
		fake.Query = func(ws, q string) (*kustotest.Table, error) {
			if ws != "11111111-2222-3333-4444-555555555555" {
				return nil, &kustotest.Error{Status: 404, Code: "WorkspaceNotFoundError", Message: "no workspace " + ws}
			}
			r, err := emu.Query(context.Background(), q)
			if err != nil {
				return nil, err
			}
			out := &kustotest.Table{}
			for _, c := range r.Columns {
				out.Columns = append(out.Columns, kustotest.Col{Name: c, Type: "dynamic"})
			}
			for _, row := range r.Rows {
				var cells []any
				for _, v := range row {
					switch {
					case v.Num != nil:
						cells = append(cells, *v.Num)
					case v.Text == "":
						cells = append(cells, nil)
					default:
						cells = append(cells, v.Text)
					}
				}
				out.Rows = append(out.Rows, cells)
			}
			// Numbers as real, text as string, as the API types them.
			for i := range out.Columns {
				out.Columns[i].Type = "string"
				for _, row := range out.Rows {
					if _, ok := row[i].(float64); ok {
						out.Columns[i].Type = "real"
						break
					}
				}
			}
			return out, nil
		}
		fake.Meta = func(string) (*kustotest.Metadata, error) {
			cmd, _ := readonly.KQLSchemaCommand(kustoDB)
			st, err := emu.Show(context.Background(), cmd)
			if err != nil {
				return nil, err
			}
			ts, err := dbread.KustoSchema(st)
			if err != nil {
				return nil, err
			}
			m := &kustotest.Metadata{Functions: []kustotest.MetaFunction{{Name: "WebRevenue", Body: `orders | where channel == "Web" | summarize revenue = sum(amount)`}}}
			for _, tb := range ts {
				var cols []kustotest.Col
				for _, c := range tb.Columns {
					cols = append(cols, kustotest.Col{Name: c.Name, Type: c.Type})
				}
				m.Tables = append(m.Tables, kustotest.NewMetaTable(tb.Name, cols...))
			}
			return m, nil
		}
		KQLEnv.LogAnalyticsEndpoint = fake.URL
		la := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  kql:
    kind: loganalytics
    workspace: 11111111-2222-3333-4444-555555555555
`
		checkSQLSource(t, la+kqlTestMeasures())
		for _, r := range fake.Requests() {
			if r.Method != http.MethodGet && !(r.Method == http.MethodPost && strings.HasSuffix(r.Path, "/query")) {
				t.Errorf("Log Analytics got %s %s", r.Method, r.Path)
			}
		}
		c, err := openData(context.Background(), parseConfig(t, la), "an HTTP agent")
		if err != nil {
			t.Fatal(err)
		}
		cat, err := c.Discovery.Read(context.Background(), c.Discovery.Run)
		if err != nil {
			t.Fatal(err)
		}
		res, err := discover.Propose(context.Background(), cat, c.Discovery.Prober(), discover.Options{})
		if err != nil {
			t.Fatal(err)
		}
		c.Discovery.Finish(res)
		var found bool
		for _, p := range res.Proposals {
			t.Logf("%s | expr %s | filter %s | grade %s", p.Name, p.Expr, p.Filter, p.Grade)
			found = found || (p.Expr == "sum(amount)" && p.Filter == `channel == "Web"` && p.Grade == "B")
		}
		if !found {
			t.Fatalf("no revenue for the Web channel from the saved function: %+v", res.Proposals)
		}
	})
}

// kqlTestMeasures is testMeasures written in KQL.
func kqlTestMeasures() string {
	return `
    measures:
      - name: revenue
        expr: sum(amount)
        table: orders
        date_column: order_date
        fiscal_start_month: 7
        dimensions: [region, channel]
      - name: orders
        expr: count()
        table: orders
        date_column: order_date
        fiscal_start_month: 7
        dimensions: [region, channel]
`
}

// kqlDefinitionMeasures is definitionMeasures written in KQL.
func kqlDefinitionMeasures() string {
	return `
    measures:
      - name: web_revenue
        expr: sum(amount)
        table: orders
        date_column: order_date
        dimensions: [region]
        filter: channel == "Web"
        grade: B
        evidence: 1 view
        alternatives:
          - label: revenue from every channel
            filter: ""
`
}

// calDay is one day of the test retail calendar.
type calDay struct {
	Day           time.Time
	Year, Per, Wk int
}

// testRetailCalendar is a 4-4-5 calendar from 2023-12-31, a Sunday:
// FY2024 and FY2025 of 52 weeks and FY2026 of 53, with the extra week in
// period 12. It has every day of testOrders.
func testRetailCalendar() []calDay {
	var out []calDay
	d := time.Date(2023, 12, 31, 0, 0, 0, 0, time.UTC)
	for y := 2024; y <= 2026; y++ {
		wk := 0
		for p, w := range []int{4, 4, 5, 4, 4, 5, 4, 4, 5, 4, 4, 5} {
			if y == 2026 && p == 11 {
				w++
			}
			for k := 0; k < w; k++ {
				wk++
				for i := 0; i < 7; i++ {
					out = append(out, calDay{Day: d, Year: y, Per: p + 1, Wk: wk})
					d = d.AddDate(0, 0, 1)
				}
			}
		}
	}
	return out
}

// checkKQLCalendar loads the calendar table, checks doctor reads it, and
// checks each fiscal question gen writes on it against the rows, worked
// out in Go from the same calendar.
func checkKQLCalendar(t *testing.T, h kustoHarness, base string) {
	h.t = t
	cal := testRetailCalendar()
	h.mgmt(".drop table retail_calendar ifexists")
	h.mgmt(".create table retail_calendar (day:datetime, fiscal_year:long, fiscal_period:long, fiscal_week:long)")
	// The other emulator tests read the whole database, so the calendar goes
	// when this test is done.
	t.Cleanup(func() {
		_, _ = h.post("/v1/rest/mgmt", ".drop table retail_calendar ifexists", "countermark-test-harness")
	})
	for i := 0; i < len(cal); i += 300 {
		var b strings.Builder
		for _, c := range cal[i:min(i+300, len(cal))] {
			fmt.Fprintf(&b, "%s,%d,%d,%d\n", c.Day.Format("2006-01-02"), c.Year, c.Per, c.Wk)
		}
		h.mgmt(".ingest inline into table retail_calendar <|\n" + b.String())
	}
	yml := base + `
    measures:
      - name: revenue
        expr: sum(amount)
        table: orders
        date_column: order_date
        dimensions: [region, channel]
        calendar: { table: retail_calendar, date_column: day, fiscal_year: fiscal_year, fiscal_period: fiscal_period, fiscal_week: fiscal_week }
`
	ctx := context.Background()
	c, err := openData(ctx, parseConfig(t, yml), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	var sawCal bool
	for _, ch := range c.Doctor(ctx) {
		if !ch.OK || ch.Warn {
			t.Fatalf("doctor %s: %s %s %s", ch.Name, ch.Detail, ch.Why, ch.Fix)
		}
		if ch.Name == "Fiscal calendar for orders" {
			sawCal = strings.Contains(ch.Detail, "4-4-5")
			t.Logf("doctor %s: %s", ch.Name, ch.Detail)
		}
	}
	if !sawCal {
		t.Fatal("doctor didn't read the 4-4-5 calendar")
	}
	byDay := map[string]calDay{}
	for _, d := range cal {
		byDay[d.Day.Format("2006-01-02")] = d
	}
	rows := testOrders()
	// want sums amount over the orders in the fiscal period the filters
	// name, and the region or channel they name.
	want := func(f map[string]string) float64 {
		var sum float64
		for _, r := range rows {
			d := byDay[r.Date.Format("2006-01-02")]
			ok := true
			for k, v := range f {
				n, _ := strconv.Atoi(v)
				switch {
				case strings.HasSuffix(k, ".fiscal_year]"):
					ok = ok && d.Year == n
				case strings.HasSuffix(k, ".fiscal_quarter]"):
					ok = ok && (d.Per-1)/3+1 == n
				case strings.HasSuffix(k, ".fiscal_period]"):
					ok = ok && d.Per == n
				case strings.HasSuffix(k, ".fiscal_week]"):
					ok = ok && d.Wk == n
				case strings.HasSuffix(k, "[region]"):
					ok = ok && r.Region == v
				case strings.HasSuffix(k, "[channel]"):
					ok = ok && r.Channel == v
				default:
					ok = false
				}
			}
			if ok {
				sum += r.Amount
			}
		}
		return sum
	}
	// Questions written directly, the 53rd week included.
	for _, f := range []map[string]string{
		{"orders[order_date.fiscal_year]": "2025", "orders[order_date.fiscal_period]": "3"},
		{"orders[order_date.fiscal_year]": "2025", "orders[order_date.fiscal_quarter]": "2"},
		{"orders[order_date.fiscal_year]": "2026", "orders[order_date.fiscal_week]": "53"},
		{"orders[order_date.fiscal_year]": "2024", "orders[order_date.fiscal_period]": "12", "orders[region]": "EMEA"},
	} {
		text, err := c.Engine.Compile(model.Query{Measure: "revenue", Filters: f})
		if err != nil {
			t.Fatalf("%v: %v", f, err)
		}
		r, err := c.Engine.Execute(ctx, text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		w := want(f)
		var got float64
		if len(r.Rows) == 1 && len(r.Rows[0]) == 1 && r.Rows[0][0].Num != nil {
			got = *r.Rows[0][0].Num
		}
		if math.Abs(got-w) > 1e-6*math.Max(1, w) {
			t.Errorf("%v: the emulator gave %v, worked out directly %v: %s", f, got, w, text)
		}
	}
	// gen writes fiscal questions from the calendar, and each right answer
	// matches the rows.
	out, err := gen.Generate(ctx, gen.Input{Sources: c.Sources, Engine: c.Engine, ComputedBy: c.ComputedBy,
		Options: model.GenOptions{Max: 80, Phrasings: 1, Seed: 7, Now: testNow}, Tolerance: score.DefaultTolerance, Now: testNow}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failed) > 0 {
		t.Fatalf("%d answers failed, first: %v", len(out.Failed), out.Failed[0].Err)
	}
	checked := 0
	for _, tt := range out.Tests {
		q := tt.Query
		if q == nil || q.Top != nil || q.Change != nil || tt.Expected.Num == nil {
			continue
		}
		fiscal := false
		for k := range q.Filters {
			fiscal = fiscal || strings.Contains(k, ".fiscal_period]") || strings.Contains(k, ".fiscal_week]") || strings.Contains(k, ".fiscal_quarter]")
		}
		if !fiscal {
			continue
		}
		checked++
		if w := want(q.Filters); math.Abs(*tt.Expected.Num-w) > 1e-6*math.Max(1, w) {
			t.Errorf("%s\n  query %s\n  got %v, want %v", tt.Question, q.Key(), *tt.Expected.Num, w)
		}
	}
	if checked == 0 {
		t.Errorf("gen wrote no fiscal period, quarter or week questions in %d tests", len(out.Tests))
	}
	t.Logf("%d fiscal questions checked against the calendar", checked)
}
