// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// AgentQueryTimeout bounds how long the agent's own query may run.
const AgentQueryTimeout = 30 * time.Second

// sqlEngines are the engines Countermark reads directly, with the names an
// agent may give their language.
var sqlEngines = map[string][]string{
	"tsql":     {"tsql", "t-sql", "sqlserver", "sql server", "mssql", "azure sql"},
	"postgres": {"postgres", "postgresql", "pg"},
	"bigquery": {"bigquery", "googlesql"},
	"duckdb":   {"duckdb"},
	"kql":      {"kql", "kusto"},
}

// sameLanguage reports whether a query the agent wrote in dialect can run
// on an engine that speaks engine. An agent that doesn't name its dialect,
// or says only "sql", is tried.
func sameLanguage(dialect, engine string) bool {
	d, e := strings.ToLower(dialect), strings.ToLower(engine)
	names, ok := sqlEngines[e]
	switch {
	case !ok || strings.Contains(d, "dax") || strings.Contains(d, "python"):
		return false
	case d == "" || d == "sql":
		// SQL is never KQL: a KQL agent names its language.
		return e != "kql"
	}
	for _, a := range names {
		if strings.Contains(d, a) {
			return true
		}
	}
	return false
}

// CheckAgentQuery runs a failed answer's own SQL query on the data and
// records what it returns. The query goes through the read-only guard first
// and then through the engine, which checks it again; nothing else is sent.
// When the query gives the right answer, the reply misreported it and the
// cause says so; otherwise the note says whether the difference is in the
// query. It changes nothing for a pass, an answer with no query, or a query
// in another language.
func CheckAgentQuery(ctx context.Context, eng model.QueryEngine, t model.Test, res *model.Result, tol Tolerance) {
	if eng == nil || res.Verdict != model.Fail || res.AgentQuery == "" || t.Expected.Num == nil || res.Got.Num == nil {
		return
	}
	if !sameLanguage(res.AgentDialect, eng.Dialect()) {
		return
	}
	check := readonly.CheckSelect
	if strings.EqualFold(eng.Dialect(), "kql") {
		check = readonly.CheckKQL
	}
	if err := check(res.AgentQuery); err != nil {
		res.AgentQueryNote = "Countermark didn't run the agent's query: " + strings.TrimSuffix(err.Error(), ".") + "."
		return
	}
	qctx, cancel := context.WithTimeout(ctx, AgentQueryTimeout)
	defer cancel()
	table, err := eng.Execute(qctx, res.AgentQuery)
	if err != nil {
		res.AgentQueryNote = "Countermark couldn't run the agent's query on your data: " + strings.TrimSuffix(err.Error(), ".") + "."
		return
	}
	v, ok := single(table)
	if !ok {
		res.AgentQueryNote = fmt.Sprintf("The agent's query returns %s, not one number, so there's nothing to compare.", rowsAndColumns(table))
		return
	}
	res.AgentQueryValue = &v
	right, got := *t.Expected.Num, *res.Got.Num
	near := func(a, b float64) bool { return math.Abs(a-b) <= tol.Allowed(b, t.Unit) }
	switch {
	case near(v, right):
		res.Cause, res.CauseAgent, res.CauseRight, res.Diff = CauseMisreported, model.FormatPlain(got), model.FormatPlain(v), nil
		res.AgentQueryNote = "The agent's query, run on your data, gives the right answer. The mistake is in the reply."
	case near(v, got):
		res.AgentQueryNote = fmt.Sprintf("The agent's query, run on your data, gives %s too, so the difference is in the query.", model.FormatPlain(v))
	default:
		res.AgentQueryNote = fmt.Sprintf("The agent's query, run on your data, gives %s, which matches neither the reply nor the right answer.", model.FormatPlain(v))
	}
}

// single is the one number in a one-row result, from its first numeric cell.
func single(t *model.ResultTable) (float64, bool) {
	if t == nil || len(t.Rows) != 1 {
		return 0, false
	}
	var found []float64
	for _, c := range t.Rows[0] {
		if c.Num != nil {
			found = append(found, *c.Num)
		}
	}
	if len(found) != 1 {
		return 0, false
	}
	return found[0], true
}

func rowsAndColumns(t *model.ResultTable) string {
	if t == nil || len(t.Rows) == 0 {
		return "no rows"
	}
	if len(t.Rows) > 1 {
		return fmt.Sprintf("%d rows", len(t.Rows))
	}
	n := 0
	for _, c := range t.Rows[0] {
		if c.Num != nil {
			n++
		}
	}
	if n == 0 {
		return "1 row with no numbers in it"
	}
	return fmt.Sprintf("1 row with %d numbers", n)
}
