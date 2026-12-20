// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package kustotest is a fake Kusto and Log Analytics server for tests,
// built from the documented request and response shapes: the v2 query and
// v1 management endpoints of Kusto, and the query and metadata endpoints of
// the Log Analytics API. It records every request.
package kustotest

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Col is one column of an answer.
type Col struct{ Name, Type string }

// Table is one answer.
type Table struct {
	Columns []Col
	Rows    [][]any
}

// Error is a failed request: an HTTP status and a OneApi error, or, with
// Status 200, an error after the rows (a partial failure).
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Request is one request the server received.
type Request struct {
	Method, Path string
	DB, CSL      string
	Properties   map[string]any
	Header       http.Header
}

// Metadata is a Log Analytics workspace's metadata.
type Metadata struct {
	Tables    []MetaTable    `json:"tables"`
	Functions []MetaFunction `json:"functions"`
}

// MetaTable is one table in Metadata.
type MetaTable struct {
	Name    string `json:"name"`
	Columns []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"columns"`
}

// MetaFunction is one saved function in Metadata.
type MetaFunction struct {
	Name       string `json:"name"`
	Body       string `json:"body"`
	Parameters string `json:"parameters,omitempty"`
}

// NewMetaTable makes a metadata table from name, type pairs.
func NewMetaTable(name string, cols ...Col) MetaTable {
	t := MetaTable{Name: name}
	for _, c := range cols {
		t.Columns = append(t.Columns, struct {
			Name string `json:"name"`
			Type string `json:"type"`
		}{c.Name, c.Type})
	}
	return t
}

// Server answers with the funcs it's given. A nil func answers 404.
type Server struct {
	*httptest.Server
	// Query answers a query, on Kusto (db is the database) or Log
	// Analytics (db is the workspace ID).
	Query func(db, csl string) (*Table, error)
	// Mgmt answers a management command.
	Mgmt func(db, csl string) (*Table, error)
	// Meta answers a Log Analytics metadata request.
	Meta func(workspace string) (*Metadata, error)
	// Token, when set, is the bearer token every request must carry.
	Token string

	mu   sync.Mutex
	reqs []Request
}

// New starts a server. Close it when done.
func New() *Server {
	s := &Server{}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Requests lists what the server received, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request{}, s.reqs...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body struct {
		DB         string `json:"db"`
		CSL        string `json:"csl"`
		Query      string `json:"query"`
		Properties struct {
			Options map[string]any `json:"Options"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(b, &body)
	req := Request{Method: r.Method, Path: r.URL.Path, DB: body.DB, CSL: body.CSL, Properties: body.Properties.Options, Header: r.Header.Clone()}
	if body.Query != "" {
		req.CSL = body.Query
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) == 4 && parts[0] == "v1" && parts[1] == "workspaces" {
		req.DB = parts[2]
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	s.mu.Unlock()

	if s.Token != "" && r.Header.Get("Authorization") != "Bearer "+s.Token {
		writeError(w, &Error{Status: http.StatusUnauthorized, Code: "Unauthorized", Message: "the token is missing or wrong"}, false)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v2/rest/query" && s.Query != nil:
		t, err := s.Query(req.DB, req.CSL)
		writeV2(w, t, err)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/rest/mgmt" && s.Mgmt != nil:
		t, err := s.Mgmt(req.DB, req.CSL)
		if err != nil {
			writeError(w, err, false)
			return
		}
		writeJSON(w, map[string]any{"Tables": []any{v1Table(t)}})
	case r.Method == http.MethodPost && len(parts) == 4 && parts[3] == "query" && s.Query != nil:
		t, err := s.Query(req.DB, req.CSL)
		writeLogAnalytics(w, t, err)
	case r.Method == http.MethodGet && len(parts) == 4 && parts[3] == "metadata" && s.Meta != nil:
		m, err := s.Meta(req.DB)
		if err != nil {
			writeError(w, err, true)
			return
		}
		writeJSON(w, m)
	default:
		writeError(w, &Error{Status: http.StatusNotFound, Code: "NotFound", Message: r.Method + " " + r.URL.Path}, false)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func asError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Status: http.StatusBadRequest, Code: "BadRequest", Message: err.Error()}
}

func writeError(w http.ResponseWriter, err error, logAnalytics bool) {
	e := asError(err)
	status := e.Status
	if status == 0 || status == 200 {
		status = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if logAnalytics {
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": e.Code, "message": e.Message}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": e.Code, "message": e.Message, "@message": e.Message}})
}

func cols(t *Table, nameKey, typeKey string) []map[string]string {
	out := []map[string]string{}
	for _, c := range t.Columns {
		out = append(out, map[string]string{nameKey: c.Name, typeKey: c.Type})
	}
	return out
}

func rows(t *Table) [][]any {
	if t.Rows == nil {
		return [][]any{}
	}
	return t.Rows
}

func v1Table(t *Table) map[string]any {
	return map[string]any{"TableName": "Table_0", "Columns": cols(t, "ColumnName", "ColumnType"), "Rows": rows(t)}
}

// writeV2 writes a v2 answer: DataSetHeader, the PrimaryResult table, and
// DataSetCompletion. An Error with Status 200 is a partial failure, sent
// after the rows.
func writeV2(w http.ResponseWriter, t *Table, err error) {
	if err != nil {
		if e := asError(err); e.Status == 200 {
			writeJSON(w, []any{
				map[string]any{"FrameType": "DataSetHeader", "IsProgressive": false, "Version": "v2.0"},
				map[string]any{"FrameType": "DataSetCompletion", "HasErrors": true, "Cancelled": false,
					"OneApiErrors": []any{map[string]any{"error": map[string]any{"code": e.Code, "message": e.Message, "@message": e.Message}}}},
			})
			return
		}
		writeError(w, err, false)
		return
	}
	writeJSON(w, []any{
		map[string]any{"FrameType": "DataSetHeader", "IsProgressive": false, "Version": "v2.0"},
		map[string]any{"FrameType": "DataTable", "TableId": 0, "TableKind": "QueryProperties", "TableName": "@ExtendedProperties",
			"Columns": []any{map[string]string{"ColumnName": "TableId", "ColumnType": "int"}}, "Rows": [][]any{}},
		map[string]any{"FrameType": "DataTable", "TableId": 1, "TableKind": "PrimaryResult", "TableName": "PrimaryResult",
			"Columns": cols(t, "ColumnName", "ColumnType"), "Rows": rows(t)},
		map[string]any{"FrameType": "DataSetCompletion", "HasErrors": false, "Cancelled": false},
	})
}

// writeLogAnalytics writes a Log Analytics answer. An Error with Status 200
// is a partial error: the rows, and an error beside them.
func writeLogAnalytics(w http.ResponseWriter, t *Table, err error) {
	if err != nil {
		e := asError(err)
		if e.Status == 200 {
			writeJSON(w, map[string]any{"tables": []any{map[string]any{"name": "PrimaryResult", "columns": []any{}, "rows": [][]any{}}},
				"error": map[string]any{"code": e.Code, "message": e.Message}})
			return
		}
		writeError(w, err, true)
		return
	}
	writeJSON(w, map[string]any{"tables": []any{map[string]any{"name": "PrimaryResult", "columns": cols(t, "name", "type"), "rows": rows(t)}}})
}

// One is a one-row answer: name, type, value triples.
func One(cells ...any) *Table {
	t := &Table{}
	var row []any
	for i := 0; i+2 < len(cells); i += 3 {
		t.Columns = append(t.Columns, Col{Name: cells[i].(string), Type: cells[i+1].(string)})
		row = append(row, cells[i+2])
	}
	t.Rows = [][]any{row}
	return t
}
