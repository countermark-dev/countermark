// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/databricks/databrickstest"
	"github.com/countermark-dev/countermark/internal/engines/dbsql"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/model"
)

func noSleep(context.Context, time.Duration) error { return nil }

func client(f *databrickstest.Server) *Client {
	c := NewClient(f.URL, StaticToken(databrickstest.Token))
	c.HTTP, c.Sleep = f.Client(), noSleep
	return c
}

func TestNormalizeHost(t *testing.T) {
	for in, want := range map[string]string{
		"adb-123.7.azuredatabricks.net":           "https://adb-123.7.azuredatabricks.net",
		"https://dbc-a1.cloud.databricks.com/":    "https://dbc-a1.cloud.databricks.com",
		"https://x.cloud.databricks.com/?o=12345": "https://x.cloud.databricks.com",
	} {
		if got := NormalizeHost(in); got != want {
			t.Errorf("%s: got %s", in, got)
		}
	}
}

func TestClientCredentials(t *testing.T) {
	f := databrickstest.New(t)
	cc := &ClientCredentials{Host: f.URL, ClientID: "sp-id", Secret: "sp-secret", HTTP: f.Client()}
	for range 2 {
		if tok, err := cc.Token(context.Background()); err != nil || tok != databrickstest.Token {
			t.Fatalf("%q %v", tok, err)
		}
	}
	if len(f.TokenCalls) != 1 || f.TokenCalls[0] != "client_credentials" {
		t.Fatalf("token calls %v", f.TokenCalls)
	}
	bad := &ClientCredentials{Host: f.URL, ClientID: "sp-id", Secret: "wrong", HTTP: f.Client()}
	if _, err := bad.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "Client authentication failed") {
		t.Fatalf("got %v", err)
	}
}

type memRing struct {
	mu sync.Mutex
	m  map[string]string
}

func (r *memRing) Get(s, u string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.m[s+u]
	if !ok {
		return "", entra.ErrNoSecret
	}
	return v, nil
}

func (r *memRing) Set(s, u, v string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]string{}
	}
	r.m[s+u] = v
	return nil
}

func (r *memRing) Delete(s, u string) error { return nil }

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestUserOAuth(t *testing.T) {
	f := databrickstest.New(t)
	dir, ring := t.TempDir(), &memRing{}
	port := freePort(t)
	var opened string
	u := &UserOAuth{Host: f.URL, HTTP: f.Client(), Store: entra.NewSealedFile(dir, "databricks-tokens.bin", ring), Port: port, Wait: 10 * time.Second, NoBrowser: func() string { return "" },
		Open: func(auth string) error {
			opened = auth
			p, err := url.Parse(auth)
			if err != nil {
				return err
			}
			q := p.Query()
			if p.Path != "/oidc/v1/authorize" || q.Get("client_id") != "databricks-cli" || q.Get("code_challenge_method") != "S256" ||
				q.Get("scope") != "all-apis offline_access" || q.Get("redirect_uri") != "http://localhost:"+strconv.Itoa(port) {
				t.Errorf("authorize URL %s", auth)
			}
			// The browser comes back with a code.
			go func() {
				res, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/?code=code-1&state=" + url.QueryEscape(q.Get("state")))
				if err == nil {
					_ = res.Body.Close()
				}
			}()
			return nil
		}}
	tok, err := u.Token(context.Background())
	if err != nil || tok != databrickstest.Token || opened == "" {
		t.Fatalf("%q %v", tok, err)
	}
	// A new run uses the saved refresh token, without the browser.
	u2 := &UserOAuth{Host: f.URL, HTTP: f.Client(), Store: entra.NewSealedFile(dir, "databricks-tokens.bin", ring), NoBrowser: func() string { return "" },
		Open: func(string) error { t.Error("opened the browser again"); return nil }}
	if tok, err := u2.Token(context.Background()); err != nil || tok != databrickstest.Token {
		t.Fatalf("%q %v", tok, err)
	}
	if got := strings.Join(f.TokenCalls, ","); got != "authorization_code,refresh_token" {
		t.Fatalf("token calls %s", got)
	}
	if ok, _ := u2.CacheStatus(); !ok {
		t.Fatal("not saved")
	}
}

func TestCLITokens(t *testing.T) {
	var args []string
	c := &CLITokens{Host: "adb-1.2.azuredatabricks.net", Run: func(_ context.Context, name string, a ...string) ([]byte, error) {
		args = append([]string{name}, a...)
		return []byte(`{"access_token":"cli-token","token_type":"Bearer","expiry":"2099-01-01T00:00:00Z"}`), nil
	}}
	if tok, err := c.Token(context.Background()); err != nil || tok != "cli-token" {
		t.Fatalf("%q %v", tok, err)
	}
	if strings.Join(args, " ") != "databricks auth token --host https://adb-1.2.azuredatabricks.net" {
		t.Fatalf("ran %v", args)
	}
}

func TestExecute(t *testing.T) {
	f := databrickstest.New(t)
	c := client(f)
	ctx := context.Background()
	f.Slow = true
	f.Throttle.Store(2)
	r, err := c.Execute(ctx, databrickstest.Warehouse, "SELECT COUNT(*) AS v FROM `main`.`sales`.`returns`")
	if err != nil || len(r.Rows) != 1 || r.Rows[0][0].Num == nil {
		t.Fatalf("%+v %v", r, err)
	}
	f.Slow = false
	f.FailSQL = "nope"
	_, err = c.Execute(ctx, databrickstest.Warehouse, "SELECT nope FROM t")
	var se *SQLError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "UNRESOLVED_COLUMN") {
		t.Fatalf("got %v", err)
	}
	if _, err := c.Execute(ctx, "other", "SELECT 1"); !NotFound(err) {
		t.Fatalf("got %v", err)
	}
}

func TestMetricView(t *testing.T) {
	f := databrickstest.New(t)
	c := client(f)
	info, err := c.Describe(context.Background(), databrickstest.Warehouse, databrickstest.View)
	if err != nil {
		t.Fatal(err)
	}
	cat, view, err := MetricView(databrickstest.View, info, 7)
	if err != nil {
		t.Fatal(err)
	}
	if view.DateField != "Order Date" || cat.Calendar == nil || !cat.Calendar.HasFiscal() || cat.Calendar.Year != dbsql.YearField {
		t.Fatalf("view %+v calendar %+v", view, cat.Calendar)
	}
	units := map[string]model.Unit{}
	for _, m := range cat.Measures {
		units[m.Name] = m.Unit
	}
	if units["Revenue"] != model.UnitCurrency || units["Orders"] != model.UnitCount || units["Average Order"] != model.UnitNumber {
		t.Fatalf("units %v", units)
	}
	var dims []string
	for _, d := range cat.Dimensions {
		dims = append(dims, d.Column)
	}
	if strings.Join(dims, ",") != "Country,Category" {
		t.Fatalf("dimensions %v", dims)
	}
	if _, _, err := MetricView("x", &TableInfo{}, 0); err == nil {
		t.Fatal("a table with no definition was read as a metric view")
	}
}

func TestAsk(t *testing.T) {
	f := databrickstest.New(t)
	c := client(f)
	v := 1234.5
	f.Answer = func(q string) databrickstest.Reply {
		return databrickstest.Reply{Text: "Revenue in 2025 was $1,234.50.", SQL: "SELECT MEASURE(`Revenue`) FROM main.sales.orders_mv", Value: &v}
	}
	a, err := c.Ask(context.Background(), databrickstest.Space, "What was revenue in 2025?", AskOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Text != "Revenue in 2025 was $1,234.50." || !strings.Contains(a.Query, "MEASURE(`Revenue`)") || a.Rows == nil || *a.Rows.Rows[0][0].Num != 1234.5 {
		t.Fatalf("%+v", a)
	}
	if f.Deleted != 1 || f.Polls < 2 {
		t.Fatalf("deleted %d, polls %d", f.Deleted, f.Polls)
	}
	// Rate limited twice, then answered.
	f.RateLimit.Store(2)
	ag := &Agent{C: c, Space: databrickstest.Space}
	r, err := ag.Ask(context.Background(), "How many orders?")
	if err != nil || r.Dialect != "databricks-sql" {
		t.Fatalf("%+v %v", r, err)
	}
	if len(f.Asked) != 4 {
		t.Fatalf("asked %d times", len(f.Asked))
	}
	// Each question is its own conversation, and each is deleted.
	if f.Deleted != 4 {
		t.Fatalf("deleted %d", f.Deleted)
	}
}

func TestFindSpace(t *testing.T) {
	f := databrickstest.New(t)
	c := client(f)
	ctx := context.Background()
	if s, err := c.FindSpace(ctx, "sales genie"); err != nil || s.ID != databrickstest.Space {
		t.Fatalf("%+v %v", s, err)
	}
	if s, err := c.FindSpace(ctx, databrickstest.Space); err != nil || s.WarehouseID != databrickstest.Warehouse {
		t.Fatalf("%+v %v", s, err)
	}
	var nf *SpaceNotFound
	if _, err := c.FindSpace(ctx, "Finance"); !errors.As(err, &nf) || !strings.Contains(err.Error(), "Marketing, Sales Genie") {
		t.Fatalf("got %v", err)
	}
	full, err := c.Space(ctx, databrickstest.Space, true)
	if err != nil {
		t.Fatal(err)
	}
	st, err := ParseSetup(full.Serialized)
	if err != nil {
		t.Fatal(err)
	}
	ex, skipped := st.Examples()
	if len(ex) != 2 || skipped != 1 || !strings.Contains(ex[0].Text, "WHERE `Country` = 'Germany'") {
		t.Fatalf("%d examples, %d skipped: %+v", len(ex), skipped, ex)
	}
	f.DenySetup = true
	if _, err := c.Space(ctx, databrickstest.Space, true); !Denied(err) {
		t.Fatalf("got %v", err)
	}
}
