// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package bigquery runs read-only queries on Google BigQuery through its REST
// API, with no Google SDK: one dry run that must say the query is a SELECT,
// then the query itself, with a cap on the bytes it may bill.
package bigquery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/netx"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// Endpoint is BigQuery's REST API.
const Endpoint = "https://bigquery.googleapis.com"

// Scope is the read-only BigQuery scope. It lets a sign-in run queries and
// read tables, and nothing else.
const Scope = "https://www.googleapis.com/auth/bigquery.readonly"

// UserAgent is sent with every request.
var UserAgent = "countermark/dev"

// MaxRows caps what a query returns. Countermark's own queries return one
// value or a short list.
const MaxRows = 100000

// Tokens gives an OAuth access token for BigQuery.
type Tokens interface {
	Token(ctx context.Context) (string, error)
}

// ADC signs in with Google's Application Default Credentials: what
// gcloud auth application-default login saved, a key file named by
// GOOGLE_APPLICATION_CREDENTIALS, or the machine's own account on Google
// Cloud.
type ADC struct{}

// Token finds the credentials and gets a token.
func (ADC) Token(ctx context.Context) (string, error) {
	creds, err := google.FindDefaultCredentials(ctx, Scope)
	if err != nil {
		return "", &SignInError{Err: err}
	}
	t, err := creds.TokenSource.Token()
	if err != nil {
		return "", &SignInError{Err: err}
	}
	return t.AccessToken, nil
}

// SignInError is a sign-in that failed before any query.
type SignInError struct{ Err error }

func (e *SignInError) Error() string { return "Google sign-in: " + e.Err.Error() }
func (e *SignInError) Unwrap() error { return e.Err }

// APIError is BigQuery's answer to a request it refused.
type APIError struct {
	Status  int
	Reason  string // like accessDenied, notFound, invalidQuery
	Message string
}

func (e *APIError) Error() string {
	msg := strings.Join(strings.Fields(e.Message), " ")
	if e.Reason != "" {
		return fmt.Sprintf("BigQuery refused the request (%s): %s", e.Reason, msg)
	}
	return fmt.Sprintf("BigQuery refused the request (HTTP %d): %s", e.Status, msg)
}

// NotSelect is a query the dry run says isn't a SELECT.
type NotSelect struct{ Type string }

func (e *NotSelect) Error() string {
	return "refused to send a query that might not only read: BigQuery's dry run says it's a " + e.Type + ", not a SELECT"
}

// Client runs queries in one project.
type Client struct {
	Endpoint string // Endpoint unless a test or emulator sets it
	Project  string // the project that runs and pays for the queries
	Location string // optional, like US or EU
	Dataset  string // optional default dataset for names with no dataset
	// MaxBytes caps the bytes one query may bill. BigQuery fails the
	// query, before it runs, if it would read more.
	MaxBytes int64
	Tokens   Tokens
	HTTP     *http.Client
}

func (c *Client) endpoint() string {
	if c.Endpoint != "" {
		return strings.TrimRight(c.Endpoint, "/")
	}
	return Endpoint
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 3 * time.Minute}
}

type tableRef struct {
	ProjectID string `json:"projectId"`
	DatasetID string `json:"datasetId"`
}

func (c *Client) defaultDataset() *tableRef {
	if c.Dataset == "" {
		return nil
	}
	p, d := c.Project, c.Dataset
	if i := strings.IndexByte(d, '.'); i >= 0 {
		p, d = d[:i], d[i+1:]
	}
	return &tableRef{ProjectID: p, DatasetID: d}
}

type field struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Mode string `json:"mode"`
}

type queryResult struct {
	JobComplete bool `json:"jobComplete"`
	JobRef      struct {
		JobID    string `json:"jobId"`
		Location string `json:"location"`
	} `json:"jobReference"`
	Schema struct {
		Fields []field `json:"fields"`
	} `json:"schema"`
	Rows []struct {
		F []struct {
			V any `json:"v"`
		} `json:"f"`
	} `json:"rows"`
	PageToken string `json:"pageToken"`
}

// Query checks the query, asks BigQuery for a dry run, and runs it only if
// the dry run says it's a SELECT.
func (c *Client) Query(ctx context.Context, text string) (*model.ResultTable, error) {
	if err := readonly.CheckSelect(text); err != nil {
		return nil, err
	}
	if err := c.dryRun(ctx, text); err != nil {
		return nil, err
	}
	body := map[string]any{
		"query":        text,
		"useLegacySql": false,
		"timeoutMs":    60000,
		"maxResults":   10000,
		"labels":       map[string]string{"source": "countermark"},
	}
	if c.MaxBytes > 0 {
		body["maximumBytesBilled"] = strconv.FormatInt(c.MaxBytes, 10)
	}
	if c.Location != "" {
		body["location"] = c.Location
	}
	if ds := c.defaultDataset(); ds != nil {
		body["defaultDataset"] = ds
	}
	var r queryResult
	if err := c.call(ctx, http.MethodPost, "/bigquery/v2/projects/"+url.PathEscape(c.Project)+"/queries", nil, body, &r); err != nil {
		return nil, err
	}
	t := &model.ResultTable{}
	first := true
	for {
		for !r.JobComplete {
			if err := c.results(ctx, &r, ""); err != nil {
				return nil, err
			}
		}
		if first {
			for _, f := range r.Schema.Fields {
				t.Columns = append(t.Columns, f.Name)
			}
			first = false
		}
		for _, row := range r.Rows {
			vals := make([]model.Value, len(t.Columns))
			for i := range vals {
				if i < len(row.F) {
					vals[i] = value(row.F[i].V, r.Schema.Fields[i].Type)
				}
			}
			t.Rows = append(t.Rows, vals)
			if len(t.Rows) > MaxRows {
				return nil, fmt.Errorf("the query returned more than %d rows", MaxRows)
			}
		}
		if r.PageToken == "" {
			return t, nil
		}
		next := r.PageToken
		r = queryResult{JobRef: r.JobRef, Schema: r.Schema}
		if err := c.results(ctx, &r, next); err != nil {
			return nil, err
		}
	}
}

// results reads a query job's result: it waits for the job, or reads the
// next page.
func (c *Client) results(ctx context.Context, r *queryResult, page string) error {
	q := url.Values{"timeoutMs": {"60000"}, "maxResults": {"10000"}}
	if r.JobRef.Location != "" {
		q.Set("location", r.JobRef.Location)
	}
	if page != "" {
		q.Set("pageToken", page)
	}
	ref := r.JobRef
	schema := r.Schema
	if err := c.call(ctx, http.MethodGet, "/bigquery/v2/projects/"+url.PathEscape(c.Project)+"/queries/"+url.PathEscape(ref.JobID), q, nil, r); err != nil {
		return err
	}
	if r.JobRef.JobID == "" {
		r.JobRef = ref
	}
	if len(r.Schema.Fields) == 0 {
		r.Schema = schema
	}
	return nil
}

// dryRun asks BigQuery what kind of statement the query is, without
// running it, and refuses anything but a SELECT.
func (c *Client) dryRun(ctx context.Context, text string) error {
	q := map[string]any{"query": text, "useLegacySql": false}
	if ds := c.defaultDataset(); ds != nil {
		q["defaultDataset"] = ds
	}
	// A job ID of our own: BigQuery accepts one, and the emulator needs it.
	ref := map[string]string{"projectId": c.Project, "jobId": "countermark_dryrun_" + strconv.FormatInt(time.Now().UnixNano(), 36)}
	if c.Location != "" {
		ref["location"] = c.Location
	}
	job := map[string]any{"configuration": map[string]any{"dryRun": true, "query": q}, "jobReference": ref}
	var out struct {
		Statistics struct {
			Query struct {
				StatementType string `json:"statementType"`
			} `json:"query"`
		} `json:"statistics"`
	}
	if err := c.call(ctx, http.MethodPost, "/bigquery/v2/projects/"+url.PathEscape(c.Project)+"/jobs", nil, job, &out); err != nil {
		return err
	}
	if st := out.Statistics.Query.StatementType; st != "SELECT" {
		if st == "" {
			st = "statement of no known type"
		}
		return &NotSelect{Type: st}
	}
	return nil
}

// value turns a cell into a number or text, by the column's type.
func value(v any, typ string) model.Value {
	s, ok := v.(string)
	if !ok {
		return model.Value{}
	}
	switch strings.ToUpper(typ) {
	case "INTEGER", "INT64", "FLOAT", "FLOAT64", "NUMERIC", "BIGNUMERIC":
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return model.Value{Num: &f}
		}
	case "TIMESTAMP":
		// seconds since 1970, as text
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			sec := int64(f)
			return model.Value{Text: time.Unix(sec, int64((f-float64(sec))*1e9)).UTC().Format("2006-01-02T15:04:05")}
		}
	}
	return model.Value{Text: s}
}

// call sends one request and decodes the answer into out. It retries 429,
// 500, 502, 503 and 504, and a dropped connection, a few times.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		u := c.endpoint() + path
		if len(query) > 0 {
			u += "?" + query.Encode()
		}
		tok, err := c.Tokens.Token(ctx)
		if err != nil {
			return err
		}
		var rd io.Reader
		if payload != nil {
			rd = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", UserAgent)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.httpClient().Do(req)
		var b []byte
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(res.Body, 64<<20))
			_ = res.Body.Close()
		}
		if err != nil {
			// Every call only reads, so a dropped one can be sent again.
			if attempt < netx.Retries && netx.Retry(ctx, err, true) {
				if err := sleep(ctx, netx.Backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			if netx.CutOff(err) {
				return netx.Plain("BigQuery", err)
			}
			if p := netx.Explain(err, netx.Target{URL: c.endpoint(), Setting: "engine.bigquery"}); p != nil {
				return p
			}
			return fmt.Errorf("can't reach %s: %w", c.endpoint(), err)
		}
		if res.StatusCode/100 == 2 {
			if out != nil && len(b) > 0 {
				if err := json.Unmarshal(b, out); err != nil {
					return fmt.Errorf("BigQuery's answer from %s can't be read: %w", path, err)
				}
			}
			return nil
		}
		switch res.StatusCode {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			if attempt < netx.Retries {
				if err := sleep(ctx, netx.Backoff(attempt)); err != nil {
					return err
				}
				continue
			}
		}
		ae := &APIError{Status: res.StatusCode, Message: strings.TrimSpace(string(b))}
		var e struct {
			Error struct {
				Message string `json:"message"`
				Errors  []struct {
					Reason string `json:"reason"`
				} `json:"errors"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			ae.Message = e.Error.Message
			if len(e.Error.Errors) > 0 {
				ae.Reason = e.Error.Errors[0].Reason
			}
		}
		if len(ae.Message) > 500 {
			ae.Message = ae.Message[:500]
		}
		return ae
	}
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

// IsSignIn reports whether err is a sign-in problem.
func IsSignIn(err error) bool {
	var se *SignInError
	return errors.As(err, &se)
}
