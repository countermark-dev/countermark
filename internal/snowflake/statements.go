// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package snowflake

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// ResultSet is the SQL API's answer for a finished statement. A 202 answer
// (still running) and a 422 answer (failed) have the code, message and
// handle only.
type ResultSet struct {
	Code               string `json:"code"`
	SQLState           string `json:"sqlState"`
	Message            string `json:"message"`
	StatementHandle    string `json:"statementHandle"`
	StatementStatusURL string `json:"statementStatusUrl"`
	ResultSetMetaData  *struct {
		NumRows       int64     `json:"numRows"`
		Format        string    `json:"format"`
		RowType       []rowType `json:"rowType"`
		PartitionInfo []struct {
			RowCount int64 `json:"rowCount"`
		} `json:"partitionInfo"`
	} `json:"resultSetMetaData"`
	Data [][]*string `json:"data"`
}

type rowType struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // fixed, real, text, date, timestamp_ntz, boolean, ...
	Scale int    `json:"scale"`
}

// SQLError is a statement that ran and failed: a syntax error, a missing
// object or a missing privilege.
type SQLError struct {
	Code, Message, SQLState string
}

func (e *SQLError) Error() string {
	msg := strings.TrimSpace(e.Message)
	msg = strings.Join(strings.Fields(msg), " ")
	return "Snowflake refused the query: " + msg
}

// PermissionDenied reports whether a statement failed for a missing
// privilege. Snowflake says an object "does not exist or not authorized"
// for both, so a missing object reads the same.
func (e *SQLError) PermissionDenied() bool {
	m := strings.ToLower(e.Message)
	return strings.Contains(m, "not authorized") || strings.Contains(m, "insufficient privileges") || e.Code == "003001"
}

// MaxRows caps what a statement returns. Countermark's own queries return
// one value or a short list.
const MaxRows = 10000

// Execute runs a statement and waits for its result. The SQL API answers
// within 45 seconds or says the statement is still running; then it polls
// every 1 to 5 seconds. If ctx ends first, the statement is cancelled.
func (c *Client) Execute(ctx context.Context, statement string) (*model.ResultTable, error) {
	if err := readonly.Check(statement); err != nil {
		return nil, err
	}
	body := map[string]any{
		"statement": statement,
		"timeout":   600,
		// Fix how dates and times are written, whatever the user's
		// settings, for the values that come back as text.
		"parameters": map[string]string{"DATE_OUTPUT_FORMAT": "YYYY-MM-DD", "TIMESTAMP_OUTPUT_FORMAT": "YYYY-MM-DD HH24:MI:SS"},
	}
	if c.Warehouse != "" {
		body["warehouse"] = c.Warehouse
	}
	if c.Role != "" {
		body["role"] = c.Role
	}
	q := url.Values{"requestId": {newRequestID()}}
	var r ResultSet
	status, err := c.call(ctx, http.MethodPost, "/api/v2/statements", q, body, &r)
	if err != nil {
		return nil, err
	}
	wait := time.Second
	for status == http.StatusAccepted {
		if err := c.sleep(ctx, wait); err != nil {
			c.cancel(r.StatementHandle)
			return nil, err
		}
		wait = min(wait*2, 5*time.Second)
		h := r.StatementHandle
		if h == "" {
			return nil, fmt.Errorf("the statement is still running and Snowflake gave no handle to check it")
		}
		r = ResultSet{}
		if status, err = c.call(ctx, http.MethodGet, "/api/v2/statements/"+url.PathEscape(h), nil, nil, &r); err != nil {
			if ctx.Err() != nil {
				c.cancel(h)
			}
			return nil, err
		}
	}
	if status == http.StatusUnprocessableEntity {
		return nil, &SQLError{Code: r.Code, Message: r.Message, SQLState: r.SQLState}
	}
	return c.Table(ctx, &r)
}

func (c *Client) cancel(handle string) {
	if handle == "" {
		return
	}
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	_, _ = c.call(ctx, http.MethodPost, "/api/v2/statements/"+url.PathEscape(handle)+"/cancel", nil, map[string]any{}, nil)
}

// Table reads a finished statement's rows, fetching more partitions when
// there are any. Every value comes back as text; numbers, dates and times
// are read by column type.
func (c *Client) Table(ctx context.Context, r *ResultSet) (*model.ResultTable, error) {
	t := &model.ResultTable{}
	if r.ResultSetMetaData == nil {
		return t, nil
	}
	types := r.ResultSetMetaData.RowType
	for _, col := range types {
		t.Columns = append(t.Columns, col.Name)
	}
	add := func(data [][]*string) {
		for _, row := range data {
			vals := make([]model.Value, len(row))
			for i, cell := range row {
				if cell == nil {
					continue
				}
				typ := ""
				if i < len(types) {
					typ = strings.ToLower(types[i].Type)
				}
				vals[i] = value(typ, *cell)
			}
			t.Rows = append(t.Rows, vals)
		}
	}
	add(r.Data)
	for p := 1; p < len(r.ResultSetMetaData.PartitionInfo) && len(t.Rows) < MaxRows; p++ {
		var part struct {
			Data [][]*string `json:"data"`
		}
		q := url.Values{"partition": {strconv.Itoa(p)}}
		if _, err := c.call(ctx, http.MethodGet, "/api/v2/statements/"+url.PathEscape(r.StatementHandle), q, nil, &part); err != nil {
			return nil, err
		}
		add(part.Data)
	}
	if len(t.Rows) > MaxRows {
		t.Rows = t.Rows[:MaxRows]
	}
	return t, nil
}

// value reads one cell. The SQL API docs give dates as days since 1970 and
// times as seconds since 1970 with nine decimals; text is taken as it is in
// case a format parameter was applied.
func value(typ, s string) model.Value {
	switch typ {
	case "fixed", "real", "float", "double", "decfloat", "number":
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return model.Value{Num: &f}
		}
	case "date":
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return model.Value{Text: time.Unix(n*86400, 0).UTC().Format("2006-01-02")}
		}
	case "timestamp_ntz", "timestamp_ltz", "timestamp_tz", "timestamp":
		f := strings.Fields(s)
		if len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil {
				if !strings.Contains(f[0], ".") && math.Abs(v) > 1e14 {
					v /= 1e9 // nanoseconds
				}
				sec, frac := math.Modf(v)
				return model.Value{Text: time.Unix(int64(sec), int64(frac*1e9)).UTC().Format("2006-01-02 15:04:05")}
			}
		}
	}
	return model.Value{Text: s}
}
