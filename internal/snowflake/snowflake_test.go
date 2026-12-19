// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package snowflake_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/snowflake"
	"github.com/countermark-dev/countermark/internal/snowflake/snowflaketest"
)

func noSleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func client(f *snowflaketest.Server) *snowflake.Client {
	c := snowflake.NewClient(f.URL, snowflake.StaticToken{Value: snowflaketest.Token, Kind: snowflake.TypePAT})
	c.HTTP, c.Sleep, c.Warehouse = f.Client(), noSleep, snowflaketest.Warehouse
	return c
}

func TestAccount(t *testing.T) {
	for _, tc := range []struct{ in, host, jwt string }{
		{"myorg-myaccount", "https://myorg-myaccount.snowflakecomputing.com", "MYORG-MYACCOUNT"},
		{"myorg.my_account", "https://myorg-my-account.snowflakecomputing.com", "MYORG-MY_ACCOUNT"},
		{"https://myorg-myaccount.snowflakecomputing.com/", "https://myorg-myaccount.snowflakecomputing.com", "MYORG-MYACCOUNT"},
		{"xy12345.us-east-2.aws", "https://xy12345.us-east-2.aws.snowflakecomputing.com", "XY12345"},
		{"xy12345", "https://xy12345.snowflakecomputing.com", "XY12345"},
		{"xy12345.west-us-2.azure.snowflakecomputing.com", "https://xy12345.west-us-2.azure.snowflakecomputing.com", "XY12345"},
		{"", "", ""},
	} {
		host, jwt := snowflake.Account(tc.in)
		if host != tc.host || jwt != tc.jwt {
			t.Errorf("%q: got %q %q, want %q %q", tc.in, host, jwt, tc.host, tc.jwt)
		}
	}
}

func newKey(t *testing.T) *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKeyPair(t *testing.T) {
	f := snowflaketest.New(t)
	k := newKey(t)
	f.Key = &k.PublicKey
	kp := &snowflake.KeyPair{Account: snowflaketest.Account, User: "cm_tester", Key: k}
	c := snowflake.NewClient(f.URL, kp)
	c.HTTP, c.Sleep = f.Client(), noSleep
	tab, err := c.Execute(context.Background(), "SELECT CURRENT_USER() AS u, CURRENT_ROLE() AS r, CURRENT_WAREHOUSE() AS w")
	if err != nil {
		t.Fatal(err)
	}
	if tab.Rows[0][0].Text != snowflaketest.User {
		t.Fatalf("%+v", tab)
	}
	// The same token is used until ten minutes before it ends.
	a, _, _ := kp.Token(context.Background())
	b, _, _ := kp.Token(context.Background())
	if a != b {
		t.Fatal("token not reused")
	}
	kp.Now = func() time.Time { return time.Now().Add(55 * time.Minute) }
	if c2, _, _ := kp.Token(context.Background()); c2 == a {
		t.Fatal("token not renewed")
	}
	// Another key is refused.
	other := &snowflake.KeyPair{Account: snowflaketest.Account, User: snowflaketest.User, Key: newKey(t)}
	c.Tokens = other
	_, err = c.Execute(context.Background(), "SELECT 1")
	if !snowflake.Unauthenticated(err) {
		t.Fatalf("got %v", err)
	}
}

func TestLoadKey(t *testing.T) {
	k := newKey(t)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	dir := t.TempDir()
	plain := filepath.Join(dir, "rsa_key.p8")
	_ = os.WriteFile(plain, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
	got, err := snowflake.LoadKey(plain, "")
	if err != nil || !got.Equal(k) {
		t.Fatalf("plain: %v", err)
	}
	// The PEM text itself, as from an environment variable.
	pkcs1 := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	if got, err := snowflake.LoadKey(pkcs1, ""); err != nil || !got.Equal(k) {
		t.Fatalf("pkcs1: %v", err)
	}
	enc, err := snowflake.EncryptPKCS8(der, "s3cret", 2048)
	if err != nil {
		t.Fatal(err)
	}
	encPath := filepath.Join(dir, "rsa_key_enc.p8")
	_ = os.WriteFile(encPath, pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: enc}), 0o600)
	if got, err := snowflake.LoadKey(encPath, "s3cret"); err != nil || !got.Equal(k) {
		t.Fatalf("encrypted: %v", err)
	}
	for pass, want := range map[string]string{"": "passphrase", "wrong": "passphrase"} {
		_, err := snowflake.LoadKey(encPath, pass)
		var ke *snowflake.KeyError
		if !errors.As(err, &ke) || !strings.Contains(err.Error(), want) {
			t.Errorf("pass %q: %v", pass, err)
		}
	}
	if _, err := snowflake.LoadKey(filepath.Join(dir, "missing.p8"), ""); err == nil {
		t.Fatal("missing file read")
	}
}

func TestExecute(t *testing.T) {
	f := snowflaketest.New(t)
	c := client(f)
	ctx := context.Background()

	// Dates come back as days since 1970.
	tab, err := c.Execute(ctx, "SELECT MIN(d) AS first, MAX(d) AS last\nFROM x")
	if err != nil {
		t.Fatal(err)
	}
	if tab.Rows[0][0].Text != "2024-07-01" || tab.Rows[0][1].Text != "2026-12-31" {
		t.Fatalf("%+v", tab.Rows)
	}
	// Numbers are read by type.
	tab, err = c.Execute(ctx, "SELECT 1 AS v")
	if err != nil || tab.Rows[0][0].Num == nil {
		t.Fatalf("%+v %v", tab, err)
	}

	// Still running: polled until done.
	f.Slow = true
	if tab, err = c.Execute(ctx, "SELECT 2 AS v"); err != nil || tab.Rows[0][0].Num == nil {
		t.Fatalf("slow: %+v %v", tab, err)
	}
	f.Slow = false

	// More than one partition.
	f.Partitioned = true
	tab, err = c.Execute(ctx, "SELECT name, v FROM t")
	if err != nil || len(tab.Rows) != 3 || tab.Rows[2][0].Text != "Clothing" {
		t.Fatalf("partitions: %+v %v", tab, err)
	}
	f.Partitioned = false

	// A failed statement.
	f.FailSQL = "nope"
	_, err = c.Execute(ctx, "SELECT nope")
	var se *snowflake.SQLError
	if !errors.As(err, &se) || se.Code != "000904" || !strings.Contains(err.Error(), "invalid identifier") {
		t.Fatalf("got %v", err)
	}
	f.FailSQL = ""

	// Throttled: waits and tries again, with retry=true.
	f.Throttle.Store(2)
	if _, err = c.Execute(ctx, "SELECT 3 AS v"); err != nil {
		t.Fatal(err)
	}
	h := f.Headers[len(f.Headers)-1]
	if h.Get("User-Agent") == "" || h.Get("X-Snowflake-Authorization-Token-Type") != snowflake.TypePAT {
		t.Fatalf("headers %v", h)
	}

	// No privilege on a semantic view.
	f.DenyView = true
	_, err = c.Execute(ctx, "SELECT SYSTEM$READ_YAML_FROM_SEMANTIC_VIEW('"+snowflaketest.View+"') AS y")
	if !snowflake.Denied(err) {
		t.Fatalf("got %v", err)
	}
}

func TestAsk(t *testing.T) {
	f := snowflaketest.New(t)
	c := client(f)
	f.Answer = func(q string) snowflaketest.Reply {
		if strings.Contains(q, "vague") {
			return snowflaketest.Reply{Text: "Your question is unclear.", Suggestions: []string{"What was revenue in 2025?"}}
		}
		return snowflaketest.Reply{Text: "This is our interpretation of your question:\n\n" + q, SQL: "SELECT 1", Verified: "revenue_2025"}
	}
	r, err := c.Ask(context.Background(), snowflake.ParseTarget(snowflaketest.View), "What was revenue in 2025?")
	if err != nil {
		t.Fatal(err)
	}
	if r.SQL != "SELECT 1" || r.VerifiedQuery != "revenue_2025" || !strings.HasPrefix(r.Text, "This is our interpretation") || r.RequestID == "" {
		t.Fatalf("%+v", r)
	}
	r, err = c.Ask(context.Background(), snowflake.ParseTarget(snowflaketest.Stage), "something vague")
	if err != nil || r.SQL != "" || len(r.Suggestions) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if f.Targets[1] != snowflaketest.Stage {
		t.Fatalf("targets %v", f.Targets)
	}
	f.NoCortexRole = true
	_, err = c.Ask(context.Background(), snowflake.ParseTarget(snowflaketest.View), "q")
	if !snowflake.Denied(err) {
		t.Fatalf("got %v", err)
	}
}

func TestSemanticView(t *testing.T) {
	m, err := snowflake.ParseModel(snowflaketest.ViewYAML)
	if err != nil {
		t.Fatal(err)
	}
	info, err := snowflake.SemanticView(snowflaketest.View, m, 7)
	if err != nil {
		t.Fatal(err)
	}
	var ms, ds []string
	for _, x := range info.Catalog.Measures {
		ms = append(ms, x.Name)
	}
	for _, x := range info.Catalog.Dimensions {
		ds = append(ds, x.Column)
	}
	// customer_count lives on customers, which can't be split by the order
	// date; the private metric and the keys are left out.
	if strings.Join(ms, ",") != "revenue,order_count,average_order" || strings.Join(ds, ",") != "category,country" {
		t.Fatalf("measures %v dimensions %v", ms, ds)
	}
	if strings.Join(info.Skipped, ",") != "customer_count" {
		t.Fatalf("skipped %v", info.Skipped)
	}
	cal := info.Catalog.Calendar
	if cal == nil || cal.DateColumn != "order_date" || cal.FiscalStart != 7 {
		t.Fatalf("calendar %+v", cal)
	}
	if r := info.View.Refs["country"]; r.Table != "customers" || r.String() != "customers.country" {
		t.Fatalf("ref %+v", r)
	}
	if r := info.View.Refs["average_order"]; r.Table != "" {
		t.Fatalf("derived ref %+v", r)
	}

	// The same YAML as a model file: derived metrics are left out, as they
	// name other metrics.
	plain, err := snowflake.SemanticModel("@DB.S.STAGE/orders.yaml", m, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.Catalog.Measures) != 2 || plain.Catalog.Name != "orders" || plain.View.Plain == nil ||
		strings.Join(plain.Skipped, ",") != "average_order,customer_count" {
		t.Fatalf("%+v %v", plain.Catalog, plain.Skipped)
	}

	ex := m.Examples()
	if len(ex) != 2 {
		t.Fatalf("examples %+v", ex)
	}
	want := "WITH __orders AS (\n  SELECT o_orderkey AS order_id,"
	if !strings.HasPrefix(ex[0].Text, want) || !strings.Contains(ex[0].Text, "FROM SALES.RAW.CUSTOMERS AS customers\n)\nSELECT COUNT(o.order_id)") {
		t.Fatalf("example SQL:\n%s", ex[0].Text)
	}
	if !strings.Contains(ex[1].Text, "o_totalprice AS order_total") || strings.Contains(ex[1].Text, "__customers") {
		t.Fatalf("example SQL:\n%s", ex[1].Text)
	}
}

// An older semantic model file: measures with default_aggregation, and
// join columns on the relationship.
const legacyYAML = `name: sales
tables:
  - name: sales_data
    base_table: {database: DB, schema: S, table: SALES}
    time_dimensions:
      - name: sale_date
        expr: sold_on
        data_type: date
    dimensions:
      - name: store
        expr: store_name
        data_type: varchar
    measures:
      - name: amount
        expr: amount_usd
        data_type: number
        default_aggregation: sum
      - name: buyers
        expr: buyer_id
        data_type: number
        default_aggregation: count_distinct
`

func TestLegacyModel(t *testing.T) {
	m, err := snowflake.ParseModel(legacyYAML)
	if err != nil {
		t.Fatal(err)
	}
	info, err := snowflake.SemanticModel("@DB.S.STAGE/sales.yaml", m, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Catalog.Measures) != 2 || info.Catalog.Calendar == nil || len(info.Catalog.Dimensions) != 1 {
		t.Fatalf("%+v", info.Catalog)
	}
	if e := info.View.Plain.Exprs["buyers"]; e != "COUNT(DISTINCT sales_data.buyers)" {
		t.Fatal(e)
	}
	// A semantic view has no measures, so they aren't read from one.
	if _, err := snowflake.SemanticView("DB.S.V", m, 0); err == nil {
		t.Fatal("measures read from a semantic view")
	}
}
