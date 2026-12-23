// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package fabrictest is a fake Fabric and Power BI service for tests. Its
// requests and answers follow the shapes in the official REST references:
// paged item lists, getDefinition as a long-running operation, Power BI
// executeQueries, and a data agent MCP endpoint over streamable HTTP.
//
// executeQueries doesn't run DAX. A one-number query gets a number made from
// a hash of its expression, so the same question always has the same answer;
// a few query shapes (date range, column values) get table answers.
//
// The agent's KQL database, Logs, is a KQL database item whose query URI is
// a fake Kusto (kustotest) with one table, Logs.
package fabrictest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/countermark-dev/countermark/internal/kusto/kustotest"
	"github.com/countermark-dev/countermark/internal/netx/netxtest"
)

// IDs of the fake items.
const (
	Workspace  = "11111111-1111-1111-1111-111111111111"
	Agent      = "22222222-2222-2222-2222-222222222222"
	Model      = "33333333-3333-3333-3333-333333333333"
	Lakehouse  = "44444444-4444-4444-4444-444444444444"
	OtherModel = "55555555-5555-5555-5555-555555555555"
	// KQLDatabase is the agent's KQL database, Logs.
	KQLDatabase = "66666666-6666-6666-6666-666666666666"
)

// KQLCount is what the fake Kusto answers to every query.
const KQLCount = 7

// Server is the fake.
type Server struct {
	// Drops drops connections on purpose, with no answer.
	Drops netxtest.Plan
	*httptest.Server
	// Answer is what the data agent says to a question.
	Answer func(question string) string
	// Structured, when set, adds structuredContent to the agent's answer.
	Structured func(question string) any
	// RLS makes the model report row-level security.
	RLS bool
	// Deny makes these paths answer 403.
	Deny map[string]bool
	// FailDAX makes executeQueries fail on queries that contain it.
	FailDAX string
	// Values overrides the hashed answer for an expression (whitespace collapsed).
	Values map[string]float64
	// Throttle answers this many requests with 429 first.
	Throttle atomic.Int32
	// CallStatus, when set, answers that many tools/call requests with this
	// HTTP status first, with the body a live data agent sent with a 500.
	CallStatus int
	CallFails  atomic.Int32

	mu       sync.Mutex
	DAXCalls []string
	Asked    []string
	Sessions int
	Token    string
	// ReportFiles is the fake report's definition, by path. New sets it to
	// ReportFiles(); a test may change it.
	ReportFiles map[string]string
	// MemberQueries are the queries that listed a grouped visual's rows.
	MemberQueries []string
	// WriteToken, when set, is the token getDefinition and its operations
	// need, as Fabric asks for a write scope there and checks the operation
	// against the same scope.
	WriteToken string
	// Kusto is the KQL database's query URI. It takes any token unless a
	// test sets Kusto.Token.
	Kusto *kustotest.Server
}

// New starts a fake.
func New(t testing.TB) *Server {
	s := &Server{Token: "test-token", Values: map[string]float64{}, Deny: map[string]bool{}, ReportFiles: ReportFiles()}
	s.Answer = func(q string) string { return "I don't know." }
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	s.Kusto = kustotest.New()
	t.Cleanup(s.Kusto.Close)
	s.Kusto.Query = func(db, csl string) (*kustotest.Table, error) {
		if db != "Logs" {
			return nil, &kustotest.Error{Status: 400, Code: "General_BadRequest", Message: "database " + db + " not found"}
		}
		return kustotest.One("v", "long", KQLCount), nil
	}
	s.Kusto.Mgmt = func(db, cmd string) (*kustotest.Table, error) {
		if strings.HasPrefix(cmd, ".show database") {
			return kustotest.One("DatabaseSchema", "string", `{"Databases":{"Logs":{"Tables":{"Logs":{"Name":"Logs","OrderedColumns":[`+
				`{"Name":"Timestamp","CslType":"datetime"},{"Name":"Level","CslType":"string"},{"Name":"DurationMs","CslType":"real"}]}}}}}`), nil
		}
		return &kustotest.Table{Columns: []kustotest.Col{{Name: "Name", Type: "string"}}}, nil
	}
	return s
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fabricError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"requestId": "r-1", "errorCode": errCode, "message": msg})
}

var (
	reItems     = regexp.MustCompile(`^/v1/workspaces/([^/]+)/items$`)
	reDef       = regexp.MustCompile(`^/v1/workspaces/([^/]+)/items/([^/]+)/getDefinition$`)
	reReportDef = regexp.MustCompile(`^/v1/workspaces/([^/]+)/reports/([^/]+)/getDefinition$`)
	reOp        = regexp.MustCompile(`^/v1/operations/([^/]+)(/result)?$`)
	reLakehouse = regexp.MustCompile(`^/v1/workspaces/([^/]+)/lakehouses/([^/]+)$`)
	reKQLDB     = regexp.MustCompile(`^/v1/workspaces/([^/]+)/kqlDatabases/([^/]+)$`)
	reDataset   = regexp.MustCompile(`^/v1.0/myorg/groups/([^/]+)/datasets/([^/]+)$`)
	reExec      = regexp.MustCompile(`^/v1.0/myorg/groups/([^/]+)/datasets/([^/]+)/executeQueries$`)
	reMCP       = regexp.MustCompile(`^/v1/mcp/workspaces/([^/]+)/dataagents/([^/]+)/agent$`)
)

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if s.Drops.Take(w, r) {
		return
	}
	want := s.Token
	if s.WriteToken != "" && (reDef.MatchString(r.URL.Path) || reReportDef.MatchString(r.URL.Path) || reOp.MatchString(r.URL.Path)) {
		want = s.WriteToken
	}
	if r.Header.Get("Authorization") != "Bearer "+want {
		if want == s.WriteToken {
			writeJSON(w, 403, map[string]any{"errorCode": "InsufficientScopes", "message": "The caller does not have sufficient scopes to perform this operation"})
			return
		}
		writeJSON(w, 401, map[string]any{"errorCode": "TokenExpired", "message": "Access token has expired, resubmit with a new access token"})
		return
	}
	if s.Throttle.Load() > 0 {
		s.Throttle.Add(-1)
		w.Header().Set("Retry-After", "3")
		fabricError(w, 429, "RequestBlocked", "Request is blocked by the upstream service until: 2026-12-09 10:00:00 (UTC)")
		return
	}
	if s.Deny[r.URL.Path] {
		fabricError(w, 403, "InsufficientPrivileges", "The caller does not have sufficient permissions to perform this operation")
		return
	}
	p := r.URL.Path
	switch {
	case p == "/v1/workspaces" && r.Method == http.MethodGet:
		// Two pages, to test continuation.
		if r.URL.Query().Get("continuationToken") == "" {
			writeJSON(w, 200, map[string]any{"value": []any{map[string]any{"id": "99999999-0000-0000-0000-000000000000", "displayName": "Other", "type": "Workspace"}},
				"continuationToken": "page2", "continuationUri": s.URL + "/v1/workspaces?continuationToken=page2"})
			return
		}
		writeJSON(w, 200, map[string]any{"value": []any{map[string]any{"id": Workspace, "displayName": "Sales Analytics", "type": "Workspace", "capacityId": "c-1"}}})
	case reItems.MatchString(p):
		all := []map[string]any{
			{"id": Agent, "displayName": "Sales Agent", "type": "DataAgent", "workspaceId": Workspace},
			{"id": Model, "displayName": "Sales Model", "type": "SemanticModel", "workspaceId": Workspace},
			{"id": OtherModel, "displayName": "Finance Model", "type": "SemanticModel", "workspaceId": Workspace},
			{"id": Lakehouse, "displayName": "SalesLH", "type": "Lakehouse", "workspaceId": Workspace},
			{"id": Report, "displayName": "Sales Overview", "type": "Report", "workspaceId": Workspace},
		}
		var out []map[string]any
		for _, it := range all {
			if t := r.URL.Query().Get("type"); t == "" || t == it["type"] {
				out = append(out, it)
			}
		}
		writeJSON(w, 200, map[string]any{"value": out})
	case reDef.MatchString(p) && r.Method == http.MethodPost:
		id := reDef.FindStringSubmatch(p)[2]
		switch id {
		case Agent:
			writeJSON(w, 200, map[string]any{"definition": map[string]any{"parts": AgentParts()}})
		case Model, OtherModel:
			// A semantic model definition comes back as a long-running operation.
			w.Header().Set("Location", s.URL+"/v1/operations/op-"+id)
			w.Header().Set("x-ms-operation-id", "op-"+id)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusAccepted)
		default:
			fabricError(w, 404, "ItemNotFound", "The requested item was not found")
		}
	case reReportDef.MatchString(p) && r.Method == http.MethodPost:
		id := reReportDef.FindStringSubmatch(p)[2]
		if id != Report {
			fabricError(w, 404, "ItemNotFound", "The requested item was not found")
			return
		}
		// Get Report Definition answers as a long-running operation.
		w.Header().Set("Location", s.URL+"/v1/operations/op-"+id)
		w.Header().Set("x-ms-operation-id", "op-"+id)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusAccepted)
	case reOp.MatchString(p):
		m := reOp.FindStringSubmatch(p)
		id := strings.TrimPrefix(m[1], "op-")
		if m[2] == "" {
			w.Header().Set("Location", s.URL+"/v1/operations/"+m[1]+"/result")
			writeJSON(w, 200, map[string]any{"status": "Succeeded", "createdTimeUtc": "2026-12-09T10:00:00Z", "percentComplete": 100})
			return
		}
		parts := ModelParts()
		if id == Report {
			writeJSON(w, 200, map[string]any{"definition": map[string]any{"parts": ReportParts(s.ReportFiles)}})
			return
		}
		if id == OtherModel {
			parts = []map[string]string{{"path": "definition/tables/Budget.tmdl", "payload": b64("table Budget\n\tmeasure Budget = SUM(Budget[Amount])\n\t\tformatString: \\$#,0\n"), "payloadType": "InlineBase64"}}
		}
		writeJSON(w, 200, map[string]any{"definition": map[string]any{"parts": parts}})
	case reLakehouse.MatchString(p):
		writeJSON(w, 200, map[string]any{"id": Lakehouse, "displayName": "SalesLH", "type": "Lakehouse", "workspaceId": Workspace,
			"properties": map[string]any{"oneLakeTablesPath": "https://onelake/Tables", "sqlEndpointProperties": map[string]any{
				"connectionString": "abc123.datawarehouse.fabric.microsoft.com", "id": "sql-1", "provisioningStatus": "Success"}}})
	case reKQLDB.MatchString(p) && r.Method == http.MethodGet:
		// Items - Get KQL Database.
		if reKQLDB.FindStringSubmatch(p)[2] != KQLDatabase {
			fabricError(w, 404, "ItemNotFound", "The requested item was not found")
			return
		}
		writeJSON(w, 200, map[string]any{"id": KQLDatabase, "displayName": "Logs", "type": "KQLDatabase", "workspaceId": Workspace,
			"properties": map[string]any{"parentEventhouseItemId": "77777777-7777-7777-7777-777777777777", "queryServiceUri": s.Kusto.URL,
				"ingestionServiceUri": "https://ingest-trd-fake.z0.kusto.fabric.microsoft.com", "databaseType": "ReadWrite"}})
	case reExec.MatchString(p) && r.Method == http.MethodPost:
		s.execute(w, r)
	case reDataset.MatchString(p):
		id := reDataset.FindStringSubmatch(p)[2]
		writeJSON(w, 200, map[string]any{"id": id, "name": "Sales Model", "configuredBy": "owner@contoso.com",
			"isEffectiveIdentityRequired": s.RLS, "isEffectiveIdentityRolesRequired": s.RLS, "targetStorageMode": "Abf"})
	case reMCP.MatchString(p):
		s.mcp(w, r)
	default:
		fabricError(w, 404, "EntityNotFound", "no route for "+r.Method+" "+p)
	}
}

var (
	reScalar = regexp.MustCompile(`(?s)^\s*(?:--[^\n]*\n)*\s*EVALUATE\s+ROW\((.*)\)\s*$`)
	reValues = regexp.MustCompile(`(?s)FILTER\(VALUES\(('[^']*'\[[^\]]*\])\)`)
	// reMembers is the query that lists a grouped report visual's rows.
	reMembers = regexp.MustCompile(`(?s)^EVALUATE\s+TOPN\((\d+),.*SUMMARIZECOLUMNS\(((?:'[^']*'\[[^\]]*\],\s*)+)"@v"`)
	reColRef  = regexp.MustCompile(`'([^']*)'\[([^\]]*)\]`)
	space     = regexp.MustCompile(`\s+`)
)

// Column values the fake knows.
var columnValues = map[string][]string{
	"'Date'[Fiscal Year]":    {"FY2025", "FY2026", "FY2027"},
	"'Date'[Fiscal Quarter]": {"FQ1", "FQ2", "FQ3", "FQ4"},
	"'Date'[Quarter]":        {"Q1", "Q2", "Q3", "Q4"},
	"'Date'[Month]":          {"2025-01", "2025-02", "2025-03"},
	"'Product'[Category]":    {"Accessories", "Bikes", "Clothing"},
	"'Customer'[Country]":    {"Germany", "United Kingdom", "United States"},
}

// More column values, only for the rows of report visuals.
var memberValues = map[string][]any{
	"'Date'[Year]": {2026, 2025},
	"'Date'[Date]": {"2026-12-18T00:00:00", "2026-12-17T00:00:00"},
}

// keepIn leaves out the values a filter in the query leaves out, like
// NOT ('Customer'[Country] IN {"Germany"}), as the real model would.
func keepIn(q, ref string, vals []any) []any {
	i := strings.Index(q, "NOT ("+ref+" IN {")
	if i < 0 {
		return vals
	}
	rest := q[i+len("NOT ("+ref+" IN {"):]
	if j := strings.Index(rest, "}"); j >= 0 {
		rest = rest[:j]
	}
	var out []any
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.Contains(rest, `"`+s+`"`) {
			continue
		}
		out = append(out, v)
	}
	return out
}

// memberRows answers the query for a grouped visual's rows: the first n
// combinations of the values the fake knows, with falling values. It's nil
// when a column isn't known.
func memberRows(q string) []map[string]any {
	m := reMembers.FindStringSubmatch(q)
	n := 0
	_, _ = fmt.Sscan(m[1], &n)
	var cols [][]any
	var keys []string
	for _, c := range reColRef.FindAllStringSubmatch(m[2], -1) {
		ref := c[0]
		var vals []any
		if v, ok := columnValues[ref]; ok {
			for _, x := range v {
				vals = append(vals, x)
			}
		} else if v, ok := memberValues[ref]; ok {
			vals = v
		} else {
			return nil
		}
		vals = keepIn(q, ref, vals)
		cols = append(cols, vals)
		keys = append(keys, c[1]+"["+c[2]+"]")
	}
	var rows []map[string]any
	var walk func(i int, row map[string]any)
	walk = func(i int, row map[string]any) {
		if len(rows) >= n {
			return
		}
		if i == len(cols) {
			r := map[string]any{}
			for k, v := range row {
				r[k] = v
			}
			r["[@v]"] = float64(1000 - 10*len(rows))
			rows = append(rows, r)
			return
		}
		for _, v := range cols[i] {
			row[keys[i]] = v
			walk(i+1, row)
		}
	}
	walk(0, map[string]any{})
	return rows
}

// Num is the fake's answer for an expression.
func (s *Server) Num(expr string) float64 {
	k := strings.TrimSpace(space.ReplaceAllString(expr, " "))
	if v, ok := s.Values[k]; ok {
		return v
	}
	h := sha256.Sum256([]byte(k))
	return float64(binary.BigEndian.Uint32(h[:4])%900000+1000) / 10
}

func (s *Server) execute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Queries []struct {
			Query string `json:"query"`
		} `json:"queries"`
		SerializerSettings struct {
			IncludeNulls bool `json:"includeNulls"`
		} `json:"serializerSettings"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Queries) != 1 {
		writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "BadRequest", "message": "Bad Request"}})
		return
	}
	q := body.Queries[0].Query
	s.mu.Lock()
	s.DAXCalls = append(s.DAXCalls, q)
	s.mu.Unlock()
	if s.FailDAX != "" && strings.Contains(q, s.FailDAX) {
		daxError(w, "Query (1, 1) The syntax for '"+s.FailDAX+"' is incorrect.")
		return
	}
	rows := []map[string]any{}
	switch {
	case strings.TrimSpace(q) == "EVALUATE COLUMNSTATISTICS()":
		rows = columnStats()
	case strings.Contains(q, `"first", MIN(`):
		rows = append(rows, map[string]any{"[first]": "2024-07-01T00:00:00", "[last]": "2026-12-31T00:00:00"})
	case reValues.MatchString(q):
		col := reValues.FindStringSubmatch(q)[1]
		vals, ok := columnValues[col]
		if !ok {
			daxError(w, "Query (1, 1) Cannot find table or column "+col+".")
			return
		}
		key := strings.Split(col, "'")[1] + strings.SplitN(col, "'", 3)[2]
		for _, v := range vals {
			rows = append(rows, map[string]any{key: v})
		}
	case reMembers.MatchString(q):
		s.mu.Lock()
		s.MemberQueries = append(s.MemberQueries, q)
		s.mu.Unlock()
		rows = memberRows(q)
		if rows == nil {
			daxError(w, "Query (1, 1) Cannot find a column of "+reMembers.FindStringSubmatch(q)[1]+".")
			return
		}
	case reScalar.MatchString(q):
		args := splitArgs(reScalar.FindStringSubmatch(q)[1])
		if len(args)%2 != 0 {
			daxError(w, "Query (1, 1) Too few arguments were passed to the ROW function.")
			return
		}
		row := map[string]any{}
		var order []string
		for i := 0; i < len(args); i += 2 {
			name := strings.Trim(strings.TrimSpace(args[i]), `"`)
			expr := strings.TrimSpace(args[i+1])
			if expr == "1" {
				row["["+name+"]"] = 1
			} else {
				row["["+name+"]"] = s.Num(expr)
			}
			order = append(order, "["+name+"]")
		}
		writeRows(w, order, row)
		return
	default:
		// TOPN and other table queries: three rows.
		rows = append(rows, map[string]any{"Product[Category]": "Bikes", "[v]": 3}, map[string]any{"Product[Category]": "Clothing", "[v]": 2},
			map[string]any{"Product[Category]": "Accessories", "[v]": 1})
	}
	writeJSON(w, 200, map[string]any{"results": []any{map[string]any{"tables": []any{map[string]any{"rows": rows}}}}})
}

// columnStats is what COLUMNSTATISTICS() returns for the fake model: one row
// per column, with the documented column names.
func columnStats() []map[string]any {
	row := func(table, column string, mn, mx any, card int, maxLen any) map[string]any {
		return map[string]any{"[Table Name]": table, "[Column Name]": column, "[Min]": mn, "[Max]": mx, "[Cardinality]": card, "[Max Length]": maxLen}
	}
	return []map[string]any{
		row("Sales", "RowNumber-2662979B-1795-4F74-8F37-6A1BA8059B61", nil, nil, 1200, nil),
		row("Sales", "Amount", 1.5, 9800.25, 1100, nil),
		row("Sales", "OrderDate", "2024-07-03T00:00:00", "2026-12-30T00:00:00", 900, nil),
		row("Sales", "ProductKey", 1, 300, 300, nil),
		row("Sales", "CustomerKey", 1, 800, 800, nil),
		row("Date", "Date", "2024-07-01T00:00:00", "2026-12-31T00:00:00", 914, nil),
		row("Date", "Fiscal Year", "FY2025", "FY2027", 3, 6),
		row("Date", "Fiscal Quarter", "FQ1", "FQ4", 4, 3),
		row("Date", "Quarter", "Q1", "Q4", 4, 2),
		row("Date", "Month", "2025-01", "2025-03", 3, 7),
		row("Product", "ProductKey", 1, 300, 300, nil),
		row("Product", "Category", "Accessories", "Clothing", 3, 11),
		row("Customer", "CustomerKey", 1, 800, 800, nil),
		row("Customer", "Country", "Germany", "United States", 3, 14),
	}
}

// writeRows writes one row with its keys in order, as the service does.
func writeRows(w http.ResponseWriter, order []string, row map[string]any) {
	var b strings.Builder
	b.WriteString(`{"results":[{"tables":[{"rows":[{`)
	for i, k := range order {
		if i > 0 {
			b.WriteString(",")
		}
		kb, _ := json.Marshal(k)
		vb, _ := json.Marshal(row[k])
		b.Write(kb)
		b.WriteString(":")
		b.Write(vb)
	}
	b.WriteString(`}]}]}]}`)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = io.WriteString(w, b.String())
}

func daxError(w http.ResponseWriter, msg string) {
	writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "DatasetExecuteQueriesError",
		"pbi.error": map[string]any{"code": "DatasetExecuteQueriesError", "details": []any{
			map[string]any{"code": "DetailsMessage", "detail": map[string]any{"type": 1, "value": msg}}}}}})
}

// splitArgs splits on top-level commas, outside parentheses and quotes.
func splitArgs(s string) []string {
	var out []string
	depth, start := 0, 0
	inStr := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inStr != 0:
			if c == inStr {
				inStr = 0
			}
		case c == '"' || c == '\'':
			inStr = c
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case c == ',' && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// mcp serves the data agent's MCP endpoint. Requests get an SSE answer;
// notifications get 202.
func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != "session-1" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var result any
	switch m.Method {
	case "initialize":
		s.mu.Lock()
		s.Sessions++
		s.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", "session-1")
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "Fabric data agent", "version": "1.0"}}
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
		return
	case "tools/list":
		result = map[string]any{"tools": []any{map[string]any{"name": "DataAgent_Sales_Agent", "description": "Answers questions about sales",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"userQuestion": map[string]any{"type": "string"}}, "required": []string{"userQuestion"}}}}}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.Unmarshal(m.Params, &p)
		q, _ := p.Arguments["userQuestion"].(string)
		if s.CallStatus != 0 && s.CallFails.Add(-1) >= 0 {
			writeJSON(w, s.CallStatus, map[string]any{"error": map[string]any{"code": -32603, "message": "The server was unable to complete your request due to an internal error",
				"data": map[string]any{"requestId": "d7afad1c-4db0-4eee-91a6-986885c8a3bb"}}, "jsonrpc": "2.0", "id": m.ID})
			return
		}
		s.mu.Lock()
		s.Asked = append(s.Asked, q)
		s.mu.Unlock()
		if p.Name != "DataAgent_Sales_Agent" || q == "" {
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "unknown tool or empty question"}}, "isError": true}
			break
		}
		res := map[string]any{"content": []any{map[string]any{"type": "text", "text": s.Answer(q)}}}
		if s.Structured != nil {
			res["structuredContent"] = s.Structured(q)
		}
		result = res
	default:
		writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	note := `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"progress":0.5}}`
	fmt.Fprintf(w, "event: message\ndata: %s\n\nevent: message\ndata: %s\n\n", note, resp)
}

// ModelParts is a TMDL model: Sales with three measures, a Date table with a
// fiscal year that starts in July, Product and Customer.
func ModelParts() []map[string]string {
	files := map[string]string{
		"definition.pbism":         `{"version":"4.0"}`,
		"definition/database.tmdl": "database\n\tcompatibilityLevel: 1604\n",
		"definition/model.tmdl":    "model Model\n\tculture: en-US\n\tdefaultPowerBIDataSourceVersion: powerBI_V3\n",
		"definition/relationships.tmdl": `relationship 1a2b
	fromColumn: Sales.OrderDate
	toColumn: Date.Date

relationship 3c4d
	fromColumn: Sales.ProductKey
	toColumn: Product.ProductKey

relationship 5e6f
	fromColumn: Sales.CustomerKey
	toColumn: Customer.CustomerKey
`,
		"definition/tables/Sales.tmdl": `table Sales
	lineageTag: 0001

	/// Money from orders, after discounts
	measure Revenue = SUM(Sales[Amount])
		formatString: \$#,0.00;(\$#,0.00);\$#,0.00
		lineageTag: 0002

	measure Orders = COUNTROWS(Sales)
		formatString: #,0
		lineageTag: 0003

	measure 'Gross Margin %' =
			VAR cost = SUM(Sales[Cost])
			RETURN DIVIDE([Revenue] - cost, [Revenue])
		formatString: 0.0%
		lineageTag: 0004

	measure 'Helper' = 1
		isHidden

	column Amount
		dataType: decimal
		summarizeBy: sum
		sourceColumn: Amount

	column OrderDate
		dataType: dateTime
		sourceColumn: OrderDate

	column ProductKey
		dataType: int64
		isHidden
		sourceColumn: ProductKey

	column CustomerKey
		dataType: int64
		isHidden
		sourceColumn: CustomerKey

	partition Sales = m
		mode: import
		source =
				let
				    Source = Lakehouse.Contents(null)
				in
				    Source
`,
		"definition/tables/Date.tmdl": `table Date
	dataCategory: Time

	column Date
		dataType: dateTime
		isKey
		formatString: Long Date

	column Year = YEAR('Date'[Date])
		dataType: int64

	column Quarter = "Q" & QUARTER('Date'[Date])
		dataType: string

	column Month = FORMAT('Date'[Date], "yyyy-mm")
		dataType: string

	hierarchy Calendar
		level Year
			column: Year
		level Month
			column: Month

	column 'Fiscal Year' = "FY" & IF(MONTH('Date'[Date]) >= 7, YEAR('Date'[Date]) + 1, YEAR('Date'[Date]))
		dataType: string

	column 'Fiscal Quarter' = ` + "```" + `
			"FQ" & (MOD(MONTH('Date'[Date]) - 7, 12) / 3 + 1)
			` + "```" + `
		dataType: string
`,
		"definition/tables/Product.tmdl":  "table Product\n\n\tcolumn ProductKey\n\t\tdataType: int64\n\t\tisKey\n\n\tcolumn Category\n\t\tdataType: string\n\n\tcolumn 'Product Name'\n\t\tdataType: string\n\t\tisHidden\n",
		"definition/tables/Customer.tmdl": "table Customer\n\n\tcolumn CustomerKey\n\t\tdataType: int64\n\n\tcolumn Country\n\t\tdataType: string\n\n\tcolumn CustomerID\n\t\tdataType: string\n",
	}
	var out []map[string]string
	for p, v := range files {
		out = append(out, map[string]string{"path": p, "payload": b64(v), "payloadType": "InlineBase64"})
	}
	return out
}

// AgentParts is a data agent with a draft and a published stage. The
// published stage uses the semantic model and the lakehouse.
func AgentParts() []map[string]string {
	ds := func(id, name, typ string) string {
		return fmt.Sprintf(`{"$schema":"1.0.0","artifactId":%q,"workspaceId":%q,"displayName":%q,"type":%q,"dataSourceInstructions":"","elements":[]}`,
			id, Workspace, name, typ)
	}
	files := map[string]string{
		"Files/Config/data_agent.json":                                      `{"$schema":"2.1.0"}`,
		"Files/Config/publish_info.json":                                    `{"$schema":"1.0.0","description":"first publish"}`,
		"Files/Config/draft/stage_config.json":                              `{"$schema":"1.0.0","aiInstructions":"draft instructions"}`,
		"Files/Config/draft/semantic_model-Sales Model/datasource.json":     ds(Model, "Sales Model", "semantic_model"),
		"Files/Config/published/stage_config.json":                          `{"$schema":"1.0.0","aiInstructions":"Use fiscal years that start in July."}`,
		"Files/Config/published/semantic_model-Sales Model/datasource.json": ds(Model, "Sales Model", "semantic_model"),
		"Files/Config/published/semantic_model-Sales Model/fewshots.json": `{"$schema":"1.0.0","fewShots":[
			{"id":"a1","question":"What was revenue in fiscal 2026?","query":"EVALUATE ROW(\"v\", CALCULATE([Revenue], 'Date'[Fiscal Year] = \"FY2026\"))"},
			{"id":"a2","question":"How many orders did we get from Germany?","query":"EVALUATE ROW(\"v\", CALCULATE([Orders], 'Customer'[Country] = \"Germany\"))"}]}`,
		"Files/Config/published/lakehouse-tables-SalesLH/datasource.json": ds(Lakehouse, "SalesLH", "lakehouse-tables"),
		"Files/Config/published/lakehouse-tables-SalesLH/fewshots.json": `{"$schema":"1.0.0","fewShots":[
			{"id":"b1","question":"How many rows are in the returns table?","query":"SELECT COUNT(*) FROM dbo.returns"}]}`,
		"Files/Config/published/kusto-Logs/datasource.json": ds(KQLDatabase, "Logs", "kusto"),
		"Files/Config/published/kusto-Logs/fewshots.json":   `{"$schema":"1.0.0","fewShots":[{"id":"c1","question":"How many errors today?","query":"Logs | where Level == 'Error' | count"}]}`,
	}
	var out []map[string]string
	for p, v := range files {
		out = append(out, map[string]string{"path": p, "payload": b64(v), "payloadType": "InlineBase64"})
	}
	return out
}
