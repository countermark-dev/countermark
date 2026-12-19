// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/countermark-dev/countermark/internal/bigquery"
	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
)

// Google BigQuery, as a source of right answers.
//
//	engine:
//	  bigquery:
//	    project: my-project
//	    dataset: sales                 # for table names with no dataset, and table mode
//	    measures:
//	      - { name: revenue, expr: SUM(amount), table: sales.orders, date_column: order_date }
//
// Every query is one SELECT, checked before it's sent. Then BigQuery's dry
// run must say it's a SELECT, and only then does it run, with a cap on the
// bytes it may bill.
const kindBigQuery = "bigquery"

// defaultMaxBytes caps one query at 1 GB billed unless the config says
// otherwise. The BigQuery sandbox and free tier give 1 TB of queries a month.
const defaultMaxBytes = 1_000_000_000

// BigQueryEnv lets tests and an emulator use their own endpoint and token.
var BigQueryEnv = struct {
	Endpoint string
	Tokens   bigquery.Tokens
}{}

func init() { engineOpeners[kindBigQuery] = openBigQuery }

func openBigQuery(ctx context.Context, cfg *config.Config) (*Conn, error) {
	project := strings.TrimSpace(cfg.Agent.String("project"))
	if project == "" {
		return nil, &config.Error{What: "engine.bigquery has no project", Fix: "add project: <id>, the Google Cloud project that runs the queries"}
	}
	maxBytes := int64(defaultMaxBytes)
	if v := strings.TrimSpace(cfg.Agent.String("maximum_bytes_billed")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return nil, &config.Error{What: "engine.bigquery.maximum_bytes_billed is " + v, Fix: "use a whole number of bytes, like 1000000000 for 1 GB"}
		}
		maxBytes = n
	}
	switch cfg.Auth.Method {
	case "", "user", "google":
	default:
		return nil, &config.Error{What: fmt.Sprintf("engine.bigquery.auth.method %q doesn't work with BigQuery", cfg.Auth.Method),
			Fix: "use google, which signs in with Application Default Credentials: gcloud auth application-default login, or GOOGLE_APPLICATION_CREDENTIALS"}
	}
	var tokens bigquery.Tokens = bigquery.ADC{}
	if BigQueryEnv.Tokens != nil {
		tokens = BigQueryEnv.Tokens
	}
	c := &bigquery.Client{
		Endpoint: BigQueryEnv.Endpoint,
		Project:  project,
		Location: strings.TrimSpace(cfg.Agent.String("location")),
		Dataset:  strings.TrimSpace(cfg.Agent.String("dataset")),
		MaxBytes: maxBytes,
		Tokens:   tokens,
	}
	e := &sqlm.Engine{D: sqlm.BigQuery, Run: c.Query}
	// A measure's table may leave out the project: BigQuery reads
	// dataset.table in the project that runs the query.
	e.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) { return bigQueryTables(ctx, e, c) }
	where := "project " + project
	if c.Dataset != "" {
		where += ", dataset " + c.Dataset
	}
	return openSQLSource(cfg, &sqlSource{
		name:   kindBigQuery,
		label:  "BigQuery",
		where:  where + ", with Google Application Default Credentials",
		engine: e,
		read:   bigQueryReader(c),
		signIn: func(ctx context.Context) Check {
			ch := Check{Name: "Signed in to Google"}
			if _, err := tokens.Token(ctx); err != nil {
				ch.Code, ch.Detail = "auth", ErrText(err)
				ch.Why, ch.Fix = bigQueryNoSignIn.Why, bigQueryNoSignIn.Fix
				return ch
			}
			ch.OK, ch.Detail = true, "Application Default Credentials"
			return ch
		},
		explain: explainBigQuery,
		ping:    "SELECT 1 AS v",
	})
}

// bigQueryReader reads the dataset for discovery. Without a dataset there
// is nothing to read.
func bigQueryReader(c *bigquery.Client) dbread.Reader {
	return func(ctx context.Context, run dbread.Exec) (*discover.Catalog, error) {
		if c.Dataset == "" {
			return nil, &config.Error{What: "engine.bigquery has no dataset, so discovery has nothing to read",
				Fix: "add dataset: <name>, the dataset that holds your tables"}
		}
		ds := c.Dataset
		if !strings.Contains(ds, ".") {
			ds = c.Project + "." + ds
		}
		return dbread.BigQuery(ds, c.Location)(ctx, run)
	}
}

var bqNumeric = map[string]bool{"int64": true, "integer": true, "float64": true, "float": true, "numeric": true, "bignumeric": true}

// bigQueryTables lists the tables and views in the dataset, for table mode.
func bigQueryTables(ctx context.Context, e *sqlm.Engine, c *bigquery.Client) ([]model.Table, map[string]bool, error) {
	if c.Dataset == "" {
		return nil, nil, &config.Error{What: "engine.bigquery has no dataset, so table mode has no tables to ask about",
			Fix: "add dataset: <name>, or list measures under engine.bigquery.measures"}
	}
	ds := c.Dataset
	if !strings.Contains(ds, ".") {
		ds = c.Project + "." + ds
	}
	t, err := e.Execute(ctx, "SELECT table_schema, table_name, column_name, data_type FROM `"+strings.ReplaceAll(ds, "`", "")+
		"`.INFORMATION_SCHEMA.COLUMNS ORDER BY table_name, ordinal_position")
	if err != nil {
		return nil, nil, err
	}
	// Name tables dataset.table, so they read the same as in measures.
	for _, r := range t.Rows {
		if len(r) >= 4 {
			r[3].Text = strings.ToLower(r[3].Text)
		}
	}
	tables, numeric := tablesFromRows(t, "", bqNumeric)
	return tables, numeric, nil
}

var bigQueryNoSignIn = Check{Name: "Signed in to Google", Code: "auth",
	Why: "Countermark signs in to BigQuery with Google's Application Default Credentials, and found none that work.",
	Fix: "Run gcloud auth application-default login, or set GOOGLE_APPLICATION_CREDENTIALS to a service account key file."}

var bigQueryErrors = map[string]Check{
	"accessDenied": {Name: "Measure …", Code: "permission",
		Why: "The account can't run queries in the project, or can't read the table.",
		Fix: "Give it BigQuery Job User on the project and BigQuery Data Viewer on the dataset."},
	"notFound": {Name: "Measure …", Code: "config",
		Why: "The project, dataset or table doesn't exist, or the account can't see it.",
		Fix: "Check engine.bigquery.project and the table name, written dataset.table or project.dataset.table."},
	"invalidQuery": {Name: "Measure …", Code: "config",
		Why: "BigQuery couldn't read the query. A column may not exist.",
		Fix: "Check date_column, dimensions and expr against the table's columns."},
	"bytesBilledLimitExceeded": {Name: "Measure …", Code: "config",
		Why: "The query would bill more bytes than engine.bigquery.maximum_bytes_billed allows, so BigQuery didn't run it.",
		Fix: "Raise maximum_bytes_billed, or point the measure at a smaller table or view."},
	"billingNotEnabled": {Name: "Connected to BigQuery", Code: "config",
		Why: "The project has no billing, and the query needs it.",
		Fix: "Use the BigQuery sandbox's limits, or turn on billing for the project."},
}

// explainBigQuery fills in a failed check from BigQuery's error reason.
func explainBigQuery(c *Check, err error) {
	from := func(e Check) { c.Code, c.Why, c.Fix = e.Code, e.Why, e.Fix }
	var ae *bigquery.APIError
	if errors.As(err, &ae) {
		if e, ok := bigQueryErrors[ae.Reason]; ok {
			from(e)
			return
		}
		switch ae.Status {
		case 401:
			from(bigQueryNoSignIn)
		case 403:
			from(bigQueryErrors["accessDenied"])
		case 404:
			from(bigQueryErrors["notFound"])
		}
		return
	}
	if bigquery.IsSignIn(err) {
		from(bigQueryNoSignIn)
	}
}
