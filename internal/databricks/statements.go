// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/engines/dbsql"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// StatementResponse is the Statement Execution API's answer. Genie's query
// results use the same shape.
type StatementResponse struct {
	StatementID string `json:"statement_id"`
	Status      struct {
		State string `json:"state"` // PENDING, RUNNING, SUCCEEDED, FAILED, CANCELED, CLOSED
		Error *struct {
			ErrorCode string `json:"error_code"`
			Message   string `json:"message"`
		} `json:"error"`
		SQLState string `json:"sql_state"`
	} `json:"status"`
	Manifest *struct {
		Schema struct {
			Columns []struct {
				Name     string `json:"name"`
				TypeName string `json:"type_name"`
				Position int    `json:"position"`
			} `json:"columns"`
		} `json:"schema"`
		TotalChunkCount int  `json:"total_chunk_count"`
		TotalRowCount   int  `json:"total_row_count"`
		Truncated       bool `json:"truncated"`
	} `json:"manifest"`
	Result *chunk `json:"result"`
}

type chunk struct {
	ChunkIndex            int         `json:"chunk_index"`
	DataArray             [][]*string `json:"data_array"`
	NextChunkIndex        *int        `json:"next_chunk_index"`
	NextChunkInternalLink string      `json:"next_chunk_internal_link"`
}

// SQLError is a statement that ran and failed: a syntax error, a missing
// table or a missing privilege.
type SQLError struct {
	Code, Message, SQLState string
}

func (e *SQLError) Error() string {
	msg := strings.TrimSpace(e.Message)
	if i := strings.Index(msg, "\n"); i > 0 {
		msg = msg[:i]
	}
	return "the SQL warehouse refused the query: " + msg
}

// PermissionDenied reports whether a statement failed for a missing privilege.
func (e *SQLError) PermissionDenied() bool {
	return e.Code == "PERMISSION_DENIED" || strings.Contains(e.Message, "INSUFFICIENT_PERMISSIONS") ||
		strings.Contains(e.Message, "PERMISSION_DENIED")
}

// Param is a named parameter, written :name in the statement.
type Param struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Type  string `json:"type,omitempty"`
}

// MaxRows caps what a statement returns. Countermark's own queries return
// one value or a short list.
const MaxRows = 10000

// Execute runs a statement on a SQL warehouse and waits for its result. It
// waits up to 30 seconds in the first call, then polls every 1 to 5
// seconds. If ctx ends first, the statement is cancelled.
func (c *Client) Execute(ctx context.Context, warehouse, statement string, params ...Param) (*model.ResultTable, error) {
	r, err := c.statement(ctx, warehouse, statement, params)
	if err != nil {
		return nil, err
	}
	return c.Table(ctx, r)
}

// Columns runs a statement and returns the names and types of the columns
// it gives, without reading its rows.
func (c *Client) Columns(ctx context.Context, warehouse, statement string) ([]DashColumn, error) {
	r, err := c.statement(ctx, warehouse, statement, nil)
	if err != nil {
		return nil, err
	}
	if _, err := c.Table(ctx, &StatementResponse{StatementID: r.StatementID, Status: r.Status}); err != nil {
		return nil, err
	}
	var out []DashColumn
	if r.Manifest != nil {
		for _, col := range r.Manifest.Schema.Columns {
			out = append(out, DashColumn{Name: col.Name, Type: col.TypeName})
		}
	}
	return out, nil
}

// statement runs a statement after readonly.Check and waits for it to end.
func (c *Client) statement(ctx context.Context, warehouse, statement string, params []Param) (*StatementResponse, error) {
	if err := readonly.Check(statement); err != nil {
		return nil, err
	}
	body := map[string]any{
		"statement":       statement,
		"warehouse_id":    warehouse,
		"wait_timeout":    "30s",
		"on_wait_timeout": "CONTINUE",
		"format":          "JSON_ARRAY",
		"disposition":     "INLINE",
		"row_limit":       MaxRows,
	}
	if len(params) > 0 {
		body["parameters"] = params
	}
	var r StatementResponse
	if err := c.call(ctx, http.MethodPost, "/api/2.0/sql/statements", nil, body, &r); err != nil {
		return nil, err
	}
	wait := time.Second
	for r.Status.State == "PENDING" || r.Status.State == "RUNNING" {
		if err := c.sleep(ctx, wait); err != nil {
			c.cancel(r.StatementID)
			return nil, err
		}
		wait = min(wait*2, 5*time.Second)
		id := r.StatementID
		r = StatementResponse{}
		if err := c.call(ctx, http.MethodGet, "/api/2.0/sql/statements/"+id, nil, nil, &r); err != nil {
			if ctx.Err() != nil {
				c.cancel(id)
			}
			return nil, err
		}
	}
	return &r, nil
}

func (c *Client) cancel(id string) {
	if id == "" {
		return
	}
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	_ = c.call(ctx, http.MethodPost, "/api/2.0/sql/statements/"+id+"/cancel", nil, map[string]any{}, nil)
}

// Table reads a finished statement's rows, fetching more chunks when
// there are any. Numbers come back as text and are parsed by column type.
func (c *Client) Table(ctx context.Context, r *StatementResponse) (*model.ResultTable, error) {
	switch r.Status.State {
	case "SUCCEEDED":
	case "FAILED":
		e := &SQLError{SQLState: r.Status.SQLState}
		if r.Status.Error != nil {
			e.Code, e.Message = r.Status.Error.ErrorCode, r.Status.Error.Message
		}
		return nil, e
	default:
		return nil, fmt.Errorf("the statement ended as %s", r.Status.State)
	}
	t := &model.ResultTable{}
	var numeric []bool
	if r.Manifest != nil {
		for _, col := range r.Manifest.Schema.Columns {
			t.Columns = append(t.Columns, col.Name)
			numeric = append(numeric, isNumericType(col.TypeName))
		}
	}
	ch := r.Result
	for ch != nil {
		for _, row := range ch.DataArray {
			vals := make([]model.Value, len(row))
			for i, cell := range row {
				if cell == nil {
					continue
				}
				if i < len(numeric) && numeric[i] {
					if f, err := strconv.ParseFloat(*cell, 64); err == nil {
						vals[i] = model.Value{Num: &f}
						continue
					}
				}
				vals[i] = model.Value{Text: *cell}
			}
			t.Rows = append(t.Rows, vals)
		}
		if ch.NextChunkInternalLink == "" || len(t.Rows) >= MaxRows {
			break
		}
		next := &chunk{}
		if err := c.call(ctx, http.MethodGet, ch.NextChunkInternalLink, nil, nil, next); err != nil {
			return nil, err
		}
		ch = next
	}
	return t, nil
}

func isNumericType(t string) bool {
	switch t {
	case "BYTE", "SHORT", "INT", "LONG", "FLOAT", "DOUBLE", "DECIMAL":
		return true
	}
	return false
}

// Warehouse is a SQL warehouse.
type Warehouse struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	State         string `json:"state"` // STARTING, RUNNING, STOPPING, STOPPED, DELETING, DELETED
	WarehouseType string `json:"warehouse_type"`
	Serverless    bool   `json:"enable_serverless_compute"`
	AutoStopMins  int    `json:"auto_stop_mins"`
	Health        struct {
		Status string `json:"status"`
	} `json:"health"`
}

// Warehouse reads one SQL warehouse.
func (c *Client) Warehouse(ctx context.Context, id string) (*Warehouse, error) {
	var w Warehouse
	if err := c.call(ctx, http.MethodGet, "/api/2.0/sql/warehouses/"+id, nil, nil, &w); err != nil {
		return nil, err
	}
	return &w, nil
}

// Describe runs DESCRIBE TABLE EXTENDED ... AS JSON and returns the JSON.
func (c *Client) Describe(ctx context.Context, warehouse, name string) (*TableInfo, error) {
	t, err := c.Execute(ctx, warehouse, "DESCRIBE TABLE EXTENDED "+dbsql.Table(name)+" AS JSON")
	if err != nil {
		return nil, err
	}
	if len(t.Rows) == 0 || len(t.Rows[0]) == 0 {
		return nil, fmt.Errorf("DESCRIBE gave nothing for %s", name)
	}
	var info TableInfo
	if err := json.Unmarshal([]byte(t.Rows[0][0].Text), &info); err != nil {
		return nil, fmt.Errorf("can't read the description of %s: %w", name, err)
	}
	return &info, nil
}

// TableInfo is the part of DESCRIBE ... AS JSON that Countermark reads.
type TableInfo struct {
	TableName string `json:"table_name"`
	Type      string `json:"type"`     // MANAGED, VIEW, METRIC_VIEW, ...
	Language  string `json:"language"` // YAML for a metric view
	ViewText  string `json:"view_text"`
	Columns   []struct {
		Name      string   `json:"name"`
		Type      typeInfo `json:"type"`
		IsMeasure bool     `json:"is_measure"`
	} `json:"columns"`
}

// typeInfo is a column type: {"name": "decimal", "precision": 18, ...}.
// Older outputs give a plain string.
type typeInfo struct{ Name string }

func (t *typeInfo) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		t.Name = s
		return nil
	}
	var o struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	t.Name = o.Name
	return nil
}
