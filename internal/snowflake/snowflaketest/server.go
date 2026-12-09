// Package snowflaketest is a fake Snowflake account for tests. Its
// requests and answers follow the shapes in the official docs: the SQL API
// (POST /api/v2/statements, 200, 202 and 422 answers, values as text) and
// the Cortex Analyst REST API (POST /api/v2/cortex/analyst/message).
//
// Statements aren't run. A one-number query gets a number made from a hash
// of its text, so the same question always has the same answer; a few query
// shapes (semantic view YAML, INFORMATION_SCHEMA, date range, sample values,
// top lists) get table answers.
package snowflaketest

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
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
	"time"

	"github.com/countermark-dev/countermark/internal/snowflake"
)

// Names of the fake objects.
const (
	Account = "TESTORG-TESTACCT"
	User    = "CM_TESTER"
	Token   = "test-token"
	View    = "SALES.PUBLIC.ORDERS_SV"
	// FinanceView is a second semantic view that also has a revenue metric.
	FinanceView = "FINANCE.PUBLIC.REVENUE_SV"
	Schema      = "SALES.RAW"
	Stage       = "@SALES.PUBLIC.MODELS/orders.yaml"
	Warehouse   = "COMPUTE_WH"
	Role        = "ANALYST"
)

// Reply is what the fake Cortex Analyst says.
type Reply struct {
	Text        string
	SQL         string
	Suggestions []string
	Verified    string
}

// Server is the fake.
type Server struct {
	*httptest.Server
	// Answer is Analyst's reply to a question.
	Answer func(question string) Reply
	// Key, when set, is the public key JWTs are checked with.
	Key *rsa.PublicKey
	// DenyView refuses the semantic views, as for a role with no privilege on them.
	DenyView bool
	// NoCortexRole leaves out the Cortex database roles.
	NoCortexRole bool
	// FailSQL makes statements that contain it fail.
	FailSQL string
	// Slow makes statements answer 202 first, to test polling.
	Slow bool
	// Partitioned splits results of more than one row into two partitions.
	Partitioned bool
	// Throttle answers this many API calls with 429 first.
	Throttle atomic.Int32
	// Values overrides the hashed answer for a statement (whitespace collapsed).
	Values map[string]float64

	mu         sync.Mutex
	Statements []string
	Asked      []string
	Targets    []string
	Headers    []http.Header
	stmts      map[string]map[string]any
	parts      map[string][][]*string
	n          int
}

// New starts a fake.
func New(t testing.TB) *Server {
	s := &Server{Values: map[string]float64{}, stmts: map[string]map[string]any{}, parts: map[string][][]*string{}}
	s.Answer = func(string) Reply { return Reply{Text: "I can't answer that from this semantic view."} }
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
	writeJSON(w, code, map[string]any{"code": errCode, "message": message})
}

var reStmt = regexp.MustCompile(`^/api/v2/statements/([^/]+)$`)
var reCancel = regexp.MustCompile(`^/api/v2/statements/([^/]+)/cancel$`)

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		apiError(w, 401, "390144", "JWT token is invalid.")
		return
	}
	s.mu.Lock()
	s.Headers = append(s.Headers, r.Header.Clone())
	s.mu.Unlock()
	if r.Header.Get("User-Agent") == "" {
		apiError(w, 400, "390100", "User-Agent header is required.")
		return
	}
	if s.Throttle.Load() > 0 {
		s.Throttle.Add(-1)
		w.Header().Set("Retry-After", "1")
		apiError(w, 429, "390505", "Too many requests.")
		return
	}
	p := r.URL.Path
	switch {
	case p == "/api/v2/statements" && r.Method == http.MethodPost:
		s.execute(w, r)
	case reCancel.MatchString(p):
		writeJSON(w, 200, map[string]any{"code": "000604", "sqlState": "57014", "message": "SQL execution canceled"})
	case reStmt.MatchString(p) && r.Method == http.MethodGet:
		h := reStmt.FindStringSubmatch(p)[1]
		s.mu.Lock()
		res, ok := s.stmts[h]
		part := s.parts[h]
		s.mu.Unlock()
		switch {
		case !ok:
			writeJSON(w, 422, map[string]any{"code": "000709", "message": "Statement not found.", "sqlState": "02000", "statementHandle": h})
		case r.URL.Query().Get("partition") == "1":
			writeJSON(w, 200, map[string]any{"data": part})
		default:
			writeJSON(w, 200, res)
		}
	case p == "/api/v2/cortex/analyst/message" && r.Method == http.MethodPost:
		s.analyst(w, r)
	default:
		apiError(w, 404, "", "No API found for "+r.Method+" "+p)
	}
}

// authorized takes the test token, or a key-pair JWT signed by Key for
// the fake account and user.
func (s *Server) authorized(r *http.Request) bool {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	if r.Header.Get("X-Snowflake-Authorization-Token-Type") != snowflake.TypeKeyPair {
		return tok == Token
	}
	if s.Key == nil {
		return false
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(s.Key, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var c struct {
		Iss, Sub string
		Iat, Exp int64
	}
	if json.Unmarshal(b, &c) != nil {
		return false
	}
	fp, _ := snowflake.Fingerprint(s.Key)
	now := time.Now().Unix()
	return c.Sub == Account+"."+User && c.Iss == c.Sub+"."+fp && c.Exp-c.Iat <= 3600 && c.Exp > now
}

// ViewYAML is the fake semantic view's YAML, as
// SYSTEM$READ_YAML_FROM_SEMANTIC_VIEW gives it.
const ViewYAML = `name: orders_sv
description: Orders and the customers who placed them
tables:
  - name: orders
    base_table:
      database: SALES
      schema: RAW
      table: ORDERS
    primary_key:
      columns: [order_id]
    time_dimensions:
      - name: order_date
        expr: o_orderdate
        data_type: DATE
    dimensions:
      - name: order_id
        expr: o_orderkey
        data_type: NUMBER(38,0)
      - name: customer_key
        expr: o_custkey
        data_type: NUMBER(38,0)
      - name: category
        expr: p_category
        data_type: VARCHAR(16777216)
    facts:
      - name: order_total
        expr: o_totalprice
        data_type: NUMBER(12,2)
    metrics:
      - name: revenue
        description: Money from orders, after discounts
        expr: SUM(orders.order_total)
      - name: order_count
        expr: COUNT(orders.order_id)
      - name: secret_margin
        access_modifier: private_access
        expr: SUM(orders.order_total) * 0.3
  - name: customers
    base_table:
      database: SALES
      schema: RAW
      table: CUSTOMERS
    primary_key:
      columns: [customer_key]
    dimensions:
      - name: customer_key
        expr: c_custkey
        data_type: NUMBER(38,0)
      - name: country
        expr: c_country
        data_type: VARCHAR(16777216)
        synonyms: [nation]
    metrics:
      - name: customer_count
        expr: COUNT(customers.customer_key)
relationships:
  - name: orders_to_customers
    left_table: orders
    right_table: customers
    relationship_columns:
      - left_column: customer_key
        right_column: customer_key
metrics:
  - name: average_order
    expr: orders.revenue / orders.order_count
verified_queries:
  - name: germany_orders_2025
    question: How many orders came from Germany in 2025?
    sql: |
      SELECT COUNT(o.order_id) AS orders
      FROM __orders AS o
      JOIN __customers AS c ON o.customer_key = c.customer_key
      WHERE c.country = 'Germany' AND YEAR(o.order_date) = 2025
    verified_at: 1767225600
    verified_by: Data team
  - name: revenue_2025
    question: What was total revenue in 2025?
    sql: SELECT SUM(order_total) FROM __orders WHERE YEAR(order_date) = 2025
    verified_at: 1767225600
    verified_by: Data team
`

// FinanceYAML is the second view's YAML: revenue booked by finance.
const FinanceYAML = `name: revenue_sv
tables:
  - name: ledger
    base_table:
      database: FINANCE
      schema: RAW
      table: LEDGER
    time_dimensions:
      - name: booked_date
        expr: booked_on
        data_type: DATE
    dimensions:
      - name: region
        expr: region
        data_type: VARCHAR
    facts:
      - name: amount
        expr: amount
        data_type: NUMBER(12,2)
    metrics:
      - name: revenue
        expr: SUM(ledger.amount)
`

type column struct{ name, typ string }

var (
	reYAML  = regexp.MustCompile(`^SELECT SYSTEM\$READ_YAML_FROM_SEMANTIC_VIEW\('(.+)'\) AS y$`)
	reDim   = regexp.MustCompile(`DIMENSIONS ([A-Za-z_.]+) AS v`)
	reDist  = regexp.MustCompile(`(?m)^SELECT DISTINCT (\S+) AS v`)
	spaceRe = regexp.MustCompile(`\s+`)
)

// Values the fake knows for sample queries, by dimension or column name.
var columnValues = map[string][]string{
	"country":  {"United States", "Germany", "United Kingdom", "France", "Canada"},
	"category": {"Bikes", "Accessories", "Clothing", "Components"},
	"region":   {"EMEA", "Americas", "APAC", "LATAM"},
	"REASON":   {"Damaged", "Late", "Wrong size"},
}

// Num is the fake's answer for a statement.
func (s *Server) Num(stmt string) float64 {
	k := strings.TrimSpace(spaceRe.ReplaceAllString(stmt, " "))
	if v, ok := s.Values[k]; ok {
		return v
	}
	h := sha256.Sum256([]byte(k))
	return float64(binary.BigEndian.Uint32(h[:4])%900000+1000) / 10
}

func (s *Server) execute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Statement  string            `json:"statement"`
		Timeout    int               `json:"timeout"`
		Warehouse  string            `json:"warehouse"`
		Role       string            `json:"role"`
		Parameters map[string]string `json:"parameters"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Statement == "" {
		apiError(w, 400, "390142", "statement is required")
		return
	}
	if r.URL.Query().Get("requestId") == "" {
		apiError(w, 400, "390142", "requestId is required by this fake")
		return
	}
	q := strings.TrimSpace(body.Statement)
	s.mu.Lock()
	s.Statements = append(s.Statements, q)
	s.n++
	h := fmt.Sprintf("01b2c3d4-0000-%04d-0000-000000000000", s.n)
	s.mu.Unlock()
	if body.Warehouse != "" && body.Warehouse != Warehouse {
		writeJSON(w, 422, map[string]any{"code": "000606", "sqlState": "57P03", "statementHandle": h,
			"message": "No active warehouse selected in the current session.  Select an active warehouse with the 'use warehouse' command."})
		return
	}
	code, res := s.run(h, q, body.Role)
	if code != 200 {
		writeJSON(w, code, res)
		return
	}
	if s.Slow {
		s.mu.Lock()
		s.stmts[h] = res
		s.mu.Unlock()
		writeJSON(w, 202, map[string]any{"code": "333334", "message": "Asynchronous execution in progress. Use provided query id to perform query monitoring and management.",
			"statementHandle": h, "statementStatusUrl": "/api/v2/statements/" + h})
		return
	}
	writeJSON(w, 200, res)
}

func failed(h, code, state, msg string) (int, map[string]any) {
	return 422, map[string]any{"code": code, "sqlState": state, "message": msg, "statementHandle": h}
}

func (s *Server) succeeded(h string, cols []column, rows [][]any) (int, map[string]any) {
	var rt []any
	for _, c := range cols {
		rt = append(rt, map[string]any{"name": c.name, "type": c.typ, "nullable": true, "scale": 0, "precision": 38})
	}
	data := [][]*string{}
	for _, r := range rows {
		var out []*string
		for _, v := range r {
			switch t := v.(type) {
			case nil:
				out = append(out, nil)
			case float64:
				x := fmt.Sprintf("%g", t)
				out = append(out, &x)
			default:
				x := fmt.Sprint(t)
				out = append(out, &x)
			}
		}
		data = append(data, out)
	}
	parts := []any{map[string]any{"rowCount": len(data), "uncompressedSize": 100}}
	if s.Partitioned && len(data) > 1 {
		half := len(data) / 2
		s.mu.Lock()
		s.parts[h] = data[half:]
		s.stmts[h] = map[string]any{}
		s.mu.Unlock()
		data = data[:half]
		parts = []any{map[string]any{"rowCount": half}, map[string]any{"rowCount": len(rows) - half}}
	}
	return 200, map[string]any{"code": "090001", "sqlState": "00000", "message": "Statement executed successfully.",
		"statementHandle": h, "statementStatusUrl": "/api/v2/statements/" + h, "createdOn": time.Now().UnixMilli(),
		"resultSetMetaData": map[string]any{"numRows": len(rows), "format": "jsonv2", "rowType": rt, "partitionInfo": parts},
		"data":              data}
}

func days(y int, m time.Month, d int) string {
	return fmt.Sprint(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

func (s *Server) run(h, q, role string) (int, map[string]any) {
	if s.FailSQL != "" && strings.Contains(q, s.FailSQL) {
		return failed(h, "000904", "42000", "SQL compilation error: error line 1 at position 7\ninvalid identifier '"+s.FailSQL+"'")
	}
	if m := reYAML.FindStringSubmatch(q); m != nil {
		name := strings.ToUpper(strings.ReplaceAll(m[1], "''", "'"))
		var y string
		switch name {
		case View:
			y = ViewYAML
		case FinanceView:
			y = FinanceYAML
		}
		if y == "" || s.DenyView {
			return failed(h, "002003", "02000", "SQL compilation error:\nSemantic view '"+name+"' does not exist or not authorized.")
		}
		return s.succeeded(h, []column{{"Y", "text"}}, [][]any{{y}})
	}
	switch {
	case strings.HasPrefix(q, "SELECT CURRENT_USER()"):
		if role == "" {
			role = "PUBLIC"
		}
		return s.succeeded(h, []column{{"U", "text"}, {"R", "text"}, {"W", "text"}}, [][]any{{User, role, Warehouse}})
	case strings.Contains(q, "IS_DATABASE_ROLE_IN_SESSION"):
		has := fmt.Sprint(!s.NoCortexRole)
		return s.succeeded(h, []column{{"A", "boolean"}, {"B", "boolean"}}, [][]any{{has, "false"}})
	case strings.Contains(q, "INFORMATION_SCHEMA.COLUMNS"):
		if !strings.Contains(q, "table_schema = 'RAW'") || !strings.HasPrefix(strings.Split(q, "\n")[1], "FROM SALES.") {
			return s.succeeded(h, []column{{"TABLE_NAME", "text"}, {"COLUMN_NAME", "text"}, {"DATA_TYPE", "text"}}, nil)
		}
		return s.succeeded(h, []column{{"TABLE_NAME", "text"}, {"COLUMN_NAME", "text"}, {"DATA_TYPE", "text"}}, [][]any{
			{"RETURNS", "RETURN_ID", "NUMBER"}, {"RETURNS", "ORDER_ID", "NUMBER"}, {"RETURNS", "AMOUNT", "NUMBER"}, {"RETURNS", "REASON", "TEXT"}})
	case strings.HasPrefix(q, "LIST @"):
		if s.DenyView {
			return failed(h, "002003", "02000", "SQL compilation error:\nStage 'SALES.PUBLIC.MODELS' does not exist or not authorized.")
		}
		return s.succeeded(h, []column{{"name", "text"}, {"size", "fixed"}}, [][]any{{"models/orders.yaml", 2048.0}})
	case strings.Contains(q, " AS first, MAX("):
		return s.succeeded(h, []column{{"FIRST", "date"}, {"LAST", "date"}}, [][]any{{days(2024, 7, 1), days(2026, 12, 31)}})
	case strings.Contains(q, " IS NOT NULL\nLIMIT ") || strings.Contains(q, "WHERE v IS NOT NULL"):
		col := ""
		if m := reDim.FindStringSubmatch(q); m != nil {
			col = m[1][strings.LastIndex(m[1], ".")+1:]
		} else if m := reDist.FindStringSubmatch(q); m != nil {
			col = strings.Trim(m[1][strings.LastIndex(m[1], ".")+1:], `"`)
		}
		var rows [][]any
		for _, v := range columnValues[col] {
			rows = append(rows, []any{v})
		}
		return s.succeeded(h, []column{{"V", "text"}}, rows)
	case strings.HasPrefix(q, "SELECT name, v"):
		return s.succeeded(h, []column{{"NAME", "text"}, {"V", "fixed"}}, [][]any{{"Bikes", 300.0}, {"Components", 200.0}, {"Clothing", 100.0}})
	case strings.HasPrefix(q, "SELECT\n  (") && strings.Contains(q, ") AS v0"):
		subs := splitBatch(q)
		var cols []column
		var row []any
		for i, sub := range subs {
			cols = append(cols, column{fmt.Sprintf("V%d", i), "fixed"})
			row = append(row, s.Num(sub))
		}
		return s.succeeded(h, cols, [][]any{row})
	}
	return s.succeeded(h, []column{{"V", "fixed"}}, [][]any{{s.Num(q)}})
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
			if c == '\'' {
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

func (s *Server) analyst(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
		SemanticView      string `json:"semantic_view"`
		SemanticModelFile string `json:"semantic_model_file"`
		SemanticModel     string `json:"semantic_model"`
		Stream            bool   `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) == 0 {
		apiError(w, 400, "", "messages is required")
		return
	}
	targets := 0
	for _, t := range []string{body.SemanticView, body.SemanticModelFile, body.SemanticModel} {
		if t != "" {
			targets++
		}
	}
	last := body.Messages[len(body.Messages)-1]
	if targets != 1 || last.Role != "user" || len(last.Content) != 1 || last.Content[0].Type != "text" || body.Stream {
		apiError(w, 400, "", "the request doesn't match the documented shape")
		return
	}
	if s.NoCortexRole {
		apiError(w, 403, "", "Insufficient privileges: the role needs the SNOWFLAKE.CORTEX_USER or SNOWFLAKE.CORTEX_ANALYST_USER database role.")
		return
	}
	if body.SemanticView != "" && (s.DenyView || strings.ToUpper(body.SemanticView) != View) {
		apiError(w, 400, "", "Semantic view '"+body.SemanticView+"' does not exist or not authorized.")
		return
	}
	q := last.Content[0].Text
	rep := s.Answer(q)
	s.mu.Lock()
	s.Asked = append(s.Asked, q)
	s.Targets = append(s.Targets, body.SemanticView+body.SemanticModelFile)
	s.n++
	id := fmt.Sprintf("req-%d", s.n)
	s.mu.Unlock()
	var content []any
	if rep.Text != "" {
		content = append(content, map[string]any{"type": "text", "text": rep.Text})
	}
	if rep.SQL != "" {
		var vq any
		if rep.Verified != "" {
			vq = map[string]any{"name": rep.Verified, "question": q, "sql": rep.SQL, "verified_at": 1767225600, "verified_by": "Data team"}
		}
		content = append(content, map[string]any{"type": "sql", "statement": rep.SQL, "confidence": map[string]any{"verified_query_used": vq}})
	}
	if len(rep.Suggestions) > 0 {
		content = append(content, map[string]any{"type": "suggestions", "suggestions": rep.Suggestions})
	}
	writeJSON(w, 200, map[string]any{"request_id": id, "message": map[string]any{"role": "analyst", "content": content},
		"warnings": []any{}, "response_metadata": map[string]any{"model_names": []string{"fake-model"}, "question_category": "CLEAR_SQL"}})
}
