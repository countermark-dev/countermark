// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// The integration tests for the databases Countermark reads directly share
// one data set and one check: every question gen writes is answered again
// here, in Go, from the same rows, and the two answers must match.

type orderRow struct {
	ID      int
	Date    time.Time
	Region  string
	Channel string
	Amount  float64
}

var (
	testRegions  = []string{"EMEA", "Americas", "APAC", "Nordics"}
	testChannels = []string{"Web", "Store", "Partner"}
)

// testOrders is 1,200 orders from 2024-01-01 to about 2026-12-14.
func testOrders() []orderRow {
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var out []orderRow
	for i := 0; i < 1200; i++ {
		out = append(out, orderRow{
			ID:      i + 1,
			Date:    start.AddDate(0, 0, (i*7)%1079),
			Region:  testRegions[(i*5)%len(testRegions)],
			Channel: testChannels[(i*7+i/11)%len(testChannels)],
			Amount:  float64(10+(i*37)%500) + 0.25*float64(i%4),
		})
	}
	return out
}

// testNow is the clock for "last quarter" and "last month".
var testNow = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

// testMeasures is the measures block every integration config uses, with
// the table name and the count expression of the source's dialect.
func testMeasures(table, count string) string {
	return `
    measures:
      - name: revenue
        expr: SUM(amount)
        table: ` + table + `
        date_column: order_date
        fiscal_start_month: 7
        dimensions: [region, channel]
      - name: orders
        expr: ` + count + `
        table: ` + table + `
        date_column: order_date
        fiscal_start_month: 7
        dimensions: [region, channel]
`
}

// checkSQLSource opens the config, checks doctor, writes questions with gen
// and checks every right answer against the rows.
func checkSQLSource(t *testing.T, yml string) {
	t.Helper()
	ctx := context.Background()
	c, err := openData(ctx, parseConfig(t, yml), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if c.Close != nil {
			_ = c.Close()
		}
	}()
	for _, ch := range c.Doctor(ctx) {
		if !ch.OK || ch.Warn {
			t.Fatalf("doctor %s: %s %s %s", ch.Name, ch.Detail, ch.Why, ch.Fix)
		}
		t.Logf("doctor %s: %s", ch.Name, ch.Detail)
	}
	out, err := gen.Generate(ctx, gen.Input{Sources: c.Sources, Engine: c.Engine, ComputedBy: c.ComputedBy,
		Options: model.GenOptions{Max: 60, Phrasings: 1, Seed: 7, Now: testNow}, Tolerance: score.DefaultTolerance, Now: testNow}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failed) > 0 {
		t.Fatalf("%d answers failed, first: %v", len(out.Failed), out.Failed[0].Err)
	}
	if len(out.Tests) < 30 {
		t.Fatalf("only %d tests", len(out.Tests))
	}
	rows := testOrders()
	kinds := map[string]int{}
	for _, tt := range out.Tests {
		if tt.Query == nil || tt.Status == model.StatusConflict {
			continue
		}
		kinds[tt.Kind]++
		want := oracle(t, rows, *tt.Query)
		if tt.Query.Top != nil && sameTop(t, rows, *tt.Query, tt.Expected, want) {
			continue
		}
		if !sameAnswer(tt.Expected, want) {
			t.Errorf("%s\n  query %s\n  got %s, want %s", tt.Question, tt.Query.Key(), answerText(tt.Expected), answerText(want))
		}
	}
	t.Logf("%d tests checked: %v", len(out.Tests), kinds)
	for _, k := range []string{gen.KindSingle, gen.KindFiltered, gen.KindFiscal, gen.KindTop, gen.KindChange, gen.KindRelative} {
		if kinds[k] == 0 {
			t.Errorf("no %s questions", k)
		}
	}
}

// checkSQLTables opens a config with no measures and checks table mode.
func checkSQLTables(t *testing.T, yml string) {
	t.Helper()
	ctx := context.Background()
	c, err := openData(ctx, parseConfig(t, yml), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if c.Close != nil {
			_ = c.Close()
		}
	}()
	checks := c.Doctor(ctx)
	last := checks[len(checks)-1]
	if last.Name != "Tables readable" || !last.Warn || !strings.Contains(last.Detail, "table mode") {
		t.Fatalf("table mode check: %+v", last)
	}
	out, err := gen.Generate(ctx, gen.Input{Sources: c.Sources, Engine: c.Engine, ComputedBy: c.ComputedBy,
		Options: model.GenOptions{Max: 60, Phrasings: 1, Seed: 7, Now: testNow}, Tolerance: score.DefaultTolerance, Now: testNow}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failed) > 0 {
		t.Fatalf("%d answers failed, first: %v", len(out.Failed), out.Failed[0].Err)
	}
	found := false
	for _, tt := range out.Tests {
		if tt.Grade != model.GradeC {
			t.Errorf("%s is grade %s", tt.Question, tt.Grade)
		}
		if tt.Query != nil && tt.Query.Agg == model.AggCount && strings.HasSuffix(strings.ToLower(tt.Query.Table), "orders") {
			found = true
			if tt.Expected.Num == nil || *tt.Expected.Num != 1200 {
				t.Errorf("rows in orders: %s", answerText(tt.Expected))
			}
		}
	}
	if !found {
		t.Errorf("no row count for orders in %d tests", len(out.Tests))
	}
}

func answerText(a model.Answer) string {
	if a.Num != nil {
		return strconv.FormatFloat(*a.Num, 'f', -1, 64)
	}
	return strings.Join(a.List, ", ")
}

func sameAnswer(a, b model.Answer) bool {
	if a.Num != nil && b.Num != nil {
		return math.Abs(*a.Num-*b.Num) <= 1e-6*math.Max(1, math.Abs(*b.Num))
	}
	if len(a.List) != len(b.List) {
		return false
	}
	for i := range a.List {
		if a.List[i] != b.List[i] {
			return false
		}
	}
	return a.Num == nil && b.Num == nil
}

// sameTop accepts a top list whose values match the oracle's place by
// place, so values that tie may come in either order: databases sort text
// differently (SQL Server's collation ignores case, DuckDB's doesn't).
func sameTop(t *testing.T, rows []orderRow, q model.Query, got, want model.Answer) bool {
	t.Helper()
	if len(got.List) != len(want.List) {
		return false
	}
	valueOf := func(name string) float64 {
		f := map[string]string{q.Top.By: name}
		for k, v := range q.Filters {
			f[k] = v
		}
		a := oracle(t, rows, model.Query{Measure: q.Measure, Filters: f})
		return *a.Num
	}
	for i := range got.List {
		if valueOf(got.List[i]) != valueOf(want.List[i]) {
			return false
		}
	}
	return true
}

// oracle answers a query from the rows.
func oracle(t *testing.T, rows []orderRow, q model.Query) model.Answer {
	t.Helper()
	keep := func(f map[string]string) func(r orderRow) bool {
		var from, to time.Time
		var year, qtr, fy, fq int
		dims := map[string]string{}
		for k, v := range f {
			_, col, _ := model.ParseRef(k)
			n, _ := strconv.Atoi(v)
			switch col {
			case "order_date.year":
				year = n
			case "order_date.quarter":
				qtr = n
			case "order_date.fiscal_year":
				fy = n
			case "order_date.fiscal_quarter":
				fq = n
			case "order_date.month":
				m, err := time.Parse("2006-01", v)
				if err != nil {
					t.Fatal(err)
				}
				from, to = m, m.AddDate(0, 1, 0)
			default:
				dims[col] = v
			}
		}
		switch {
		case year != 0 && qtr != 0:
			from = time.Date(year, time.Month(3*(qtr-1)+1), 1, 0, 0, 0, 0, time.UTC)
			to = from.AddDate(0, 3, 0)
		case year != 0:
			from, to = time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(year+1, 1, 1, 0, 0, 0, 0, time.UTC)
		case fy != 0:
			from = time.Date(fy-1, 7, 1, 0, 0, 0, 0, time.UTC)
			to = from.AddDate(1, 0, 0)
			if fq != 0 {
				from = from.AddDate(0, 3*(fq-1), 0)
				to = from.AddDate(0, 3, 0)
			}
		}
		return func(r orderRow) bool {
			if !from.IsZero() && (r.Date.Before(from) || !r.Date.Before(to)) {
				return false
			}
			for col, v := range dims {
				if (col == "region" && r.Region != v) || (col == "channel" && r.Channel != v) {
					return false
				}
			}
			return true
		}
	}
	value := func(rs []orderRow) float64 {
		if q.Measure == "orders" {
			return float64(len(rs))
		}
		s := 0.0
		for _, r := range rs {
			s += r.Amount
		}
		return s
	}
	pick := func(f map[string]string) []orderRow {
		k := keep(f)
		var out []orderRow
		for _, r := range rows {
			if k(r) {
				out = append(out, r)
			}
		}
		return out
	}
	switch {
	case q.Top != nil:
		_, col, _ := model.ParseRef(q.Top.By)
		groups := map[string][]orderRow{}
		for _, r := range pick(q.Filters) {
			k := r.Region
			if col == "channel" {
				k = r.Channel
			}
			groups[k] = append(groups[k], r)
		}
		var names []string
		for k := range groups {
			names = append(names, k)
		}
		sort.Slice(names, func(i, j int) bool {
			a, b := value(groups[names[i]]), value(groups[names[j]])
			if a != b {
				return a > b
			}
			return strings.ToLower(names[i]) < strings.ToLower(names[j]) // ties in name order, as ORDER BY v DESC, k sorts them
		})
		if len(names) > q.Top.N {
			names = names[:q.Top.N]
		}
		return model.Answer{List: names}
	case q.Change != nil:
		with := func(v string) map[string]string {
			f := map[string]string{q.Change.On: v}
			for k, x := range q.Filters {
				f[k] = x
			}
			return f
		}
		a, b := value(pick(with(q.Change.To))), value(pick(with(q.Change.From)))
		return model.NumAnswer((a - b) / b)
	}
	return model.NumAnswer(value(pick(q.Filters)))
}

// insertRows writes the rows as multi-row INSERTs of up to 200 rows, with
// dates written by date.
func insertRows(table string, date func(time.Time) string) []string {
	var out []string
	rows := testOrders()
	for i := 0; i < len(rows); i += 200 {
		var vals []string
		for _, r := range rows[i:min(i+200, len(rows))] {
			vals = append(vals, fmt.Sprintf("(%d, %s, '%s', '%s', %.2f)", r.ID, date(r.Date), r.Region, r.Channel, r.Amount))
		}
		out = append(out, "INSERT INTO "+table+" (id, order_date, region, channel, amount) VALUES "+strings.Join(vals, ", "))
	}
	return out
}

// definitionMeasures is a discovered measure: grade B, a filter from the
// evidence, and one other definition without it.
func definitionMeasures(table string) string {
	return `
    measures:
      - name: web_revenue
        expr: SUM(amount)
        table: ` + table + `
        date_column: order_date
        dimensions: [region]
        filter: channel = 'Web'
        grade: B
        evidence: 1 view
        alternatives:
          - label: revenue from every channel
            filter: ""
`
}

// checkSQLDefinitions checks the candidate answers of a discovered measure
// against the rows: the right answer keeps the filter, the other definition
// doesn't, and an agent that gives the other one is ambiguous, not wrong.
func checkSQLDefinitions(t *testing.T, yml string) {
	t.Helper()
	ctx := context.Background()
	c, err := openData(ctx, parseConfig(t, yml), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if c.Close != nil {
			_ = c.Close()
		}
	}()
	out, err := gen.Generate(ctx, gen.Input{Sources: c.Sources, Engine: c.Engine, ComputedBy: c.ComputedBy,
		Options: model.GenOptions{Max: 30, Phrasings: 1, Seed: 7, Now: testNow}, Tolerance: score.DefaultTolerance, Now: testNow}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failed) > 0 {
		t.Fatalf("%d answers failed, first: %v", len(out.Failed), out.Failed[0].Err)
	}
	rows := testOrders()
	checked := 0
	for _, tt := range out.Tests {
		if tt.Query == nil || tt.Status == model.StatusConflict || tt.Unit == model.UnitList {
			continue
		}
		if tt.Grade != model.GradeB || tt.Evidence != "1 view" {
			t.Fatalf("%s: grade %s, evidence %q", tt.ID, tt.Grade, tt.Evidence)
		}
		web := *tt.Query
		web.Filters = map[string]string{"orders[channel]": "Web"}
		for k, v := range tt.Query.Filters {
			web.Filters[k] = v
		}
		if want := oracle(t, rows, web); !sameAnswer(tt.Expected, want) {
			t.Errorf("%s: right answer %s, want %s", tt.Question, answerText(tt.Expected), answerText(want))
			continue
		}
		var alt *model.Alternate
		for i := range tt.Alternates {
			if tt.Alternates[i].Cause == score.CauseDefinition {
				alt = &tt.Alternates[i]
			}
		}
		all := oracle(t, rows, *tt.Query)
		if alt == nil || alt.Value == nil {
			if sameAnswer(tt.Expected, all) {
				continue // both definitions give the same number here
			}
			t.Fatalf("%s: no candidate answer for the other definition", tt.Question)
		}
		if !sameAnswer(model.Answer{Num: alt.Value}, all) {
			t.Errorf("%s: candidate %v, want %s", tt.Question, *alt.Value, answerText(all))
		}
		said := model.FormatPlain(*alt.Value)
		if tt.Unit == model.UnitPercent {
			said = model.FormatPlain(*alt.Value*100) + "%"
		}
		res := score.Judge(tt, &model.Reply{Text: "The answer is " + said + "."}, score.DefaultTolerance)
		if res.Verdict != model.Ambiguous || res.CauseAgent != "revenue from every channel" {
			t.Errorf("%s: said %s, verdict %s (%s)", tt.Question, said, res.Verdict, res.Cause)
		}
		checked++
	}
	if checked < 5 {
		t.Fatalf("only %d tests had another definition to check", checked)
	}
	t.Logf("%d candidate answers checked", checked)
}
