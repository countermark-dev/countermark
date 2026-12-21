// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package kusto runs read-only KQL on Kusto through its documented REST
// APIs, with no SDK: Fabric Eventhouse and KQL databases and Azure Data
// Explorer through the query and management endpoints, and Azure Monitor
// Log Analytics through its query and metadata endpoints.
//
// Every query goes through readonly.CheckKQL first and is sent with
// Kusto's read-only request properties. The only control commands sent
// are the .show commands readonly.CheckKQLShow allows, which Countermark
// writes itself.
package kusto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/netx"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// Kinds of Kusto service.
const (
	KindKusto        = "kusto"        // Fabric Eventhouse and KQL databases, Azure Data Explorer
	KindLogAnalytics = "loganalytics" // Azure Monitor Log Analytics workspaces
)

// LogAnalyticsEndpoint is the Log Analytics query API.
const LogAnalyticsEndpoint = "https://api.loganalytics.io"

// LogAnalyticsScope is the token scope for Log Analytics.
const LogAnalyticsScope = "https://api.loganalytics.io/.default"

// KustoScope is the token scope that works for any Kusto cluster. A
// cluster's own URI works too.
const KustoScope = "https://kusto.kusto.windows.net/.default"

// Delegated permissions a person signs in with in the browser. Both only
// read: user_impersonation on Azure Data Explorer, and Data.Read on the Log
// Analytics API. The service principal and Azure CLI routes keep .default.
//
// KustoUserScope is on the cloud-wide resource, not the cluster's own URI.
// Microsoft's Kusto client libraries ask the cluster which resource it takes
// (/v1/rest/auth/metadata) and fall back to this one; public cloud clusters
// and Fabric Eventhouses take it. One consent and one saved token then serve
// every cluster, and Countermark sends no extra call to read the metadata.
// Such a token is good on any public cloud cluster, so Countermark asks for
// it only for clusters on a known Kusto domain. For any other host it asks
// for https://<host>/user_impersonation, which Entra gives only if the host
// really is a Kusto cluster (see platform.kqlUserScope).
const (
	KustoUserScope        = "https://kusto.kusto.windows.net/user_impersonation"
	LogAnalyticsUserScope = "https://api.loganalytics.io/Data.Read"
)

// AppName is sent as x-ms-app and request_app_name, so .show queries can
// tell Countermark's own queries apart.
const AppName = "countermark"

// UserAgent is sent with every request.
var UserAgent = "countermark/dev"

// MaxRows caps what a query returns. Countermark's own queries return one
// value or a short list.
const MaxRows = 100000

// Tokens gives a Microsoft Entra token for a scope. An empty token sends
// no Authorization header, for the Kusto emulator, which has no sign-in.
type Tokens interface {
	Token(ctx context.Context, scope string) (string, error)
}

// Client talks to one database, or one Log Analytics workspace.
type Client struct {
	Kind string // KindKusto or KindLogAnalytics
	// Cluster is the query URI, like https://mycluster.westeurope.kusto.windows.net
	// or an Eventhouse's query URI. For Log Analytics it's the API
	// endpoint, LogAnalyticsEndpoint unless a test sets it.
	Cluster   string
	Database  string // Kusto: the database
	Workspace string // Log Analytics: the workspace ID
	Tokens    Tokens
	HTTP      *http.Client
	// Scope is the token scope. Empty means KustoScope or LogAnalyticsScope.
	// Browser sign-in sets a delegated one.
	Scope string
}

// APIError is Kusto's or Log Analytics' answer to a request it refused.
type APIError struct {
	Status  int
	Code    string // like General_BadRequest, Forbidden, BadArgumentError
	Message string
	Service string // "Kusto" or "Log Analytics"
}

func (e *APIError) Error() string {
	msg := strings.Join(strings.Fields(e.Message), " ")
	if len(msg) > 400 {
		msg = msg[:400] + "..."
	}
	if e.Code != "" {
		return fmt.Sprintf("%s refused the request (%s): %s", e.Service, e.Code, msg)
	}
	return fmt.Sprintf("%s refused the request (HTTP %d): %s", e.Service, e.Status, msg)
}

func (c *Client) service() string {
	if c.Kind == KindLogAnalytics {
		return "Log Analytics"
	}
	return "Kusto"
}

func (c *Client) endpoint() string {
	if c.Kind == KindLogAnalytics && c.Cluster == "" {
		return LogAnalyticsEndpoint
	}
	return strings.TrimRight(c.Cluster, "/")
}

// TokenScope is the scope the client asks Entra for.
func (c *Client) TokenScope() string {
	switch {
	case c.Scope != "":
		return c.Scope
	case c.Kind == KindLogAnalytics:
		return LogAnalyticsScope
	}
	return KustoScope
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 3 * time.Minute}
}

// readOnlyOptions are the client request properties every request carries.
// request_readonly prevents write access; request_readonly_hardline also
// turns off plugins and anything else that isn't strictly read-only.
// Neither can be changed by a set statement in the query.
func readOnlyOptions() map[string]any {
	return map[string]any{
		"request_readonly":          true,
		"request_readonly_hardline": true,
		"request_app_name":          AppName,
		"servertimeout":             "00:02:00",
	}
}

// Query checks text with readonly.CheckKQL and runs it.
func (c *Client) Query(ctx context.Context, text string) (*model.ResultTable, error) {
	if err := readonly.CheckKQL(text); err != nil {
		return nil, err
	}
	if c.Kind == KindLogAnalytics {
		return c.logAnalyticsQuery(ctx, text)
	}
	payload, err := json.Marshal(map[string]any{"db": c.Database, "csl": text, "properties": map[string]any{"Options": readOnlyOptions()}})
	if err != nil {
		return nil, err
	}
	b, err := c.send(ctx, http.MethodPost, "/v2/rest/query", payload)
	if err != nil {
		return nil, err
	}
	return readV2(b)
}

// Show sends one of the .show commands readonly.CheckKQLShow allows, and
// nothing else. Log Analytics has no control commands.
func (c *Client) Show(ctx context.Context, cmd string) (*model.ResultTable, error) {
	if err := readonly.CheckKQLShow(cmd); err != nil {
		return nil, err
	}
	if c.Kind == KindLogAnalytics {
		return nil, errors.New("there are no .show commands in Log Analytics")
	}
	payload, err := json.Marshal(map[string]any{"db": c.Database, "csl": cmd, "properties": map[string]any{"Options": map[string]any{
		"request_readonly": true, "request_app_name": AppName}}})
	if err != nil {
		return nil, err
	}
	b, err := c.send(ctx, http.MethodPost, "/v1/rest/mgmt", payload)
	if err != nil {
		return nil, err
	}
	return readV1(b)
}

func (c *Client) logAnalyticsQuery(ctx context.Context, text string) (*model.ResultTable, error) {
	payload, err := json.Marshal(map[string]any{"query": text})
	if err != nil {
		return nil, err
	}
	b, err := c.send(ctx, http.MethodPost, "/v1/workspaces/"+url.PathEscape(c.Workspace)+"/query", payload)
	if err != nil {
		return nil, err
	}
	var r struct {
		Tables []struct {
			Name    string `json:"name"`
			Columns []struct {
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"columns"`
			Rows [][]json.RawMessage `json:"rows"`
		} `json:"tables"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("the answer from Log Analytics can't be read: %w", err)
	}
	if r.Error != nil {
		// A partial error means some rows may be missing: the answer
		// can't be trusted as a right answer.
		return nil, &APIError{Status: 200, Code: r.Error.Code, Message: r.Error.Message, Service: "Log Analytics"}
	}
	if len(r.Tables) == 0 {
		return nil, errors.New("no table came back from Log Analytics")
	}
	t := r.Tables[0]
	types := make([]string, len(t.Columns))
	out := &model.ResultTable{}
	for i, col := range t.Columns {
		out.Columns = append(out.Columns, col.Name)
		types[i] = col.Type
	}
	return out, fillRows(out, types, t.Rows)
}

// Metadata reads a Log Analytics workspace's tables and functions.
func (c *Client) Metadata(ctx context.Context) (*Metadata, error) {
	if c.Kind != KindLogAnalytics {
		return nil, errors.New("only a Log Analytics workspace has metadata")
	}
	b, err := c.send(ctx, http.MethodGet, "/v1/workspaces/"+url.PathEscape(c.Workspace)+"/metadata", nil)
	if err != nil {
		return nil, err
	}
	var m Metadata
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("the metadata from Log Analytics can't be read: %w", err)
	}
	return &m, nil
}

// Metadata is the part of a Log Analytics workspace's metadata discovery
// reads.
type Metadata struct {
	Tables []struct {
		Name    string `json:"name"`
		Columns []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"columns"`
	} `json:"tables"`
	Functions []struct {
		Name       string `json:"name"`
		Body       string `json:"body"`
		Parameters string `json:"parameters"`
	} `json:"functions"`
}

// send sends one request. Every request only reads, so a dropped one, a
// 429 or a 5xx is sent again a few times.
func (c *Client) send(ctx context.Context, method, path string, payload []byte) ([]byte, error) {
	setting := "engine.kql.cluster"
	if c.Kind == KindLogAnalytics {
		setting = "engine.kql.workspace"
	}
	for attempt := 0; ; attempt++ {
		tok := ""
		if c.Tokens != nil {
			var err error
			if tok, err = c.Tokens.Token(ctx, c.TokenScope()); err != nil {
				return nil, err
			}
		}
		var rd io.Reader
		if payload != nil {
			rd = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.endpoint()+path, rd)
		if err != nil {
			return nil, err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("x-ms-app", AppName)
		req.Header.Set("x-ms-client-request-id", AppName+";"+strconv.FormatInt(time.Now().UnixNano(), 36))
		if c.Kind != KindLogAnalytics {
			// Kusto runs a request with this header in read-only mode.
			req.Header.Set("x-ms-readonly", "true")
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
		res, err := c.httpClient().Do(req)
		var b []byte
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(res.Body, 64<<20))
			_ = res.Body.Close()
		}
		if err != nil {
			if attempt < netx.Retries && netx.Retry(ctx, err, true) {
				if err := sleep(ctx, netx.Backoff(attempt)); err != nil {
					return nil, err
				}
				continue
			}
			if netx.CutOff(err) {
				return nil, netx.Plain(c.service(), err)
			}
			if p := netx.Explain(err, netx.Target{URL: c.endpoint(), Setting: setting}); p != nil {
				return nil, p
			}
			return nil, fmt.Errorf("can't reach %s: %w", c.endpoint(), err)
		}
		if res.StatusCode/100 == 2 {
			return b, nil
		}
		switch res.StatusCode {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			if attempt < netx.Retries {
				if err := sleep(ctx, netx.Backoff(attempt)); err != nil {
					return nil, err
				}
				continue
			}
		}
		return nil, c.apiError(res.StatusCode, b)
	}
}

func (c *Client) apiError(status int, b []byte) *APIError {
	ae := &APIError{Status: status, Message: strings.TrimSpace(string(b)), Service: c.service()}
	var e struct {
		Error struct {
			Code       string `json:"code"`
			Message    string `json:"message"`
			AtMessage  string `json:"@message"`
			InnerError *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"innererror"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && (e.Error.Message != "" || e.Error.Code != "") {
		ae.Code, ae.Message = e.Error.Code, e.Error.Message
		if e.Error.AtMessage != "" {
			ae.Message = e.Error.AtMessage
		}
		if ie := e.Error.InnerError; ie != nil && ie.Message != "" && ae.Message == "" {
			ae.Message = ie.Message
		}
	}
	if len(ae.Message) > 500 {
		ae.Message = ae.Message[:500]
	}
	return ae
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// readV2 reads a v2 query response: a JSON array of frames, the first
// PrimaryResult table its answer. Errors after the status line arrive in
// the last frame, or as a row of the result.
func readV2(b []byte) (*model.ResultTable, error) {
	var frames []json.RawMessage
	if err := json.Unmarshal(b, &frames); err != nil {
		return nil, fmt.Errorf("the answer from Kusto can't be read: %w", err)
	}
	var out *model.ResultTable
	for _, raw := range frames {
		var f struct {
			FrameType string `json:"FrameType"`
			TableKind string `json:"TableKind"`
			Columns   []struct {
				ColumnName string `json:"ColumnName"`
				ColumnType string `json:"ColumnType"`
			} `json:"Columns"`
			Rows         []json.RawMessage `json:"Rows"`
			HasErrors    bool              `json:"HasErrors"`
			Cancelled    bool              `json:"Cancelled"`
			OneAPIErrors []json.RawMessage `json:"OneApiErrors"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("the answer from Kusto can't be read: %w", err)
		}
		switch {
		case f.FrameType == "DataTable" && f.TableKind == "PrimaryResult" && out == nil:
			out = &model.ResultTable{}
			types := make([]string, len(f.Columns))
			for i, col := range f.Columns {
				out.Columns = append(out.Columns, col.ColumnName)
				types[i] = col.ColumnType
			}
			var rows [][]json.RawMessage
			for _, r := range f.Rows {
				var row []json.RawMessage
				if err := json.Unmarshal(r, &row); err != nil {
					// An error in the middle of the rows is an object, not a row.
					return nil, &APIError{Status: 200, Code: "PartialQueryFailure", Message: string(r), Service: "Kusto"}
				}
				rows = append(rows, row)
			}
			if err := fillRows(out, types, rows); err != nil {
				return nil, err
			}
		case f.FrameType == "DataSetCompletion" && (f.HasErrors || f.Cancelled):
			msg := "the query was cancelled"
			if len(f.OneAPIErrors) > 0 {
				msg = oneAPIMessage(f.OneAPIErrors[0])
			}
			return nil, &APIError{Status: 200, Code: "PartialQueryFailure", Message: msg, Service: "Kusto"}
		}
	}
	if out == nil {
		return nil, errors.New("no result table came back from Kusto")
	}
	return out, nil
}

func oneAPIMessage(raw json.RawMessage) string {
	var e struct {
		Error struct {
			Message   string `json:"message"`
			AtMessage string `json:"@message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if e.Error.AtMessage != "" {
			return e.Error.AtMessage
		}
		if e.Error.Message != "" {
			return e.Error.Message
		}
	}
	return string(raw)
}

// readV1 reads a v1 management response: the first table is the answer.
func readV1(b []byte) (*model.ResultTable, error) {
	var r struct {
		Tables []struct {
			Columns []struct {
				ColumnName string `json:"ColumnName"`
				ColumnType string `json:"ColumnType"`
				DataType   string `json:"DataType"`
			} `json:"Columns"`
			Rows [][]json.RawMessage `json:"Rows"`
		} `json:"Tables"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("the answer from Kusto can't be read: %w", err)
	}
	if len(r.Tables) == 0 {
		return nil, errors.New("no table came back from Kusto")
	}
	t := r.Tables[0]
	out := &model.ResultTable{}
	types := make([]string, len(t.Columns))
	for i, col := range t.Columns {
		out.Columns = append(out.Columns, col.ColumnName)
		types[i] = col.ColumnType
		if types[i] == "" {
			types[i] = col.DataType
		}
	}
	return out, fillRows(out, types, t.Rows)
}

// fillRows turns JSON cells into numbers and text, by column type.
func fillRows(t *model.ResultTable, types []string, rows [][]json.RawMessage) error {
	for _, row := range rows {
		vals := make([]model.Value, len(t.Columns))
		for i := range vals {
			if i < len(row) {
				vals[i] = Value(row[i], types[i])
			}
		}
		t.Rows = append(t.Rows, vals)
		if len(t.Rows) > MaxRows {
			return fmt.Errorf("the query returned more than %d rows", MaxRows)
		}
	}
	return nil
}

// Value reads one cell. Numbers come as JSON numbers, or as text for
// decimal; times as ISO 8601 text; null as null.
func Value(raw json.RawMessage, typ string) model.Value {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return model.Value{}
	}
	num := func(x string) model.Value {
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return model.Value{Num: &f}
		}
		if bf, ok := new(big.Float).SetString(x); ok {
			f, _ := bf.Float64()
			return model.Value{Num: &f}
		}
		return model.Value{Text: x}
	}
	switch strings.ToLower(typ) {
	case "int", "long", "real", "double", "decimal", "int32", "int64", "system.int32", "system.int64", "system.double",
		"system.decimal", "system.single", "sbyte", "system.sbyte", "byte", "system.byte":
		if strings.HasPrefix(s, `"`) {
			var x string
			if json.Unmarshal(raw, &x) == nil {
				switch x {
				case "NaN", "Infinity", "-Infinity":
					return model.Value{}
				}
				return num(x)
			}
		}
		return num(s)
	case "datetime", "system.datetime":
		var x string
		if json.Unmarshal(raw, &x) == nil {
			if t, err := time.Parse(time.RFC3339Nano, x); err == nil {
				return model.Value{Text: t.UTC().Format("2006-01-02T15:04:05")}
			}
			return model.Value{Text: x}
		}
	case "bool", "boolean", "system.boolean":
		var x bool
		if json.Unmarshal(raw, &x) == nil {
			return model.Value{Text: strconv.FormatBool(x)}
		}
	}
	var x string
	if json.Unmarshal(raw, &x) == nil {
		return model.Value{Text: x}
	}
	// A number in a text or dynamic column, or an object.
	return model.Value{Text: s}
}

// IsSignIn reports whether err is a refused sign-in: HTTP 401.
func IsSignIn(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
}

// IsForbidden reports whether err is a refused permission: HTTP 403.
func IsForbidden(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusForbidden
}
