// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// histCatalog is one table of orders, 2024 and 2025, by region and channel.
func histCatalog() *model.Catalog {
	return &model.Catalog{Name: "shop.orders",
		Measures: []model.Measure{{Name: "revenue", Table: "shop.orders", Expression: "SUM(amount)", Unit: model.UnitCurrency, Spoken: "revenue"},
			{Name: "orders", Table: "shop.orders", Expression: "COUNT(*)", Unit: model.UnitCount, Spoken: "orders"}},
		Dimensions: []model.Dimension{{Table: "shop.orders", Column: "region", Noun: "region", Plural: "regions"},
			{Table: "shop.orders", Column: "channel", Noun: "channel", Plural: "channels"}},
		Calendar: &model.Calendar{Table: "shop.orders", DateColumn: "order_date", Year: "order_date.year", Quarter: "order_date.quarter",
			Month: "order_date.month", QuarterFormat: "%d", MonthFormat: "2006-01",
			First: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), Last: time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)}}
}

// histMeasures is how history matches the catalog's measures.
func histMeasures() []history.Measure {
	return []history.Measure{
		{Name: "revenue", Table: "shop.orders", Defs: []history.Def{{Agg: "SUM(amount)"}}, Dims: []string{"region", "channel"}, DateColumn: "order_date"},
		{Name: "orders", Table: "shop.orders", Defs: []history.Def{{Agg: "COUNT(*)"}}, Dims: []string{"region", "channel"}, DateColumn: "order_date"},
	}
}

// histDB is the catalog discovery reads, with a history.
func histDB(h ...discover.Def) *discover.Catalog {
	return &discover.Catalog{Tables: []discover.Table{{Name: "shop.orders", Rows: 1000, Columns: []discover.Column{
		{Name: "id", Kind: discover.KindNumber}, {Name: "order_date", Kind: discover.KindDate}, {Name: "region", Kind: discover.KindText},
		{Name: "channel", Kind: discover.KindText}, {Name: "customer_email", Kind: discover.KindText}, {Name: "amount", Kind: discover.KindNumber}}}},
		Defs: h}
}

func q(sql string, runs int64) discover.Def {
	return discover.Def{Kind: "history", SQL: sql, Runs: runs}
}

type histSource struct{ cat *model.Catalog }

func (s histSource) Kind() string                                     { return "test-measures" }
func (s histSource) Grade() model.Grade                               { return model.GradeA }
func (s histSource) Discover(context.Context) (*model.Catalog, error) { return s.cat, nil }
func (s histSource) Tests(_ context.Context, cat *model.Catalog, opt model.GenOptions) ([]model.Test, error) {
	return gen.ModelQuestions(cat, "postgres:shop.orders", opt, opt.Taken), nil
}

// histEngine answers every question with 1, and has the values of each
// dimension. checkingEngine checks values in one query too, and counts
// those queries.
type histEngine struct {
	checked *int
}

var histValues = map[string][]string{
	"shop.orders[region]":  {"North", "South", "East", "West"},
	"shop.orders[channel]": {"Online", "Retail", "Partner", "Phone"},
}

func (histEngine) Dialect() string                       { return "test" }
func (histEngine) Compile(q model.Query) (string, error) { return q.Key(), nil }
func (histEngine) Execute(context.Context, string) (*model.ResultTable, error) {
	v := 1.0
	return &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{{Num: &v}}}}, nil
}
func (histEngine) SampleValues(_ context.Context, d model.Dimension, n int) ([]string, error) {
	v := histValues[d.Ref()]
	return v[:min(n, len(v))], nil
}

type checkingEngine struct{ histEngine }

func (e checkingEngine) HasValues(_ context.Context, d model.Dimension, values []string) ([]string, error) {
	*e.checked++
	var out []string
	for _, v := range values {
		for _, x := range histValues[d.Ref()] {
			if v == x {
				out = append(out, v)
			}
		}
	}
	return out, nil
}

func genHistory(t *testing.T, eng model.QueryEngine, max, histMax int, defs ...discover.Def) *gen.Output {
	t.Helper()
	out, err := gen.Generate(context.Background(), gen.Input{Sources: []model.TruthSource{histSource{histCatalog()}}, Engine: eng,
		ComputedBy: "test", Options: model.GenOptions{Max: max, Phrasings: 1, Seed: 7, Now: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)},
		Tolerance: score.DefaultTolerance, Now: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC),
		History: &gen.HistoryInput{Source: history.Catalog(histDB(defs...)), Measures: histMeasures(), Max: histMax}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func fromHistory(ts []model.Test) []model.Test {
	var out []model.Test
	for _, t := range ts {
		if t.FromHistory() {
			out = append(out, t)
		}
	}
	return out
}

func TestHistoryQuestionsComeFirstAndAreMarked(t *testing.T) {
	n := 0
	out := genHistory(t, checkingEngine{histEngine{checked: &n}}, 40, 40,
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'North' AND order_date >= '2025-01-01' AND order_date < '2026-01-01'", 300),
		q("SELECT channel, COUNT(*) FROM shop.orders GROUP BY channel", 120),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'South'", 80),
		q("SELECT SUM(amount) FROM shop.orders WHERE channel = 'Online'", 10),
	)
	hs := fromHistory(out.Tests)
	if len(hs) != 4 || out.FromHistory != 4 {
		t.Fatalf("%d tests from history (%d counted), want 4: %+v", len(hs), out.FromHistory, hs)
	}
	if n != 2 {
		t.Errorf("checked values with %d queries, want one per dimension: 2", n)
	}
	found := map[string]int64{}
	for _, x := range hs {
		if x.Origin != model.OriginHistory || x.Notes != model.HistoryNote(x.HistoryQueries) {
			t.Errorf("%s isn't marked: origin %q, notes %q", x.Question, x.Origin, x.Notes)
		}
		found[x.Question] = x.HistoryQueries
	}
	for q, runs := range map[string]int64{
		"What was revenue in North in 2025?":               300,
		"What were the top 3 channels by orders in 2025?":  120,
		"What was revenue in South in 2025?":               80,
		"What was revenue for the Online channel in 2025?": 10,
	} {
		if found[q] != runs {
			t.Errorf("%q: based on %d queries, want %d (have %v)", q, found[q], runs, found)
		}
	}
	if out.History.Queries != 510 || out.History.Statements != 4 {
		t.Errorf("history info %+v", out.History)
	}
}

func TestHistoryIsCappedAndMixed(t *testing.T) {
	var defs []discover.Def
	for i, r := range []string{"North", "South", "East", "West"} {
		defs = append(defs, q("SELECT SUM(amount) FROM shop.orders WHERE region = '"+r+"'", int64(100-i)),
			q("SELECT COUNT(*) FROM shop.orders WHERE region = '"+r+"'", int64(50-i)))
	}
	out := genHistory(t, histEngine{}, 20, 3, defs...)
	hs := fromHistory(out.Tests)
	if len(hs) != 3 || out.History.Capped != 5 {
		t.Fatalf("%d from history, %d capped; want 3 and 5", len(hs), out.History.Capped)
	}
	var got []string
	for _, x := range out.History.Picks {
		got = append(got, x.Measure+" "+x.Value)
	}
	if want := []string{"revenue North", "revenue South", "revenue East"}; !reflect.DeepEqual(got, want) {
		t.Errorf("picked %v, want the most run first: %v", got, want)
	}
	// The plan keeps its size: history takes its place, the usual
	// questions fill the rest, and still cover other kinds.
	if len(out.Tests) != 20 {
		t.Errorf("%d tests, want 20", len(out.Tests))
	}
	kinds := map[string]bool{}
	for _, x := range out.Tests {
		if !x.FromHistory() {
			kinds[x.Kind] = true
		}
	}
	for _, k := range []string{gen.KindSingle, gen.KindTop, gen.KindChange} {
		if !kinds[k] {
			t.Errorf("no usual %s question beside history: %v", k, kinds)
		}
	}
	// The cap is never more than --max.
	small := genHistory(t, histEngine{}, 2, 40, defs...)
	if len(fromHistory(small.Tests)) != 2 {
		t.Errorf("%d from history with --max 2", len(fromHistory(small.Tests)))
	}
}

func TestHistoryIsDeterministic(t *testing.T) {
	defs := []discover.Def{
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'West'", 50),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'East'", 50),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'North'", 50),
	}
	a := genHistory(t, histEngine{}, 30, 2, defs...)
	rev := append([]discover.Def(nil), defs...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	b := genHistory(t, histEngine{}, 30, 2, rev...)
	if !reflect.DeepEqual(a.Tests, b.Tests) {
		t.Error("the same history in another order wrote different tests")
	}
	var got []string
	for _, x := range a.History.Picks {
		got = append(got, x.Value)
	}
	if want := []string{"East", "North"}; !reflect.DeepEqual(got, want) {
		t.Errorf("a tie went %v, want %v", got, want)
	}
}

func TestHistoryDuplicateOfAUsualQuestionIsOneTest(t *testing.T) {
	// The usual questions ask about every region in every year; history
	// asks one of them. There's one test for it, marked as from history.
	out := genHistory(t, histEngine{}, 200, 40,
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'North' AND YEAR(order_date) = 2024", 30))
	key := model.Query{Measure: "revenue", Filters: map[string]string{"shop.orders[region]": "North", "shop.orders[order_date.year]": "2024"}}.Key()
	n := 0
	for _, x := range out.Tests {
		if x.Query != nil && x.Query.Key() == key {
			n++
			if !x.FromHistory() || x.HistoryQueries != 30 {
				t.Errorf("the one test isn't marked: %+v", x)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d tests ask it, want 1", n)
	}
}

func TestReconcileKeepsTheHistoryMark(t *testing.T) {
	key := &model.Query{Measure: "revenue", Filters: map[string]string{"t[region]": "North"}}
	usual := model.Test{Source: "file:q.yaml", Kind: gen.KindFile, Question: "Revenue in the North?", Query: key, Expected: model.NumAnswer(5)}
	hist := model.Test{Source: "postgres:t", Kind: gen.KindFiltered, Question: "What was revenue in the North in 2025?", Query: key,
		Expected: model.NumAnswer(5), Origin: model.OriginHistory, HistoryQueries: 12, Notes: model.HistoryNote(12)}
	kept, dropped := gen.Reconcile([]model.Test{usual, hist}, score.DefaultTolerance)
	if dropped != 1 || len(kept) != 1 {
		t.Fatalf("kept %d, dropped %d", len(kept), dropped)
	}
	if !kept[0].FromHistory() || kept[0].HistoryQueries != 12 || kept[0].Notes != "based on 12 queries from history" {
		t.Errorf("the test kept lost the mark: %+v", kept[0])
	}
}

func TestMergeUpdatesTheHistoryMark(t *testing.T) {
	qq := &model.Query{Measure: "A"}
	old := []model.Test{{ID: "t-0001", Source: "s", Question: "A?", Query: qq, SourceHash: "1"}}
	fresh := []model.Test{{Source: "s", Question: "A?", Query: qq, SourceHash: "1", Origin: model.OriginHistory, HistoryQueries: 7, Notes: model.HistoryNote(7)}}
	out, changes := gen.Merge(old, fresh)
	if len(changes) != 0 || out[0].ID != "t-0001" || !out[0].FromHistory() || out[0].Notes != "based on 7 queries from history" {
		t.Fatalf("%+v %+v", out, changes)
	}
	// Without history the next time, the mark and its note go; a person's
	// own note stays.
	out, _ = gen.Merge(out, []model.Test{{Source: "s", Question: "A?", Query: qq, SourceHash: "1"}})
	if out[0].FromHistory() || out[0].Notes != "" || out[0].HistoryQueries != 0 {
		t.Errorf("the mark stayed: %+v", out[0])
	}
	old[0].Notes = "checked by finance"
	out, _ = gen.Merge(old, fresh)
	if out[0].Notes != "checked by finance" || !out[0].FromHistory() {
		t.Errorf("a hand note was replaced: %+v", out[0])
	}
}

func TestHistoryRefusals(t *testing.T) {
	out := genHistory(t, histEngine{}, 40, 40,
		q("SELECT SUM(amount) FROM shop.orders WHERE customer_email = 'ana@example.com'", 900),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'Atlantis'", 800),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = '4111 1111 1111 1111'", 700),
		q("SELECT SUM(amount) AS v FROM shop.orders WHERE region = 'North'", 600),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = $1", 500),
		q("WITH x AS (SELECT 1) SELECT SUM(amount) FROM shop.orders", 400),
		q("SELECT SUM(amount) FROM shop.orders WHERE order_date >= '2026-01-01' AND order_date < '2027-01-01'", 300),
		q("SELECT region, channel, SUM(amount) FROM shop.orders GROUP BY region, channel", 200),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'North' AND channel = 'Online'", 100),
	)
	if n := len(fromHistory(out.Tests)); n != 0 {
		t.Fatalf("%d tests from a history with nothing usable: %+v", n, fromHistory(out.Tests))
	}
	want := map[string]int{
		history.ReasonPrivate: 1, gen.ReasonNotInData: 1, history.ReasonPersonal: 1, history.ReasonOwn: 1, history.ReasonParam: 1,
		history.ReasonUnreadable: 1, gen.ReasonNoData: 1, history.ReasonGrouping: 1, history.ReasonTwoFilters: 1,
	}
	if !reflect.DeepEqual(out.History.Dropped, want) {
		t.Errorf("left out %v, want %v", out.History.Dropped, want)
	}
	if out.Count() < 30 {
		t.Errorf("only %d usual tests beside an empty history", out.Count())
	}
}

func TestHistoryValuesFallBackToSampling(t *testing.T) {
	// An engine with no HasValues: values are checked against a long list.
	out := genHistory(t, histEngine{}, 40, 40,
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'East'", 5),
		q("SELECT SUM(amount) FROM shop.orders WHERE region = 'Nowhere'", 9))
	hs := fromHistory(out.Tests)
	if len(hs) != 1 || !strings.Contains(hs[0].Question, "East") {
		t.Errorf("from history: %+v", hs)
	}
}

type badSource struct{}

func (badSource) Read(context.Context) (*history.Read, error) { return nil, errors.New("no access") }

func TestHistoryReadError(t *testing.T) {
	_, err := gen.Generate(context.Background(), gen.Input{Sources: []model.TruthSource{histSource{histCatalog()}}, Engine: histEngine{},
		Options: model.GenOptions{Max: 10, Phrasings: 1}, Tolerance: score.DefaultTolerance,
		History: &gen.HistoryInput{Source: badSource{}, Measures: histMeasures()}}, nil)
	if err == nil || !strings.Contains(err.Error(), "query history") {
		t.Errorf("err = %v", err)
	}
}

func TestTestsFileMarksHistory(t *testing.T) {
	const marker = "SELECT SUM(amount) FROM shop.orders WHERE region = 'North' AND channel_note_7f3a IS NULL OR 1 = 1"
	out := genHistory(t, histEngine{}, 20, 5,
		q("SELECT SUM(amount) AS secret_alias_9c2 FROM shop.orders WHERE region = 'North'", 42), q(marker, 3))
	path := filepath.Join(t.TempDir(), "tests.yaml")
	if err := gen.WriteTests(path, out.Tests); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"origin: history", "history_queries: 42", "notes: based on 42 queries from history"} {
		if !strings.Contains(s, want) {
			t.Errorf("the tests file has no %q", want)
		}
	}
	for _, never := range []string{"secret_alias_9c2", "channel_note_7f3a", "1 = 1"} {
		if strings.Contains(s, never) {
			t.Errorf("the tests file holds history's SQL: %q", never)
		}
	}
	back, err := gen.ReadTests(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(fromHistory(back)) != len(fromHistory(out.Tests)) {
		t.Error("the mark didn't survive the tests file")
	}
}
