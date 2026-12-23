// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/engines/dax"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// Documented limits of executeQueries (Power BI REST API reference):
// one query per request, one table per query, 100,000 rows or 1,000,000
// values per query, 15 MB of data per query, and 120 query requests per
// minute per user.
const (
	DAXCallsPerMinute = 120
	DAXMaxRows        = 100000
	// BatchSize is how many one-number questions go in one EVALUATE.
	BatchSize = 25
)

// DAXError is an error from the engine about the query itself.
type DAXError struct{ Message string }

func (e *DAXError) Error() string { return e.Message }

// limiter allows n calls in any window of one minute.
type limiter struct {
	n     int
	mu    sync.Mutex
	times []time.Time
	now   func() time.Time
}

func newLimiter(n int, now func() time.Time) *limiter {
	if now == nil {
		now = time.Now
	}
	return &limiter{n: n, now: now}
}

// wait returns how long to wait before the next call and records it.
func (l *limiter) take() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cut := now.Add(-time.Minute)
	i := 0
	for i < len(l.times) && !l.times[i].After(cut) {
		i++
	}
	l.times = l.times[i:]
	at := now
	if len(l.times) >= l.n {
		at = l.times[len(l.times)-l.n].Add(time.Minute)
	}
	l.times = append(l.times, at)
	return at.Sub(now)
}

// ExecuteQueries runs one DAX query on a semantic model.
// impersonate is a user principal name, for RLS testing; it may be empty.
func (c *Client) ExecuteQueries(ctx context.Context, ws, dataset, query, impersonate string) (*model.ResultTable, error) {
	if err := readonly.Check(query); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.dax == nil {
		c.dax = newLimiter(DAXCallsPerMinute, nil)
	}
	l := c.dax
	c.mu.Unlock()
	if d := l.take(); d > 0 {
		if err := c.sleep(ctx, d); err != nil {
			return nil, err
		}
	}
	body := map[string]any{
		"queries":            []map[string]string{{"query": query}},
		"serializerSettings": map[string]bool{"includeNulls": true},
	}
	if impersonate != "" {
		body["impersonatedUserName"] = impersonate
	}
	u := c.PowerBIURL + "/v1.0/myorg/datasets/" + url.PathEscape(dataset) + "/executeQueries"
	if ws != "" {
		u = c.PowerBIURL + "/v1.0/myorg/groups/" + url.PathEscape(ws) + "/datasets/" + url.PathEscape(dataset) + "/executeQueries"
	}
	r, err := c.call(ctx, entra.ScopePowerBI, http.MethodPost, u, body)
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusBadRequest && ae.Message != "" {
			return nil, &DAXError{Message: ae.Message}
		}
		return nil, err
	}
	return parseQueryResult(r.body)
}

// parseQueryResult reads {"results":[{"tables":[{"rows":[...]}]}]}, keeping
// the column order of each row object.
func parseQueryResult(b []byte) (*model.ResultTable, error) {
	var v struct {
		Results []struct {
			Tables []struct {
				Rows json.RawMessage `json:"rows"`
			} `json:"tables"`
			Error *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"results"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("the query result can't be read: %w", err)
	}
	if v.Error != nil {
		return nil, &DAXError{Message: v.Error.Message}
	}
	if len(v.Results) == 0 {
		return nil, errors.New("the query returned no result")
	}
	if e := v.Results[0].Error; e != nil {
		return nil, &DAXError{Message: e.Message}
	}
	if len(v.Results[0].Tables) == 0 {
		return &model.ResultTable{}, nil
	}
	return orderedRows(v.Results[0].Tables[0].Rows)
}

func orderedRows(raw json.RawMessage) (*model.ResultTable, error) {
	t := &model.ResultTable{}
	if len(raw) == 0 {
		return t, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil, errors.New("rows isn't a list")
	}
	col := map[string]int{}
	for dec.More() {
		if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
			return nil, errors.New("a row isn't an object")
		}
		row := make([]model.Value, len(t.Columns))
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, _ := kt.(string)
			var val any
			if err := dec.Decode(&val); err != nil {
				return nil, err
			}
			i, ok := col[k]
			if !ok {
				i = len(t.Columns)
				col[k] = i
				t.Columns = append(t.Columns, k)
				for j := range t.Rows {
					t.Rows[j] = append(t.Rows[j], model.Value{})
				}
				row = append(row, model.Value{})
			}
			row[i] = toValue(val)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		t.Rows = append(t.Rows, row)
	}
	return t, nil
}

func toValue(v any) model.Value {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err == nil {
			return model.Value{Num: &f}
		}
		return model.Value{Text: x.String()}
	case string:
		return model.Value{Text: x}
	case bool:
		return model.Value{Text: strconv.FormatBool(x)}
	}
	return model.Value{}
}

// DAXEngine runs DAX on one semantic model through executeQueries.
type DAXEngine struct {
	Client      *Client
	Workspace   string
	Dataset     string
	Impersonate string
	// Text lists Table[Column] refs that hold text.
	Text map[string]bool
	// Tokens, when set, sign the model's queries instead of the client's
	// own: auth.token_env_by_source.
	Tokens entra.Tokens
}

// Dialect is "dax".
func (e *DAXEngine) Dialect() string { return "dax" }

// Compile writes a query as DAX.
func (e *DAXEngine) Compile(q model.Query) (string, error) {
	return dax.Compile(q, dax.Options{Text: e.Text})
}

// Execute runs one query.
func (e *DAXEngine) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	t, err := e.Client.ExecuteQueries(withTokens(ctx, e.Tokens), e.Workspace, e.Dataset, text, e.Impersonate)
	if err != nil {
		return nil, err
	}
	if len(t.Rows) >= DAXMaxRows {
		return nil, fmt.Errorf("the query returned %d rows, the most executeQueries allows", len(t.Rows))
	}
	return t, nil
}

// SampleValues lists up to n values of a column, in sorted order.
func (e *DAXEngine) SampleValues(ctx context.Context, d model.Dimension, n int) ([]string, error) {
	col := dax.ColumnRef(d.Ref())
	q := fmt.Sprintf("EVALUATE TOPN(%d,\n  FILTER(VALUES(%s), NOT ISBLANK(%s)),\n  %s, ASC)\nORDER BY %s", n, col, col, col, col)
	t, err := e.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range t.Rows {
		if len(r) == 0 {
			continue
		}
		if r[0].Text != "" {
			out = append(out, r[0].Text)
		} else if r[0].Num != nil {
			out = append(out, model.FormatPlain(*r[0].Num))
		}
	}
	return out, nil
}

var scalarDAX = regexp.MustCompile(`(?s)^\s*EVALUATE\s+ROW\(\s*"v"\s*,(.*)\)\s*$`)

// ExecuteBatch runs many queries with as few calls as it can: one-number
// queries of the form EVALUATE ROW("v", x) are put together, BatchSize at a
// time, into one EVALUATE ROW("v0", x0, "v1", x1, ...). If a batch fails
// because of one bad expression, its queries are run one by one so only that
// one fails.
func (e *DAXEngine) ExecuteBatch(ctx context.Context, texts []string) ([]*model.ResultTable, []error) {
	res := make([]*model.ResultTable, len(texts))
	errs := make([]error, len(texts))
	var group []int
	flush := func() {
		if len(group) == 0 {
			return
		}
		if len(group) == 1 {
			res[group[0]], errs[group[0]] = e.Execute(ctx, texts[group[0]])
			group = nil
			return
		}
		var b strings.Builder
		b.WriteString("EVALUATE ROW(")
		for k, i := range group {
			if k > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, "\n  \"v%d\", %s", k, strings.TrimSpace(scalarDAX.FindStringSubmatch(texts[i])[1]))
		}
		b.WriteString(")")
		t, err := e.Execute(ctx, b.String())
		if err == nil && len(t.Rows) == 1 && len(t.Rows[0]) == len(group) {
			for k, i := range group {
				res[i] = &model.ResultTable{Columns: []string{"[v]"}, Rows: [][]model.Value{{t.Rows[0][k]}}}
			}
		} else {
			for _, i := range group {
				if ctx.Err() != nil {
					errs[i] = ctx.Err()
					continue
				}
				res[i], errs[i] = e.Execute(ctx, texts[i])
			}
		}
		group = nil
	}
	for i, text := range texts {
		if scalarDAX.MatchString(text) {
			group = append(group, i)
			if len(group) == BatchSize {
				flush()
			}
			continue
		}
		res[i], errs[i] = e.Execute(ctx, text)
	}
	flush()
	return res, errs
}
