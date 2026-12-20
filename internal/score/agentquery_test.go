// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

type fakeEngine struct {
	dialect string
	rows    [][]model.Value
	err     error
	sent    []string
}

func (f *fakeEngine) Dialect() string                     { return f.dialect }
func (f *fakeEngine) Compile(model.Query) (string, error) { return "", nil }
func (f *fakeEngine) SampleValues(context.Context, model.Dimension, int) ([]string, error) {
	return nil, nil
}
func (f *fakeEngine) Execute(_ context.Context, q string) (*model.ResultTable, error) {
	f.sent = append(f.sent, q)
	if f.err != nil {
		return nil, f.err
	}
	return &model.ResultTable{Rows: f.rows}, nil
}

func cell(v float64) model.Value { return model.Value{Num: &v} }

func TestCheckAgentQuery(t *testing.T) {
	test := model.Test{ID: "t1", Expected: model.NumAnswer(100)}
	failed := func(q, dialect string) model.Result {
		return model.Result{TestID: "t1", Verdict: model.Fail, Got: model.NumAnswer(80), AgentQuery: q, AgentDialect: dialect,
			Cause: CauseMissedFilter, CauseRight: "status"}
	}
	sum := "SELECT SUM(amount) FROM orders"
	cases := []struct {
		name      string
		eng       *fakeEngine
		res       model.Result
		cause     string
		note      string
		ran       bool
		wantValue bool
	}{
		{"query right, reply wrong", &fakeEngine{dialect: "postgres", rows: [][]model.Value{{cell(100.2)}}}, failed(sum, ""), CauseMisreported, "mistake is in the reply", true, true},
		{"query wrong too", &fakeEngine{dialect: "postgres", rows: [][]model.Value{{cell(80)}}}, failed(sum, "postgresql"), CauseMissedFilter, "difference is in the query", true, true},
		{"neither", &fakeEngine{dialect: "tsql", rows: [][]model.Value{{cell(55)}}}, failed(sum, "T-SQL"), CauseMissedFilter, "matches neither", true, true},
		{"a write is never run", &fakeEngine{dialect: "duckdb"}, failed("DELETE FROM orders", ""), CauseMissedFilter, "didn't run", false, false},
		{"two statements are never run", &fakeEngine{dialect: "duckdb"}, failed(sum+"; DROP TABLE orders", ""), CauseMissedFilter, "didn't run", false, false},
		{"many rows", &fakeEngine{dialect: "bigquery", rows: [][]model.Value{{cell(1)}, {cell(2)}}}, failed(sum, ""), CauseMissedFilter, "2 rows", true, false},
		{"several numbers", &fakeEngine{dialect: "bigquery", rows: [][]model.Value{{cell(1), cell(2)}}}, failed(sum, ""), CauseMissedFilter, "2 numbers", true, false},
		{"engine error", &fakeEngine{dialect: "postgres", err: errors.New("relation \"orders\" does not exist")}, failed(sum, ""), CauseMissedFilter, "couldn't run", true, false},
		{"DAX isn't run", &fakeEngine{dialect: "tsql"}, failed("EVALUATE ROW(\"x\", [Revenue])", "dax"), CauseMissedFilter, "", false, false},
		{"another platform's SQL isn't run", &fakeEngine{dialect: "postgres"}, failed(sum, "snowflake-sql"), CauseMissedFilter, "", false, false},
		{"an engine Countermark doesn't read directly", &fakeEngine{dialect: "dax"}, failed(sum, ""), CauseMissedFilter, "", false, false},
		{"a KQL query on a KQL source", &fakeEngine{dialect: "kql", rows: [][]model.Value{{cell(100)}}}, failed("Orders | summarize sum(Amount)", "KQL"), CauseMisreported, "mistake is in the reply", true, true},
		{"a KQL control command is never run", &fakeEngine{dialect: "kql"}, failed(".drop table Orders", "kusto"), CauseMissedFilter, "didn't run", false, false},
		{"a KQL plugin that reaches out is never run", &fakeEngine{dialect: "kql"}, failed("evaluate http_request('https://example.com')", "kql"), CauseMissedFilter, "didn't run", false, false},
		{"SQL isn't run on a KQL source", &fakeEngine{dialect: "kql"}, failed(sum, "sql"), CauseMissedFilter, "", false, false},
		{"an unnamed language isn't run on a KQL source", &fakeEngine{dialect: "kql"}, failed(sum, ""), CauseMissedFilter, "", false, false},
		{"KQL isn't run on a SQL source", &fakeEngine{dialect: "postgres"}, failed("Orders | summarize sum(Amount)", "kql"), CauseMissedFilter, "", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := c.res
			CheckAgentQuery(context.Background(), c.eng, test, &res, DefaultTolerance)
			if res.Cause != c.cause {
				t.Errorf("cause %q, want %q", res.Cause, c.cause)
			}
			if !strings.Contains(res.AgentQueryNote, c.note) || (c.note == "" && res.AgentQueryNote != "") {
				t.Errorf("note %q, want it to say %q", res.AgentQueryNote, c.note)
			}
			if ran := len(c.eng.sent) > 0; ran != c.ran {
				t.Errorf("ran %v, want %v", ran, c.ran)
			}
			if (res.AgentQueryValue != nil) != c.wantValue {
				t.Errorf("value %v", res.AgentQueryValue)
			}
		})
	}

	// A pass, or a fail with no query, is left alone.
	eng := &fakeEngine{dialect: "postgres", rows: [][]model.Value{{cell(100)}}}
	pass := model.Result{Verdict: model.Pass, Got: model.NumAnswer(100), AgentQuery: sum}
	CheckAgentQuery(context.Background(), eng, test, &pass, DefaultTolerance)
	noQuery := model.Result{Verdict: model.Fail, Got: model.NumAnswer(80)}
	CheckAgentQuery(context.Background(), eng, test, &noQuery, DefaultTolerance)
	CheckAgentQuery(context.Background(), nil, test, &noQuery, DefaultTolerance)
	if len(eng.sent) != 0 || pass.AgentQueryNote != "" || noQuery.AgentQueryNote != "" {
		t.Errorf("ran %v", eng.sent)
	}

	c := Cause{Key: CauseMisreported, Agent: "80", Right: "100"}
	if why, fix := c.Explain(); !strings.Contains(why, "gives 100") || !strings.Contains(why, "says 80") || fix == "" || c.Label() != "misreported result" || !c.Named() {
		t.Errorf("misreported text: %q %q %q", why, fix, c.Label())
	}
}
