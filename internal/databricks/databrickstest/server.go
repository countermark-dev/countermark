// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package databrickstest is a fake Databricks workspace for tests. Its
// requests and answers follow the shapes in the official REST reference:
// Genie spaces and conversations, AI/BI dashboards (the Lakeview API), SQL
// statements, SQL warehouses and the workspace OAuth token endpoint.
//
// Statements aren't run. A one-number query gets a number made from a hash
// of its text, so the same question always has the same answer; a few query
// shapes (DESCRIBE, SHOW TABLES, date range, sample values, top lists) get
// table answers.
package databrickstest

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/countermark-dev/countermark/internal/netx/netxtest"
)

// IDs of the fake objects.
const (
	Space     = "01ef0123456789abcdef0123456789ab"
	Warehouse = "abcdef0123456789"
	View      = "main.sales.orders_mv"
	Tables    = "main.sales.returns"
	// FinanceView is a second metric view that also has a Revenue measure.
	FinanceView = "main.finance.revenue_mv"
	Token       = "test-token"
)

// Reply is what the fake Genie says.
type Reply struct {
	Text string
	SQL  string
	// Value, when set, is the one value the query returns.
	Value *float64
}

// Server is the fake.
type Server struct {
	// Drops drops connections on purpose, with no answer.
	Drops netxtest.Plan
	*httptest.Server
	// Answer is Genie's reply to a question.
	Answer func(question string) Reply
	// DenySetup refuses include_serialized_space, as for someone without CAN EDIT.
	DenySetup bool
	// ViewsInTables lists the metric view under data_sources.tables, as
	// spaces saved in the newer setup format do, instead of metric_views.
	ViewsInTables bool
	// DenySpace refuses the space, as for someone without CAN VIEW.
	DenySpace bool
	// FailSQL makes statements that contain it fail.
	FailSQL string
	// Slow makes statements answer RUNNING first, to test polling.
	Slow bool
	// WarehouseState is the warehouse's state: RUNNING unless set.
	WarehouseState string
	// Throttle answers this many API calls with 429 first.
	Throttle atomic.Int32
	// RateLimit makes this many Genie questions fail as rate limited.
	RateLimit atomic.Int32
	// DenyDelete answers conversation deletes with 403.
	DenyDelete atomic.Bool
	// ThrottleDelete answers this many conversation deletes with 429.
	ThrottleDelete atomic.Int32
	// Values overrides the hashed answer for a statement (whitespace collapsed).
	Values map[string]float64
	// DenyDashboard refuses the dashboard, as for someone it isn't shared with.
	DenyDashboard bool
	// DashboardJSON replaces the fake dashboard's definition.
	DashboardJSON map[string]any
	// DashboardReads counts reads of the dashboard.
	DashboardReads atomic.Int32

	mu         sync.Mutex
	Statements []string
	Asked      []string
	Deleted    int
	Polls      int
	TokenCalls []string // grant types
	msgs       map[string]*msg
	stmts      map[string]map[string]any
	n          int
}

type msg struct {
	question string
	reply    Reply
	polls    int
	failType string
}

// New starts a fake.
func New(t testing.TB) *Server {
	s := &Server{Values: map[string]float64{}, msgs: map[string]*msg{}, stmts: map[string]map[string]any{}}
	s.Answer = func(string) Reply { return Reply{Text: "I don't know."} }
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, code int, errCode, message string) {
	writeJSON(w, code, map[string]any{"error_code": errCode, "message": message})
}

var (
	reSpace   = regexp.MustCompile(`^/api/2.0/genie/spaces/([^/]+)$`)
	reStart   = regexp.MustCompile(`^/api/2.0/genie/spaces/([^/]+)/start-conversation$`)
	reConv    = regexp.MustCompile(`^/api/2.0/genie/spaces/([^/]+)/conversations/([^/]+)$`)
	reMessage = regexp.MustCompile(`^/api/2.0/genie/spaces/([^/]+)/conversations/([^/]+)/messages/([^/]+)$`)
	reResult  = regexp.MustCompile(`^/api/2.0/genie/spaces/([^/]+)/conversations/([^/]+)/messages/([^/]+)/attachments/([^/]+)/query-result$`)
	reWh      = regexp.MustCompile(`^/api/2.0/sql/warehouses/([^/]+)$`)
	reStmt    = regexp.MustCompile(`^/api/2.0/sql/statements/([^/]+)$`)
	reCancel  = regexp.MustCompile(`^/api/2.0/sql/statements/([^/]+)/cancel$`)
)

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if s.Drops.Take(w, r) {
		return
	}
	p := r.URL.Path
	if p == "/oidc/v1/token" {
		s.token(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+Token {
		apiError(w, 401, "UNAUTHENTICATED", "Invalid access token.")
		return
	}
	if s.Throttle.Load() > 0 {
		s.Throttle.Add(-1)
		w.Header().Set("Retry-After", "2")
		apiError(w, 429, "REQUEST_LIMIT_EXCEEDED", "Too many requests.")
		return
	}
	switch {
	case p == "/api/2.0/genie/spaces" && r.Method == http.MethodGet:
		if r.URL.Query().Get("page_token") == "" {
			writeJSON(w, 200, map[string]any{"spaces": []any{map[string]any{"space_id": "99990000000000000000000000000000", "title": "Marketing"}}, "next_page_token": "p2"})
			return
		}
		if s.DenySpace {
			writeJSON(w, 200, map[string]any{"spaces": []any{}})
			return
		}
		writeJSON(w, 200, map[string]any{"spaces": []any{s.spaceJSON(false)}})
	case reStart.MatchString(p) && r.Method == http.MethodPost:
		s.start(w, r)
	case reMessage.MatchString(p) && r.Method == http.MethodGet:
		s.message(w, reMessage.FindStringSubmatch(p)[3])
	case reResult.MatchString(p):
		s.queryResult(w, reResult.FindStringSubmatch(p)[3])
	case reConv.MatchString(p) && r.Method == http.MethodDelete:
		if s.DenyDelete.Load() {
			apiError(w, 403, "PERMISSION_DENIED", "You can't delete this conversation.")
			return
		}
		if s.ThrottleDelete.Load() > 0 {
			s.ThrottleDelete.Add(-1)
			apiError(w, 429, "REQUEST_LIMIT_EXCEEDED", "Too many requests.")
			return
		}
		s.mu.Lock()
		s.Deleted++
		s.mu.Unlock()
		writeJSON(w, 200, map[string]any{})
	case reSpace.MatchString(p) && r.Method == http.MethodGet:
		if reSpace.FindStringSubmatch(p)[1] != Space {
			apiError(w, 404, "RESOURCE_DOES_NOT_EXIST", "Space not found.")
			return
		}
		setup := r.URL.Query().Get("include_serialized_space") == "true"
		if s.DenySpace || (setup && s.DenySetup) {
			apiError(w, 403, "PERMISSION_DENIED", "You do not have permission to access this space.")
			return
		}
		writeJSON(w, 200, s.spaceJSON(setup))
	case reDashboard.MatchString(p):
		s.DashboardReads.Add(1)
		s.dashboard(w, r, reDashboard.FindStringSubmatch(p)[1])
	case reWh.MatchString(p):
		st := s.WarehouseState
		if st == "" {
			st = "RUNNING"
		}
		writeJSON(w, 200, map[string]any{"id": Warehouse, "name": "Shared", "state": st, "warehouse_type": "PRO",
			"enable_serverless_compute": true, "auto_stop_mins": 10, "health": map[string]any{"status": "HEALTHY"}})
	case p == "/api/2.0/sql/statements" && r.Method == http.MethodPost:
		s.execute(w, r)
	case reCancel.MatchString(p):
		writeJSON(w, 200, map[string]any{})
	case reStmt.MatchString(p) && r.Method == http.MethodGet:
		s.mu.Lock()
		res, ok := s.stmts[reStmt.FindStringSubmatch(p)[1]]
		s.mu.Unlock()
		if !ok {
			apiError(w, 404, "NOT_FOUND", "The statement was not found.")
			return
		}
		writeJSON(w, 200, res)
	default:
		apiError(w, 404, "ENDPOINT_NOT_FOUND", "No API found for "+r.Method+" "+p)
	}
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	gt := r.PostForm.Get("grant_type")
	s.mu.Lock()
	s.TokenCalls = append(s.TokenCalls, gt)
	s.mu.Unlock()
	switch gt {
	case "client_credentials":
		id, secret, ok := r.BasicAuth()
		if !ok || id != "sp-id" || secret != "sp-secret" {
			writeJSON(w, 401, map[string]any{"error": "invalid_client", "error_description": "Client authentication failed"})
			return
		}
		writeJSON(w, 200, map[string]any{"access_token": Token, "token_type": "Bearer", "expires_in": 3600, "scope": "all-apis"})
	case "refresh_token":
		if r.PostForm.Get("refresh_token") != "refresh-1" {
			writeJSON(w, 400, map[string]any{"error": "invalid_grant", "error_description": "Refresh token is invalid"})
			return
		}
		writeJSON(w, 200, map[string]any{"access_token": Token, "refresh_token": "refresh-1", "token_type": "Bearer", "expires_in": 3600})
	case "authorization_code":
		if r.PostForm.Get("code") != "code-1" || r.PostForm.Get("client_id") != "databricks-cli" || len(r.PostForm.Get("code_verifier")) < 43 {
			writeJSON(w, 400, map[string]any{"error": "invalid_grant", "error_description": "Bad code"})
			return
		}
		writeJSON(w, 200, map[string]any{"access_token": Token, "refresh_token": "refresh-1", "token_type": "Bearer", "expires_in": 3600})
	default:
		writeJSON(w, 400, map[string]any{"error": "unsupported_grant_type"})
	}
}

func (s *Server) spaceJSON(setup bool) map[string]any {
	m := map[string]any{"space_id": Space, "title": "Sales Genie", "description": "Orders and returns", "warehouse_id": Warehouse}
	if setup {
		st := SetupJSON()
		if s.ViewsInTables {
			ds := st["data_sources"].(map[string]any)
			ds["tables"] = append(ds["tables"].([]any), ds["metric_views"].([]any)...)
			delete(ds, "metric_views")
		}
		b, _ := json.Marshal(st)
		m["serialized_space"] = string(b)
		m["etag"] = "e1"
	}
	return m
}

// SetupJSON is the fake space's serialized setup.
func SetupJSON() map[string]any {
	return map[string]any{
		"version": 2,
		"config":  map[string]any{"sample_questions": []any{map[string]any{"id": "0a", "question": []string{"What was revenue last year?"}}}},
		"data_sources": map[string]any{
			"tables":       []any{map[string]any{"identifier": Tables}},
			"metric_views": []any{map[string]any{"identifier": View}},
		},
		"instructions": map[string]any{
			"example_question_sqls": []any{
				map[string]any{"id": "1a", "question": []string{"How many orders came from Germany in 2025?"},
					"sql": []string{"SELECT MEASURE(`Orders`) AS orders\n", "FROM main.sales.orders_mv\n", "WHERE `Country` = 'Germany' AND YEAR(`Order Date`) = 2025"}},
				map[string]any{"id": "1b", "question": []string{"Revenue for a region"},
					"sql":        []string{"SELECT MEASURE(`Revenue`) FROM main.sales.orders_mv WHERE `Region` = :region"},
					"parameters": []any{map[string]any{"name": "region", "type_hint": "STRING"}}},
			},
		},
		"benchmarks": map[string]any{"questions": []any{
			map[string]any{"id": "2a", "question": []string{"What was total revenue in 2025?"},
				"answer": []any{map[string]any{"format": "SQL", "content": []string{"SELECT MEASURE(`Revenue`) FROM main.sales.orders_mv WHERE YEAR(`Order Date`) = 2025"}}}},
		}},
	}
}

// ViewYAML is the fake metric view's definition.
const ViewYAML = `version: 1.1
source: main.sales.orders
fields:
  - name: Order Date
    expr: o_orderdate
  - name: Country
    expr: c_country
    synonyms: [nation]
  - name: Category
    expr: p_category
  - name: Customer Key
    expr: o_custkey
measures:
  - name: Revenue
    expr: SUM(o_totalprice)
    comment: Money from orders, after discounts
    format:
      type: currency
      currency_code: USD
  - name: Orders
    expr: COUNT(1)
  - name: Average Order
    expr: AVG(o_totalprice)
`

// FinanceYAML is the second view's definition: Revenue booked by finance.
const FinanceYAML = `version: 1.1
source: main.finance.ledger
fields:
  - name: Booked Date
    expr: booked_on
  - name: Region
    expr: region
measures:
  - name: Revenue
    expr: SUM(amount)
    format:
      type: currency
`

func (s *Server) describe(name string) (map[string]any, bool) {
	col := func(n, t string, measure bool) map[string]any {
		return map[string]any{"name": n, "type": map[string]any{"name": t}, "nullable": true, "is_measure": measure}
	}
	switch strings.ReplaceAll(name, "`", "") {
	case View:
		return map[string]any{"table_name": "orders_mv", "catalog_name": "main", "schema_name": "sales", "type": "METRIC_VIEW",
			"language": "YAML", "view_text": ViewYAML, "columns": []any{
				col("Order Date", "date", false), col("Country", "string", false), col("Category", "string", false),
				col("Customer Key", "bigint", false), col("Revenue", "decimal", true), col("Orders", "bigint", true), col("Average Order", "double", true)}}, true
	case FinanceView:
		return map[string]any{"table_name": "revenue_mv", "type": "METRIC_VIEW", "language": "YAML", "view_text": FinanceYAML,
			"columns": []any{col("Booked Date", "date", false), col("Region", "string", false), col("Revenue", "decimal", true)}}, true
	case Tables:
		return map[string]any{"table_name": "returns", "type": "MANAGED", "columns": []any{
			col("return_id", "bigint", false), col("order_id", "bigint", false), col("amount", "decimal", false), col("reason", "string", false)}}, true
	}
	return nil, false
}

var (
	reDescribe = regexp.MustCompile(`(?s)^DESCRIBE TABLE EXTENDED (.+) AS JSON$`)
	reShow     = regexp.MustCompile(`^SHOW TABLES IN (.+)$`)
	space      = regexp.MustCompile(`\s+`)
)

// Values the fake knows for sample queries.
var columnValues = map[string][]string{
	"Country":  {"United States", "Germany", "United Kingdom", "France", "Canada"},
	"Category": {"Bikes", "Accessories", "Clothing", "Components"},
	"reason":   {"Damaged", "Late", "Wrong size"},
	"Region":   {"EMEA", "Americas", "APAC", "LATAM"},
}

// Num is the fake's answer for a statement.
func (s *Server) Num(stmt string) float64 {
	k := strings.TrimSpace(space.ReplaceAllString(stmt, " "))
	if v, ok := s.Values[k]; ok {
		return v
	}
	h := sha256.Sum256([]byte(k))
	return float64(binary.BigEndian.Uint32(h[:4])%900000+1000) / 10
}

type column struct{ name, typ string }

func (s *Server) execute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Statement   string `json:"statement"`
		WarehouseID string `json:"warehouse_id"`
		WaitTimeout string `json:"wait_timeout"`
		Format      string `json:"format"`
		Disposition string `json:"disposition"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Statement == "" || body.WarehouseID == "" {
		apiError(w, 400, "INVALID_PARAMETER_VALUE", "statement and warehouse_id are required")
		return
	}
	if body.WarehouseID != Warehouse {
		apiError(w, 404, "RESOURCE_DOES_NOT_EXIST", "Warehouse not found")
		return
	}
	q := strings.TrimSpace(body.Statement)
	s.mu.Lock()
	s.Statements = append(s.Statements, q)
	s.n++
	id := fmt.Sprintf("stmt-%d", s.n)
	s.mu.Unlock()
	res := s.run(id, q)
	if s.Slow {
		s.mu.Lock()
		s.stmts[id] = res
		s.mu.Unlock()
		writeJSON(w, 200, map[string]any{"statement_id": id, "status": map[string]any{"state": "RUNNING"}})
		return
	}
	writeJSON(w, 200, res)
}

func failed(id, msg string) map[string]any {
	return map[string]any{"statement_id": id, "status": map[string]any{"state": "FAILED", "sql_state": "42P01",
		"error": map[string]any{"error_code": "BAD_REQUEST", "message": msg}}}
}

func succeeded(id string, cols []column, rows [][]any) map[string]any {
	var cs []any
	for i, c := range cols {
		cs = append(cs, map[string]any{"name": c.name, "type_name": c.typ, "type_text": strings.ToLower(c.typ), "position": i})
	}
	data := [][]any{}
	for _, r := range rows {
		var out []any
		for _, v := range r {
			switch t := v.(type) {
			case nil:
				out = append(out, nil)
			case float64:
				out = append(out, fmt.Sprintf("%g", t))
			default:
				out = append(out, fmt.Sprint(t))
			}
		}
		data = append(data, out)
	}
	return map[string]any{"statement_id": id, "status": map[string]any{"state": "SUCCEEDED"},
		"manifest": map[string]any{"format": "JSON_ARRAY", "schema": map[string]any{"column_count": len(cols), "columns": cs},
			"total_chunk_count": 1, "total_row_count": len(rows), "truncated": false},
		"result": map[string]any{"chunk_index": 0, "row_offset": 0, "row_count": len(rows), "data_array": data}}
}

func (s *Server) run(id, q string) map[string]any {
	if s.FailSQL != "" && strings.Contains(q, s.FailSQL) {
		return failed(id, "[UNRESOLVED_COLUMN] A column with name `"+s.FailSQL+"` cannot be resolved. SQLSTATE: 42703")
	}
	if res, ok := probe(id, q); ok {
		return res
	}
	if res, ok := s.topList(id, q); ok {
		return res
	}
	if m := reDescribe.FindStringSubmatch(q); m != nil {
		d, ok := s.describe(m[1])
		if !ok {
			return failed(id, "[TABLE_OR_VIEW_NOT_FOUND] The table or view "+m[1]+" cannot be found. SQLSTATE: 42P01")
		}
		b, _ := json.Marshal(d)
		return succeeded(id, []column{{"json_metadata", "STRING"}}, [][]any{{string(b)}})
	}
	if m := reShow.FindStringSubmatch(q); m != nil {
		if strings.ReplaceAll(m[1], "`", "") != "main.sales" {
			return failed(id, "[SCHEMA_NOT_FOUND] The schema cannot be found.")
		}
		return succeeded(id, []column{{"database", "STRING"}, {"tableName", "STRING"}, {"isTemporary", "BOOLEAN"}},
			[][]any{{"sales", "returns", "false"}, {"sales", "orders_mv", "false"}})
	}
	switch {
	case strings.HasPrefix(q, "SELECT MIN(d) AS first"):
		return succeeded(id, []column{{"first", "DATE"}, {"last", "DATE"}}, [][]any{{"2024-07-01", "2026-12-31"}})
	case strings.Contains(q, " AS v, MEASURE(") || strings.HasPrefix(q, "SELECT DISTINCT "):
		col := strings.Trim(strings.Fields(strings.TrimPrefix(strings.TrimPrefix(q, "SELECT DISTINCT "), "SELECT "))[0], "`")
		var rows [][]any
		for _, v := range columnValues[col] {
			rows = append(rows, []any{v, s.Num(v)})
		}
		return succeeded(id, []column{{"v", "STRING"}, {"m", "DOUBLE"}}, rows)
	case strings.Contains(q, " AS name, MEASURE("):
		return succeeded(id, []column{{"name", "STRING"}, {"v", "DOUBLE"}},
			[][]any{{"Bikes", 300.0}, {"Components", 200.0}, {"Clothing", 100.0}})
	case strings.HasPrefix(q, "SELECT\n  (") && strings.Contains(q, ") AS v0"):
		subs := splitBatch(q)
		var cols []column
		var row []any
		for i, sub := range subs {
			cols = append(cols, column{fmt.Sprintf("v%d", i), "DOUBLE"})
			row = append(row, s.Num(sub))
		}
		return succeeded(id, cols, [][]any{row})
	}
	return succeeded(id, []column{{"v", "DOUBLE"}}, [][]any{{s.Num(q)}})
}

// splitBatch reads the subqueries of "SELECT (q0) AS v0, (q1) AS v1".
func splitBatch(q string) []string {
	var out []string
	depth, start := 0, -1
	inStr := false
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case inStr:
			switch c {
			case '\\':
				i++
			case '\'':
				inStr = false
			}
		case c == '\'':
			inStr = true
		case c == '(':
			if depth == 0 {
				start = i + 1
			}
			depth++
		case c == ')':
			depth--
			if depth == 0 && start >= 0 {
				out = append(out, strings.TrimSpace(q[start:i]))
				start = -1
			}
		}
	}
	return out
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Content == "" {
		apiError(w, 400, "INVALID_PARAMETER_VALUE", "content is required")
		return
	}
	s.mu.Lock()
	s.n++
	conv, id := fmt.Sprintf("conv-%d", s.n), fmt.Sprintf("msg-%d", s.n)
	m := &msg{question: body.Content, reply: s.Answer(body.Content)}
	if s.RateLimit.Load() > 0 {
		s.RateLimit.Add(-1)
		m.failType = "RATE_LIMIT_EXCEEDED_GENERIC_EXCEPTION"
	}
	s.msgs[id] = m
	s.Asked = append(s.Asked, body.Content)
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"conversation_id": conv, "message_id": id,
		"conversation": map[string]any{"id": conv, "space_id": Space, "title": body.Content},
		"message":      map[string]any{"message_id": id, "conversation_id": conv, "space_id": Space, "content": body.Content, "status": "SUBMITTED"}})
}

func (s *Server) message(w http.ResponseWriter, id string) {
	s.mu.Lock()
	m, ok := s.msgs[id]
	if ok {
		m.polls++
		s.Polls++
	}
	s.mu.Unlock()
	if !ok {
		apiError(w, 404, "RESOURCE_DOES_NOT_EXIST", "Message not found.")
		return
	}
	out := map[string]any{"message_id": id, "space_id": Space, "content": m.question}
	switch {
	case m.polls == 1:
		out["status"] = "EXECUTING_QUERY"
	case m.failType != "":
		out["status"] = "FAILED"
		out["error"] = map[string]any{"error": "Rate limit exceeded. Try again later.", "type": m.failType}
	default:
		out["status"] = "COMPLETED"
		var att []any
		if m.reply.SQL != "" {
			att = append(att, map[string]any{"attachment_id": "att-q", "query": map[string]any{"title": "Query", "query": m.reply.SQL,
				"description": "", "statement_id": "s-" + id, "query_result_metadata": map[string]any{"row_count": 1, "is_truncated": false}}})
		}
		if m.reply.Text != "" {
			att = append(att, map[string]any{"attachment_id": "att-t", "text": map[string]any{"content": m.reply.Text, "purpose": "TEXT_ATTACHMENT_PURPOSE_ANSWER"}})
		}
		att = append(att, map[string]any{"attachment_id": "att-f", "text": map[string]any{"content": "Do you want this by month?", "purpose": "FOLLOW_UP_QUESTION"}})
		out["attachments"] = att
	}
	writeJSON(w, 200, out)
}

func (s *Server) queryResult(w http.ResponseWriter, id string) {
	s.mu.Lock()
	m, ok := s.msgs[id]
	s.mu.Unlock()
	if !ok || m.reply.SQL == "" {
		apiError(w, 404, "RESOURCE_DOES_NOT_EXIST", "Attachment not found.")
		return
	}
	v := s.Num(m.reply.SQL)
	if m.reply.Value != nil {
		v = *m.reply.Value
	}
	writeJSON(w, 200, map[string]any{"statement_response": succeeded("s-"+id, []column{{"value", "DOUBLE"}}, [][]any{{v}})})
}
