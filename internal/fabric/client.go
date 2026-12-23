// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package fabric talks to Microsoft Fabric and Power BI: the Fabric REST API
// for items and their definitions, the Power BI executeQueries API for DAX,
// and the data agent MCP endpoint.
//
// Endpoints, from the official REST references (checked December 2026):
//
//	GET  {fabric}/v1/workspaces                                     list workspaces
//	GET  {fabric}/v1/workspaces/{ws}/items?type=T                   list items, continuationToken paging, 500 calls/min
//	POST {fabric}/v1/workspaces/{ws}/items/{id}/getDefinition       200, or 202 and a long-running operation
//	POST {fabric}/v1/workspaces/{ws}/reports/{id}/getDefinition     a report's definition, the same way
//	GET  {fabric}/v1/operations/{op}  then  /v1/operations/{op}/result
//	GET  {fabric}/v1/workspaces/{ws}/lakehouses/{id}                properties.sqlEndpointProperties.connectionString
//	GET  {fabric}/v1/workspaces/{ws}/warehouses/{id}                properties.connectionString
//	GET  {fabric}/v1/workspaces/{ws}/kqlDatabases/{id}              properties.queryServiceUri (Items - Get KQL Database)
//	GET  {powerbi}/v1.0/myorg/groups/{ws}/datasets/{id}             isEffectiveIdentityRequired, isEffectiveIdentityRolesRequired
//	POST {powerbi}/v1.0/myorg/groups/{ws}/datasets/{id}/executeQueries
package fabric

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/netx"
)

// Default API roots.
const (
	FabricURL  = "https://api.fabric.microsoft.com"
	PowerBIURL = "https://api.powerbi.com"
)

// Client calls the Fabric and Power BI REST APIs.
type Client struct {
	Tokens     entra.Tokens
	HTTP       *http.Client
	FabricURL  string
	PowerBIURL string
	// Sleep waits between polls and retries. Tests make it instant.
	Sleep func(ctx context.Context, d time.Duration) error
	// Retries is how many times a 429 or 5xx is retried.
	Retries int

	// executeQueries allows 120 query requests per minute per user.
	dax *limiter
	mu  sync.Mutex
}

// NewClient makes a client with the default roots.
func NewClient(tokens entra.Tokens) *Client {
	return &Client{Tokens: tokens, FabricURL: FabricURL, PowerBIURL: PowerBIURL}
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) retries() int {
	if c.Retries > 0 {
		return c.Retries
	}
	return 5
}

// APIError is an error response from Fabric or Power BI.
type APIError struct {
	Status  int
	Code    string
	Message string
	URL     string
	// RetryAfter is set on 429 answers.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code != "" {
		return fmt.Sprintf("%s (HTTP %d, %s)", msg, e.Status, e.Code)
	}
	return fmt.Sprintf("%s (HTTP %d)", msg, e.Status)
}

// HasCode reports whether err is a Fabric API error with this errorCode.
func HasCode(err error, code string) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == code
}

// IsStatus reports whether err is an APIError with one of the statuses.
func IsStatus(err error, status ...int) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	for _, s := range status {
		if ae.Status == s {
			return true
		}
	}
	return false
}

// errorBody reads both shapes: Fabric's {errorCode, message} and Power BI's {error: {code, message}}.
func errorBody(status int, u string, h http.Header, b []byte) *APIError {
	e := &APIError{Status: status, URL: u}
	var v struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
		Error     *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details []struct {
				Message string `json:"message"`
				Detail  *struct {
					Value string `json:"value"`
				} `json:"detail"`
			} `json:"details"`
			PbiError *struct {
				Code    string `json:"code"`
				Details []struct {
					Detail *struct {
						Value string `json:"value"`
					} `json:"detail"`
				} `json:"details"`
			} `json:"pbi.error"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &v) == nil {
		e.Code, e.Message = v.ErrorCode, v.Message
		if v.Error != nil {
			e.Code, e.Message = v.Error.Code, v.Error.Message
			for _, d := range v.Error.Details {
				if d.Detail != nil && d.Detail.Value != "" {
					e.Message = strings.TrimSpace(e.Message + ". " + d.Detail.Value)
				} else if d.Message != "" {
					e.Message = strings.TrimSpace(e.Message + ". " + d.Message)
				}
			}
			if pe := v.Error.PbiError; pe != nil {
				if e.Code == "" {
					e.Code = pe.Code
				}
				for _, d := range pe.Details {
					if d.Detail != nil && d.Detail.Value != "" {
						e.Message = strings.TrimPrefix(strings.TrimSpace(e.Message+". "+d.Detail.Value), ". ")
					}
				}
			}
		}
	}
	if s := h.Get("Retry-After"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			e.RetryAfter = time.Duration(n) * time.Second
		}
	}
	return e
}

type response struct {
	status int
	header http.Header
	body   []byte
}

// call sends one request with a bearer token, retrying throttling, server
// errors and dropped connections. Every call here only reads: GETs, DAX
// queries (executeQueries) and getDefinition, which starts an operation
// that changes nothing. So a dropped connection is always retried.
// readPosts are the only POST requests the client sends. Each one reads:
// getDefinition returns an item's definition (Microsoft asks for a write
// permission to call it, but it changes nothing), and executeQueries runs a
// DAX query, which can't change data and is checked by readonly.Check first.
var readPosts = []string{"/getDefinition", "/executeQueries"}

// readOnly refuses any request that could change something in Fabric before
// it's sent: only GET, and POST to the read endpoints above.
func readOnly(method, u string) error {
	if method == http.MethodGet {
		return nil
	}
	if method == http.MethodPost {
		p := u
		if i := strings.IndexAny(p, "?#"); i >= 0 {
			p = p[:i]
		}
		for _, r := range readPosts {
			if strings.HasSuffix(p, r) {
				return nil
			}
		}
	}
	return fmt.Errorf("countermark only reads from Fabric, so it refused to send %s %s", method, u)
}

func (c *Client) call(ctx context.Context, scope, method, u string, in any) (*response, error) {
	to := "Fabric"
	if scope == entra.ScopePowerBI {
		to = "Power BI"
	}
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return nil, err
		}
	}
	if err := readOnly(method, u); err != nil {
		return nil, err
	}
	tokens := c.Tokens
	if t, ok := ctx.Value(tokensKey{}).(entra.Tokens); ok && t != nil {
		tokens = t
	}
	for attempt := 0; ; attempt++ {
		tok, err := tokens.Token(ctx, scope)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.http().Do(req)
		var b []byte
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(res.Body, 64<<20))
			_ = res.Body.Close()
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if netx.Retry(ctx, err, true) && attempt < c.retries() {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, netx.Plainly(netx.Plain(to, err), netx.Target{URL: u})
		}
		if res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500 {
			ae := errorBody(res.StatusCode, u, res.Header, b)
			if attempt < c.retries() {
				wait := ae.RetryAfter
				if wait == 0 {
					wait = backoff(attempt)
				}
				if err := c.sleep(ctx, wait); err != nil {
					return nil, err
				}
				continue
			}
			return nil, ae
		}
		if res.StatusCode >= 400 {
			return nil, errorBody(res.StatusCode, u, res.Header, b)
		}
		return &response{status: res.StatusCode, header: res.Header, body: b}, nil
	}
}

// tokensKey carries the tokens for one source's requests in a context.
type tokensKey struct{}

// withTokens makes the client's requests in ctx use t instead of its own.
func withTokens(ctx context.Context, t entra.Tokens) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, tokensKey{}, t)
}

func backoff(attempt int) time.Duration {
	d := time.Second << attempt
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

func (c *Client) getJSON(ctx context.Context, scope, u string, out any) error {
	r, err := c.call(ctx, scope, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(r.body, out); err != nil {
		return netx.UnreadableAnswer("Fabric", r.body, err, NetworkFix)
	}
	return nil
}

// NetworkFix is the fix for an answer that isn't from Fabric: a proxy or a
// sign-in page in the way.
const NetworkFix = "A proxy or a sign-in page may be in the way. Check your network or proxy."

// Workspace is a Fabric workspace.
type Workspace struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Type        string `json:"type"`
	CapacityID  string `json:"capacityId"`
}

// Item is a Fabric item.
type Item struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Type        string `json:"type"`
	WorkspaceID string `json:"workspaceId"`
}

type page[T any] struct {
	Value             []T    `json:"value"`
	ContinuationToken string `json:"continuationToken"`
	ContinuationURI   string `json:"continuationUri"`
}

func listAll[T any](ctx context.Context, c *Client, u string) ([]T, error) {
	var out []T
	next := u
	for next != "" {
		var p page[T]
		if err := c.getJSON(ctx, entra.ScopeFabric, next, &p); err != nil {
			return nil, err
		}
		out = append(out, p.Value...)
		switch {
		case p.ContinuationURI != "":
			next = p.ContinuationURI
		case p.ContinuationToken != "":
			pu, _ := url.Parse(u)
			q := pu.Query()
			q.Set("continuationToken", p.ContinuationToken)
			pu.RawQuery = q.Encode()
			next = pu.String()
		default:
			next = ""
		}
	}
	return out, nil
}

// Workspaces lists the workspaces the caller can see.
func (c *Client) Workspaces(ctx context.Context) ([]Workspace, error) {
	return listAll[Workspace](ctx, c, c.FabricURL+"/v1/workspaces")
}

// Items lists items of one type in a workspace. An empty type lists all.
func (c *Client) Items(ctx context.Context, ws, typ string) ([]Item, error) {
	u := c.FabricURL + "/v1/workspaces/" + url.PathEscape(ws) + "/items"
	if typ != "" {
		u += "?type=" + url.QueryEscape(typ)
	}
	return listAll[Item](ctx, c, u)
}

// Part is one file of an item definition.
type Part struct {
	Path        string `json:"path"`
	Payload     string `json:"payload"`
	PayloadType string `json:"payloadType"`
}

// Text decodes an InlineBase64 payload.
func (p Part) Text() (string, error) {
	if p.PayloadType != "" && p.PayloadType != "InlineBase64" {
		return "", fmt.Errorf("%s has payload type %s", p.Path, p.PayloadType)
	}
	b, err := base64.StdEncoding.DecodeString(p.Payload)
	if err != nil {
		return "", fmt.Errorf("%s isn't valid base64: %w", p.Path, err)
	}
	return strings.TrimPrefix(string(b), "\uFEFF"), nil
}

type definitionResponse struct {
	Definition struct {
		Format string `json:"format"`
		Parts  []Part `json:"parts"`
	} `json:"definition"`
}

// Definition gets an item's definition, waiting for the long-running
// operation when the API answers 202. format may be empty. scope is the
// write scope the item type needs (entra.ScopeAgentDefinition or
// entra.ScopeModelDefinition): Microsoft's API asks for write permission
// to read a definition.
func (c *Client) Definition(ctx context.Context, ws, id, format, scope string) ([]Part, error) {
	u := c.FabricURL + "/v1/workspaces/" + url.PathEscape(ws) + "/items/" + url.PathEscape(id) + "/getDefinition"
	if format != "" {
		u += "?format=" + url.QueryEscape(format)
	}
	r, err := c.call(ctx, scope, http.MethodPost, u, nil)
	if err != nil {
		return nil, err
	}
	return c.definitionParts(ctx, r, scope)
}

// definitionParts reads the parts of a getDefinition answer, first waiting
// for the long-running operation when the answer was 202.
func (c *Client) definitionParts(ctx context.Context, r *response, scope string) ([]Part, error) {
	var err error
	if r.status == http.StatusAccepted {
		if r, err = c.waitOperation(ctx, r, scope); err != nil {
			return nil, err
		}
	}
	var d definitionResponse
	if err := json.Unmarshal(r.body, &d); err != nil {
		return nil, fmt.Errorf("the definition can't be read: %w", err)
	}
	return d.Definition.Parts, nil
}

// waitOperation polls a long-running operation until it ends, then fetches
// its result. Fabric checks the operation against the scope of the call that
// started it, so polls use the same scope.
func (c *Client) waitOperation(ctx context.Context, r *response, scope string) (*response, error) {
	op := r.header.Get("x-ms-operation-id")
	loc := r.header.Get("Location")
	if loc == "" && op == "" {
		return nil, errors.New("the API started a long-running operation without saying where to follow it")
	}
	if loc == "" {
		loc = c.FabricURL + "/v1/operations/" + url.PathEscape(op)
	}
	wait := retryAfter(r.header, 2*time.Second)
	deadline := time.Now().Add(10 * time.Minute)
	for {
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
		pr, err := c.call(ctx, scope, http.MethodGet, loc, nil)
		if err != nil {
			return nil, err
		}
		var st struct {
			Status string `json:"status"`
			Error  *struct {
				ErrorCode string `json:"errorCode"`
				Message   string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(pr.body, &st)
		switch st.Status {
		case "Succeeded":
			res := pr.header.Get("Location")
			if res == "" {
				res = strings.TrimSuffix(loc, "/") + "/result"
			}
			return c.call(ctx, scope, http.MethodGet, res, nil)
		case "Failed", "Cancelled":
			e := &APIError{Status: http.StatusOK, Message: "the operation " + strings.ToLower(st.Status)}
			if st.Error != nil {
				e.Code, e.Message = st.Error.ErrorCode, st.Error.Message
			}
			return nil, e
		}
		if time.Now().After(deadline) {
			return nil, errors.New("the operation didn't finish in 10 minutes")
		}
		wait = retryAfter(pr.header, wait)
	}
}

func retryAfter(h http.Header, def time.Duration) time.Duration {
	if n, err := strconv.Atoi(h.Get("Retry-After")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return def
}

// SQLEndpoint returns the SQL connection string (host name) of a lakehouse or warehouse.
func (c *Client) SQLEndpoint(ctx context.Context, ws string, it Item) (string, error) {
	switch it.Type {
	case "Lakehouse":
		var v struct {
			Properties struct {
				SQLEndpointProperties struct {
					ConnectionString   string `json:"connectionString"`
					ProvisioningStatus string `json:"provisioningStatus"`
				} `json:"sqlEndpointProperties"`
			} `json:"properties"`
		}
		if err := c.getJSON(ctx, entra.ScopeFabric, c.FabricURL+"/v1/workspaces/"+url.PathEscape(ws)+"/lakehouses/"+url.PathEscape(it.ID), &v); err != nil {
			return "", err
		}
		p := v.Properties.SQLEndpointProperties
		if p.ConnectionString == "" {
			if p.ProvisioningStatus != "" && p.ProvisioningStatus != "Success" {
				return "", fmt.Errorf("the SQL analytics endpoint of %s is %s", it.DisplayName, strings.ToLower(p.ProvisioningStatus))
			}
			return "", fmt.Errorf("%s has no SQL analytics endpoint", it.DisplayName)
		}
		return p.ConnectionString, nil
	case "Warehouse":
		var v struct {
			Properties struct {
				ConnectionString string `json:"connectionString"`
			} `json:"properties"`
		}
		if err := c.getJSON(ctx, entra.ScopeFabric, c.FabricURL+"/v1/workspaces/"+url.PathEscape(ws)+"/warehouses/"+url.PathEscape(it.ID), &v); err != nil {
			return "", err
		}
		if v.Properties.ConnectionString == "" {
			return "", fmt.Errorf("%s has no connection string", it.DisplayName)
		}
		return v.Properties.ConnectionString, nil
	}
	return "", fmt.Errorf("%s is a %s, not a lakehouse or warehouse", it.DisplayName, it.Type)
}

// KQLDatabase is a Fabric KQL database, as Items - Get KQL Database
// returns it: where to send queries, and the database's name there.
type KQLDatabase struct {
	ID, DisplayName string
	// QueryURI is properties.queryServiceUri, the Eventhouse's query URI.
	QueryURI string
	// Database is the name queries name the database by.
	Database string
}

// KQLDatabase reads a KQL database's query URI.
func (c *Client) KQLDatabase(ctx context.Context, ws, id string) (*KQLDatabase, error) {
	var v struct {
		ID          string `json:"id"`
		DisplayName string `json:"displayName"`
		Properties  struct {
			QueryServiceURI string `json:"queryServiceUri"`
			// databaseName isn't in the reference as of December 2026;
			// the database goes by the item's name. It's read if sent.
			DatabaseName string `json:"databaseName"`
		} `json:"properties"`
	}
	if err := c.getJSON(ctx, entra.ScopeFabric, c.FabricURL+"/v1/workspaces/"+url.PathEscape(ws)+"/kqlDatabases/"+url.PathEscape(id), &v); err != nil {
		return nil, err
	}
	d := &KQLDatabase{ID: v.ID, DisplayName: v.DisplayName, QueryURI: strings.TrimSpace(v.Properties.QueryServiceURI), Database: v.Properties.DatabaseName}
	if d.Database == "" {
		d.Database = v.DisplayName
	}
	if d.QueryURI == "" {
		return nil, fmt.Errorf("no query URI came back from Fabric for the KQL database %s. Check in Fabric that its eventhouse is running, then run the command again", v.DisplayName)
	}
	if d.Database == "" {
		return nil, fmt.Errorf("no name came back from Fabric for the KQL database %s", id)
	}
	return d, nil
}

// Dataset is a Power BI semantic model, as Get Dataset In Group returns it.
type Dataset struct {
	ID                               string `json:"id"`
	Name                             string `json:"name"`
	ConfiguredBy                     string `json:"configuredBy"`
	IsEffectiveIdentityRequired      bool   `json:"isEffectiveIdentityRequired"`
	IsEffectiveIdentityRolesRequired bool   `json:"isEffectiveIdentityRolesRequired"`
}

// HasRLS reports whether the model uses row-level security.
func (d *Dataset) HasRLS() bool {
	return d.IsEffectiveIdentityRequired || d.IsEffectiveIdentityRolesRequired
}

// Dataset reads a semantic model's settings.
func (c *Client) Dataset(ctx context.Context, ws, id string) (*Dataset, error) {
	var d Dataset
	u := c.PowerBIURL + "/v1.0/myorg/groups/" + url.PathEscape(ws) + "/datasets/" + url.PathEscape(id)
	if err := c.getJSON(ctx, entra.ScopePowerBI, u, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// ResolveWorkspace accepts a workspace ID or name.
func (c *Client) ResolveWorkspace(ctx context.Context, ref string) (*Workspace, error) {
	if ref == "" {
		return nil, errors.New("agent.workspace is empty")
	}
	all, err := c.Workspaces(ctx)
	if err != nil {
		return nil, err
	}
	for _, w := range all {
		if strings.EqualFold(w.ID, ref) || strings.EqualFold(w.DisplayName, ref) {
			w := w
			return &w, nil
		}
	}
	nf := &NotFound{What: "workspace", Name: ref, Have: names(all, func(w Workspace) string { return w.DisplayName })}
	if a, ok := c.Tokens.(interface{ Account() string }); ok {
		nf.As = a.Account()
	}
	return nil, nf
}

// FindItem finds an item of one type by ID or name.
func (c *Client) FindItem(ctx context.Context, ws, typ, ref string) (*Item, error) {
	all, err := c.Items(ctx, ws, typ)
	if err != nil {
		return nil, err
	}
	for _, it := range all {
		if strings.EqualFold(it.ID, ref) || strings.EqualFold(it.DisplayName, ref) {
			it := it
			return &it, nil
		}
	}
	return nil, &NotFound{What: typeLabel(typ), Name: ref, Have: names(all, func(i Item) string { return i.DisplayName })}
}

// NotFound is a name that matched nothing.
type NotFound struct {
	What string
	Name string
	Have []string
	// As is who signed in, when a person did: a missing workspace is often
	// the wrong account.
	As string
}

func (e *NotFound) Error() string {
	var msg string
	if len(e.Have) == 0 {
		msg = fmt.Sprintf("no %s called %q, and there are none you can see", e.What, e.Name)
	} else {
		if len(e.Have) > 8 {
			e.Have = append(e.Have[:8], "...")
		}
		msg = fmt.Sprintf("no %s called %q. You can see: %s", e.What, e.Name, strings.Join(e.Have, ", "))
	}
	if e.As != "" {
		msg += fmt.Sprintf(". You're signed in as %s. If that's the wrong account, run: %s", e.As, entra.SignOutCommand)
	}
	return msg
}

func names[T any](all []T, f func(T) string) []string {
	var out []string
	for _, v := range all {
		out = append(out, f(v))
	}
	return out
}

func typeLabel(t string) string {
	switch t {
	case "DataAgent":
		return "data agent"
	case "SemanticModel":
		return "semantic model"
	case "Report":
		return "report"
	case "":
		return "item"
	}
	return strings.ToLower(t)
}
