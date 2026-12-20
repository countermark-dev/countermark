// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/fabric"
	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/run"
)

// person is a token source that knows who signed in.
type person struct{ entra.Static }

func (person) Account() string { return "me@example.com" }

func client(f *fabrictest.Server) (*fabric.Client, *[]time.Duration) {
	c := fabric.NewClient(entra.Static(f.Token))
	c.FabricURL, c.PowerBIURL, c.HTTP = f.URL, f.URL, f.Client()
	var mu sync.Mutex
	slept := &[]time.Duration{}
	c.Sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		*slept = append(*slept, d)
		mu.Unlock()
		return ctx.Err()
	}
	return c, slept
}

func parts(in []map[string]string) []fabric.Part {
	var out []fabric.Part
	for _, p := range in {
		out = append(out, fabric.Part{Path: p["path"], Payload: p["payload"], PayloadType: p["payloadType"]})
	}
	return out
}

func TestParseTMDL(t *testing.T) {
	m, err := fabric.ParseTMDL(parts(fabrictest.ModelParts()))
	if err != nil {
		t.Fatal(err)
	}
	cat := m.Catalog("Sales Model", 0)
	var names []string
	units := map[string]model.Unit{}
	for _, ms := range cat.Measures {
		names = append(names, ms.Name)
		units[ms.Name] = ms.Unit
	}
	if strings.Join(names, ",") != "Revenue,Orders,Gross Margin %" {
		t.Fatalf("measures %v", names)
	}
	if units["Revenue"] != model.UnitCurrency || units["Orders"] != model.UnitCount || units["Gross Margin %"] != model.UnitPercent {
		t.Fatalf("units %v", units)
	}
	gm, _ := cat.Measure("Gross Margin %")
	if !strings.Contains(gm.Expression, "VAR cost") || !strings.Contains(gm.Expression, "RETURN DIVIDE") {
		t.Fatalf("multi-line expression %q", gm.Expression)
	}
	rev, _ := cat.Measure("Revenue")
	if rev.Description != "Money from orders, after discounts" {
		t.Fatalf("description %q", rev.Description)
	}
	var dims []string
	for _, d := range cat.Dimensions {
		dims = append(dims, d.Ref())
	}
	// Keys, hidden columns and the date table are left out.
	if strings.Join(dims, ",") != "Customer[Country],Product[Category]" {
		t.Fatalf("dimensions %v", dims)
	}
	c := cat.Calendar
	if c == nil || c.Table != "Date" || c.DateColumn != "Date" || c.Year != "Year" || c.Quarter != "Quarter" || c.Month != "Month" {
		t.Fatalf("calendar %+v", c)
	}
	if c.FiscalYear != "Fiscal Year" || c.FiscalQtr != "Fiscal Quarter" || c.FiscalStart != 7 || c.FiscalNamedByStart {
		t.Fatalf("fiscal %+v", c)
	}
	if got := m.FactDateColumn(c); got != "Sales[OrderDate]" {
		t.Fatalf("fact date %q", got)
	}
	if !m.TextColumns()["Date[Fiscal Year]"] || m.TextColumns()["Date[Year]"] {
		t.Fatal("text columns")
	}
	// An override wins over the expression.
	if m.Catalog("x", 4).Calendar.FiscalStart != 4 {
		t.Fatal("override")
	}
}

func TestFiscalStart(t *testing.T) {
	cases := []struct {
		expr    string
		start   int
		byStart bool
	}{
		{"IF(MONTH([Date]) >= 4, YEAR([Date]) + 1, YEAR([Date]))", 4, false},
		{"IF(MONTH('Date'[Date]) > 6, YEAR('Date'[Date]), YEAR('Date'[Date]) - 1)", 7, true},
		{"YEAR(EDATE('Date'[Date], 9))", 4, false},
		{"YEAR(EDATE([Date], -6))", 7, true},
		{"YEAR([Date])", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		s, b := fabric.FiscalStart(c.expr)
		if s != c.start || b != c.byStart {
			t.Errorf("FiscalStart(%q) = %d %v, want %d %v", c.expr, s, b, c.start, c.byStart)
		}
	}
}

func TestTMDLDetails(t *testing.T) {
	text := "table 'Sales ''Order'''\n" +
		"\tmeasure 'It''s' = ```\n\t\t\tSUM(x)\n\t\t\t```\n\t\tformatString: \"0.0%\"\n" +
		"\tcolumn a\n\t\tdataType: string\n\n\t\tannotation SummarizationSetBy = Automatic\n"
	m, err := fabric.ParseTMDL([]fabric.Part{{Path: "definition/tables/x.tmdl", Payload: b64(text)}})
	if err != nil {
		t.Fatal(err)
	}
	tb := m.Tables[0]
	if tb.Name != "Sales 'Order'" || tb.Measures[0].Name != "It's" || tb.Measures[0].Expression != "SUM(x)" || tb.Measures[0].FormatString != "0.0%" {
		t.Fatalf("%+v", tb)
	}
	if len(tb.Columns) != 1 || tb.Columns[0].DataType != "string" {
		t.Fatalf("%+v", tb.Columns)
	}
	if _, err := fabric.ParseTMDL([]fabric.Part{{Path: "model.bim", Payload: b64("{}")}}); err == nil {
		t.Fatal("no TMDL accepted")
	}
	r := "relationship x\n\tfromColumn: 'Sales Order'.'Order Date'\n\ttoColumn: Date.Date\n\tisActive: false\n"
	m, _ = fabric.ParseTMDL([]fabric.Part{{Path: "definition/relationships.tmdl", Payload: b64(r)}})
	rel := m.Relationships[0]
	if rel.FromTable != "Sales Order" || rel.FromColumn != "Order Date" || rel.ToTable != "Date" || rel.Active {
		t.Fatalf("%+v", rel)
	}
}

func TestAgentDefinition(t *testing.T) {
	def, err := fabric.ParseAgentDefinition(parts(fabrictest.AgentParts()))
	if err != nil {
		t.Fatal(err)
	}
	if !def.Published || def.Instructions != "Use fiscal years that start in July." {
		t.Fatalf("%+v", def)
	}
	if len(def.Sources) != 3 {
		t.Fatalf("sources %+v", def.Sources)
	}
	ex, skipped := def.ExampleQueries()
	if len(ex) != 3 || skipped != 1 {
		t.Fatalf("examples %d skipped %d", len(ex), skipped)
	}
	dialects := map[string]int{}
	for _, e := range ex {
		dialects[e.Dialect]++
	}
	if dialects["dax"] != 2 || dialects["tsql"] != 1 {
		t.Fatalf("dialects %v", dialects)
	}
	var lh fabric.AgentSource
	for _, s := range def.Sources {
		if s.Name == "SalesLH" {
			lh = s
		}
	}
	if lh.Kind() != "lakehouse_tables" || lh.ArtifactID != fabrictest.Lakehouse || lh.Label() != "lakehouse SalesLH" {
		t.Fatalf("%+v", lh)
	}
	if _, err := fabric.ParseAgentDefinition([]fabric.Part{{Path: "definition/model.tmdl", Payload: b64("x")}}); err == nil {
		t.Fatal("a model definition was read as an agent")
	}
}

func TestClientPagingAndOperations(t *testing.T) {
	f := fabrictest.New(t)
	c, slept := client(f)
	ctx := context.Background()
	w, err := c.ResolveWorkspace(ctx, "sales analytics")
	if err != nil || w.ID != fabrictest.Workspace {
		t.Fatalf("%v %v", w, err)
	}
	_, err = c.ResolveWorkspace(ctx, "Nope")
	var nf *fabric.NotFound
	if !errors.As(err, &nf) || !strings.Contains(err.Error(), "Sales Analytics") || strings.Contains(err.Error(), "signed in as") {
		t.Fatalf("got %v", err)
	}
	// When a person signed in, a missing workspace names them and says how
	// to sign in as someone else.
	signedIn := fabric.NewClient(person{entra.Static(f.Token)})
	signedIn.FabricURL, signedIn.PowerBIURL, signedIn.HTTP = f.URL, f.URL, f.Client()
	_, err = signedIn.ResolveWorkspace(ctx, "Nope")
	if err == nil || !strings.Contains(err.Error(), "You're signed in as me@example.com. If that's the wrong account, run: "+entra.SignOutCommand) {
		t.Fatalf("signed in: %v", err)
	}
	// The semantic model definition is a long-running operation.
	p, err := c.Definition(ctx, fabrictest.Workspace, fabrictest.Model, "", entra.ScopeModelDefinition)
	if err != nil || len(p) < 5 {
		t.Fatalf("%d parts, %v", len(p), err)
	}
	if len(*slept) == 0 || (*slept)[0] != time.Second {
		t.Fatalf("didn't wait Retry-After: %v", *slept)
	}
	host, err := c.SQLEndpoint(ctx, fabrictest.Workspace, fabric.Item{ID: fabrictest.Lakehouse, DisplayName: "SalesLH", Type: "Lakehouse"})
	if err != nil || host != "abc123.datawarehouse.fabric.microsoft.com" {
		t.Fatalf("%q %v", host, err)
	}
	ds, err := c.Dataset(ctx, fabrictest.Workspace, fabrictest.Model)
	if err != nil || ds.HasRLS() {
		t.Fatalf("%+v %v", ds, err)
	}
}

func TestClientRetriesAndErrors(t *testing.T) {
	f := fabrictest.New(t)
	c, slept := client(f)
	ctx := context.Background()
	f.Throttle.Store(2)
	if _, err := c.Items(ctx, fabrictest.Workspace, "DataAgent"); err != nil {
		t.Fatal(err)
	}
	if len(*slept) != 2 || (*slept)[0] != 3*time.Second {
		t.Fatalf("waits %v", *slept)
	}
	f.Deny["/v1/workspaces/"+fabrictest.Workspace+"/items/"+fabrictest.Agent+"/getDefinition"] = true
	_, err := c.Definition(ctx, fabrictest.Workspace, fabrictest.Agent, "", entra.ScopeAgentDefinition)
	if !fabric.IsStatus(err, http.StatusForbidden) || !strings.Contains(err.Error(), "InsufficientPrivileges") {
		t.Fatalf("got %v", err)
	}
	bad := fabric.NewClient(entra.Static("wrong"))
	bad.FabricURL, bad.HTTP = f.URL, f.Client()
	if _, err := bad.Workspaces(ctx); !fabric.IsStatus(err, 401) {
		t.Fatalf("got %v", err)
	}
}

func TestExecuteQueriesKeepsColumnOrder(t *testing.T) {
	f := fabrictest.New(t)
	c, _ := client(f)
	eng := &fabric.DAXEngine{Client: c, Workspace: fabrictest.Workspace, Dataset: fabrictest.Model}
	ctx := context.Background()
	res, err := eng.Execute(ctx, `EVALUATE ROW("z", [Revenue], "a", [Orders])`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Columns, ",") != "[z],[a]" || *res.Rows[0][0].Num != f.Num("[Revenue]") {
		t.Fatalf("%+v", res)
	}
	vals, err := eng.SampleValues(ctx, model.Dimension{Table: "Product", Column: "Category"}, 5)
	if err != nil || strings.Join(vals, ",") != "Accessories,Bikes,Clothing" {
		t.Fatalf("%v %v", vals, err)
	}
	f.FailDAX = "[Nope]"
	_, err = eng.Execute(ctx, `EVALUATE ROW("v", [Nope])`)
	var de *fabric.DAXError
	if !errors.As(err, &de) || !strings.Contains(err.Error(), "The syntax for '[Nope]' is incorrect") {
		t.Fatalf("got %v", err)
	}
}

func TestBatching(t *testing.T) {
	f := fabrictest.New(t)
	c, _ := client(f)
	eng := &fabric.DAXEngine{Client: c, Workspace: fabrictest.Workspace, Dataset: fabrictest.Model}
	var texts []string
	for i := 0; i < 30; i++ {
		texts = append(texts, `EVALUATE ROW("v", CALCULATE([Revenue], 'Date'[Year] = `+string(rune('0'+i%10))+string(rune('0'+i/10))+`))`)
	}
	texts = append(texts, "EVALUATE TOPN(3, SUMMARIZECOLUMNS('Product'[Category], \"v\", [Revenue]), [v], DESC)")
	res, errs := eng.ExecuteBatch(context.Background(), texts)
	for i, e := range errs {
		if e != nil {
			t.Fatalf("query %d: %v", i, e)
		}
	}
	// 30 one-number queries in batches of 25 and 5, plus the table query.
	if len(f.DAXCalls) != 3 {
		t.Fatalf("%d calls", len(f.DAXCalls))
	}
	for i := 0; i < 30; i++ {
		inner := strings.TrimSuffix(strings.TrimPrefix(texts[i], `EVALUATE ROW("v", `), ")")
		if got := *res[i].Rows[0][0].Num; got != f.Num(inner) {
			t.Fatalf("query %d got %v want %v", i, got, f.Num(inner))
		}
	}
	if len(res[30].Rows) != 3 {
		t.Fatalf("table query %+v", res[30])
	}
	// One bad expression: its batch is retried one by one, and only it fails.
	f.DAXCalls = nil
	f.FailDAX = "[Bad]"
	res, errs = eng.ExecuteBatch(context.Background(), []string{`EVALUATE ROW("v", [Revenue])`, `EVALUATE ROW("v", [Bad])`, `EVALUATE ROW("v", [Orders])`})
	if errs[0] != nil || errs[1] == nil || errs[2] != nil || res[2] == nil || len(f.DAXCalls) != 4 {
		t.Fatalf("errs %v calls %d", errs, len(f.DAXCalls))
	}
}

func TestDAXRateLimit(t *testing.T) {
	f := fabrictest.New(t)
	c, slept := client(f)
	eng := &fabric.DAXEngine{Client: c, Workspace: fabrictest.Workspace, Dataset: fabrictest.Model}
	for i := 0; i < fabric.DAXCallsPerMinute+1; i++ {
		if _, err := eng.Execute(context.Background(), `EVALUATE ROW("ok", 1)`); err != nil {
			t.Fatal(err)
		}
	}
	// The 121st call in a minute waits.
	if len(*slept) != 1 || (*slept)[0] < 50*time.Second {
		t.Fatalf("waits %v", *slept)
	}
}

func TestAgentOverMCP(t *testing.T) {
	f := fabrictest.New(t)
	f.Answer = func(q string) string {
		return "Revenue in fiscal 2026 was $1.2M.\n\n```dax\nEVALUATE ROW(\"v\", [Revenue])\n```"
	}
	c, _ := client(f)
	a := fabric.NewAgent(c, fabrictest.Workspace, fabrictest.Agent, model.AgentInfo{Name: "Sales Agent"}, "test")
	ctx := context.Background()
	r, err := a.Ask(ctx, "What was revenue in fiscal 2026?")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Text, "Revenue in fiscal 2026") || r.Dialect != "dax" || r.Query != `EVALUATE ROW("v", [Revenue])` {
		t.Fatalf("%+v", r)
	}
	if _, err := a.Ask(ctx, "Second question"); err != nil {
		t.Fatal(err)
	}
	if f.Sessions != 1 || len(f.Asked) != 2 {
		t.Fatalf("sessions %d asked %v", f.Sessions, f.Asked)
	}
	if q, d := fabric.QueryFromText("no query here"); q != "" || d != "" {
		t.Fatal("found a query in plain text")
	}
	if q, d := fabric.QueryFromText("```sql\nSELECT 1\n```"); q != "SELECT 1" || d != "tsql" {
		t.Fatalf("%q %q", q, d)
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestAgentQueryFromStructuredContent(t *testing.T) {
	f := fabrictest.New(t)
	f.Answer = func(q string) string { return "There were 42 orders." }
	f.Structured = func(q string) any {
		return map[string]any{"answer": "42", "steps": []any{
			map[string]any{"type": "tool", "tool": "nl2sql", "sql_query": "SELECT COUNT(*) FROM dbo.orders WHERE 1 = 0"},
			map[string]any{"type": "tool", "tool": "nl2sql", "sql_query": "SELECT COUNT(*) FROM dbo.orders"},
		}}
	}
	c, _ := client(f)
	a := fabric.NewAgent(c, fabrictest.Workspace, fabrictest.Agent, model.AgentInfo{}, "test")
	r, err := a.Ask(context.Background(), "How many orders?")
	if err != nil {
		t.Fatal(err)
	}
	if r.Query != "SELECT COUNT(*) FROM dbo.orders" || r.Dialect != "tsql" {
		t.Fatalf("%+v", r)
	}
	if q, d := fabric.QueryFromJSON([]byte(`{"query":"EVALUATE ROW(\"v\", 1)","note":"SELECT is a word"}`)); d != "dax" || !strings.HasPrefix(q, "EVALUATE") {
		t.Fatalf("%q %q", q, d)
	}
	if q, _ := fabric.QueryFromJSON([]byte(`{"query":"how many orders?"}`)); q != "" {
		t.Fatalf("took a question for a query: %q", q)
	}
}

// A live data agent answered one question of 20 with HTTP 500. run gives a
// question up at once unless the error says it's worth asking again, so a
// 5xx, 429 or 408 from the MCP server must be retryable, and a 4xx must not.
func TestAgentServerErrorIsRetried(t *testing.T) {
	f := fabrictest.New(t)
	f.Answer = func(q string) string { return "There were 1,716 orders." }
	f.CallStatus = http.StatusInternalServerError
	f.CallFails.Store(1)
	c, _ := client(f)
	a := fabric.NewAgent(c, fabrictest.Workspace, fabrictest.Agent, model.AgentInfo{Name: "Sales Agent"}, "test")
	q := model.Test{ID: "t-1", Grade: model.GradeA, Question: "How many orders did we have last month?", Unit: model.UnitCount, Expected: model.NumAnswer(1716)}
	noSleep := func(context.Context, time.Duration) error { return nil }
	o := run.Ask(context.Background(), a, []model.Test{q}, run.Options{Concurrency: 1, Retries: 3, Sleep: noSleep})
	if o.Unreachable != nil || len(o.Results) != 1 || o.Results[0].Verdict != model.Pass || o.Retried != 1 {
		t.Fatalf("unreachable %v retried %d results %+v", o.Unreachable, o.Retried, o.Results)
	}

	for status, want := range map[int]bool{500: true, 502: true, 503: true, 429: true, 408: true, 400: false, 404: false} {
		f.CallStatus = status
		f.CallFails.Store(1)
		_, err := a.Ask(context.Background(), "Another question")
		var re *run.RetryableError
		if got := errors.As(err, &re); got != want || (got && re.Status != status) {
			t.Errorf("HTTP %d: retryable %v, want %v (%v)", status, got, want, err)
		}
		f.CallFails.Store(0)
	}
}
