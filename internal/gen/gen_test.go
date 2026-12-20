// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

func generate(t *testing.T, existing []model.Test, opt model.GenOptions) *gen.Output {
	t.Helper()
	out, err := gen.Generate(context.Background(), gen.Input{
		Sources: demo.Sources(demo.Quick), Engine: demo.NewEngine(), ComputedBy: demo.ComputedBy, Options: opt,
		Tolerance: score.DefaultTolerance, Existing: existing, Now: demo.Clock,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGenerateIsDeterministic(t *testing.T) {
	a := generate(t, nil, demo.Options(demo.Quick))
	b := generate(t, nil, demo.Options(demo.Quick))
	if !reflect.DeepEqual(a.Tests, b.Tests) {
		t.Error("the same seed wrote different tests")
	}
	other := demo.Options(demo.Quick)
	other.Seed = 99
	c := generate(t, nil, other)
	if reflect.DeepEqual(a.Tests, c.Tests) {
		t.Error("a different seed wrote the same tests")
	}
	seen := map[string]bool{}
	for _, tt := range a.Tests {
		if seen[tt.ID] {
			t.Errorf("duplicate ID %s", tt.ID)
		}
		seen[tt.ID] = true
		if tt.Expected.Num == nil && len(tt.Expected.List) == 0 {
			t.Errorf("%s has no right answer", tt.ID)
		}
		if tt.Grade == model.GradeA && tt.QueryText == "" {
			t.Errorf("%s has no query", tt.ID)
		}
		if len(tt.Phrasings) > 3 {
			t.Errorf("%s has %d phrasings", tt.ID, len(tt.Phrasings))
		}
	}
	if a.Conflicts != 1 {
		t.Errorf("%d conflicts, want the 1 the sample has on purpose", a.Conflicts)
	}
}

func TestRegenerateKeepsIDsAndEdits(t *testing.T) {
	first := generate(t, nil, demo.Options(demo.Quick))
	edited := append([]model.Test(nil), first.Tests...)
	edited[0].Notes = "checked by finance"
	edited = append(edited, model.Test{ID: "t-0900", Question: "How many stores do we have?", Expected: model.NumAnswer(12), Unit: model.UnitCount})
	again := generate(t, edited, demo.Options(demo.Quick))
	if len(again.Changes) != 0 {
		t.Errorf("unchanged sources gave %d changes: %+v", len(again.Changes), again.Changes[0])
	}
	byID := map[string]model.Test{}
	for _, tt := range again.Tests {
		byID[tt.ID] = tt
	}
	if byID[first.Tests[0].ID].Notes != "checked by finance" {
		t.Error("a hand edit was lost")
	}
	if _, ok := byID["t-0900"]; !ok {
		t.Error("a hand-written test was dropped")
	}
	for _, tt := range first.Tests {
		if byID[tt.ID].Question != tt.Question {
			t.Errorf("%s changed question", tt.ID)
		}
	}
}

func TestMerge(t *testing.T) {
	q := func(m string) *model.Query { return &model.Query{Measure: m} }
	old := []model.Test{
		{ID: "t-0001", Source: "semantic-model:S", Question: "A?", Query: q("A"), SourceHash: "1"},
		{ID: "t-0002", Source: "semantic-model:S", Question: "B?", Query: q("B"), SourceHash: "1"},
		{ID: "t-0005", Source: "semantic-model:S", Question: "Gone?", Query: q("Gone"), SourceHash: "1"},
		{ID: "t-0007", Source: "manual", Question: "Mine?"},
	}
	fresh := []model.Test{
		{Source: "semantic-model:S", Question: "A?", Query: q("A"), SourceHash: "1"},
		{Source: "semantic-model:S", Question: "B?", Query: q("B"), SourceHash: "2"},
		{Source: "semantic-model:S", Question: "New?", Query: q("New"), SourceHash: "1", Status: model.StatusConflict, ConflictOf: "#0"},
	}
	out, changes := gen.Merge(old, fresh)
	what := map[string]string{}
	for _, c := range changes {
		what[c.ID] = c.What
	}
	want := map[string]string{"t-0002": "changed", "t-0008": "added", "t-0005": "removed"}
	if !reflect.DeepEqual(what, want) {
		t.Errorf("changes %v, want %v", what, want)
	}
	ids := map[string]model.Test{}
	for _, tt := range out {
		ids[tt.ID] = tt
	}
	if _, ok := ids["t-0007"]; !ok {
		t.Error("hand-written test dropped")
	}
	if ids["t-0008"].ConflictOf != "t-0001" {
		t.Errorf("conflict link %q, want t-0001", ids["t-0008"].ConflictOf)
	}
}

func TestReconcile(t *testing.T) {
	q := &model.Query{Measure: "Revenue", Filters: map[string]string{"Date[Year]": "2025"}}
	tests := []model.Test{
		{Source: "example-queries:A", Question: "Revenue in 2025?", Query: q, Unit: model.UnitCurrency, Expected: model.NumAnswer(100)},
		{Source: "semantic-model:S", Question: "What was revenue in 2025?", Query: q, Unit: model.UnitCurrency, Expected: model.NumAnswer(100.2)},
		{Source: "file:q.csv", Question: "revenue in 2025 ?", Unit: model.UnitCurrency, Expected: model.NumAnswer(90)},
	}
	kept, dropped := gen.Reconcile(tests, score.DefaultTolerance)
	if dropped != 1 || len(kept) != 2 {
		t.Fatalf("kept %d dropped %d", len(kept), dropped)
	}
	if kept[0].Status != model.StatusConflict || kept[1].Status != model.StatusConflict || kept[0].ConflictOf != "#1" {
		t.Errorf("conflict not marked: %+v", kept)
	}
}

func TestTestFileRoundTrip(t *testing.T) {
	out := generate(t, nil, demo.Options(demo.Quick))
	path := filepath.Join(t.TempDir(), "tests", "t.yaml")
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := gen.WriteTests(path, out.Tests); err != nil {
		t.Fatal(err)
	}
	back, err := gen.ReadTests(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != len(out.Tests) {
		t.Fatalf("read %d of %d tests", len(back), len(out.Tests))
	}
	for i := range back {
		a, b := back[i], out.Tests[i]
		if a.ID != b.ID || a.Question != b.Question || a.QueryText != b.QueryText || model.FormatAnswer(a.Expected, a.Unit, "") != model.FormatAnswer(b.Expected, b.Unit, "") {
			t.Errorf("%s changed in the round trip", a.ID)
		}
	}
	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), "# Countermark tests") || strings.Contains(string(b), "\r") {
		t.Error("header missing or CRLF line endings")
	}
	if tests, err := gen.ReadTests(filepath.Join(t.TempDir(), "missing.yaml")); err != nil || tests != nil {
		t.Error("a missing file should read as no tests")
	}
}

func TestReadTestsErrors(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"noq.yaml":   "- id: t-1\n  expected: 5\n",
		"noid.yaml":  "- question: x\n  expected: 5\n",
		"grade.yaml": "- id: t-1\n  question: x\n  grade: Z\n  expected: 5\n",
		"bad.yaml":   "- id: [\n",
	} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(body), 0o644)
		if _, err := gen.ReadTests(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	p := filepath.Join(dir, "hand.yaml")
	os.WriteFile(p, []byte("- id: t-1\n  question: How many stores?\n  expected: 12\n"), 0o644)
	tests, err := gen.ReadTests(p)
	if err != nil || tests[0].Grade != model.GradeB {
		t.Errorf("hand-written test: %v %+v", err, tests)
	}
}

func TestPlanFor(t *testing.T) {
	for _, max := range []int{1, 10, 200, 999} {
		for _, fiscal := range []bool{true, false} {
			plan := gen.PlanFor(max, fiscal)
			sum := 0
			for _, n := range plan {
				sum += n
			}
			if sum != max {
				t.Errorf("PlanFor(%d, %v) adds up to %d", max, fiscal, sum)
			}
			if !fiscal && plan[gen.KindFiscal] != 0 {
				t.Error("fiscal questions with no fiscal calendar")
			}
		}
	}
}

func TestDescribe(t *testing.T) {
	cases := map[string]string{
		"semantic-model:Sales": "Sales semantic model", "example-queries:SalesAgent": "Example queries on SalesAgent",
		"file:tests/q.xlsx": "q.xlsx", "table:Orders": "Orders table", "manual": "Written by hand", "": "Written by hand",
		"verified-queries:V": "Verified queries in V", "metric-view:M": "M metric view", "semantic-view:S": "S semantic view", "other:x": "other:x",
	}
	for in, want := range cases {
		if got := gen.Describe(in); got != want {
			t.Errorf("Describe(%q) = %q, want %q", in, got, want)
		}
	}
	if gen.NormQuestion("  What was Revenue in 2025 ? ") != gen.NormQuestion("what was revenue in 2025?") {
		t.Error("NormQuestion")
	}
}

func TestArticles(t *testing.T) {
	out := generate(t, nil, demo.Options(demo.Quick))
	for _, tt := range out.Tests {
		for _, q := range append([]string{tt.Question}, tt.Phrasings...) {
			for _, name := range []string{"United Kingdom", "United States"} {
				if i := strings.Index(q, name); i >= 0 && !strings.HasSuffix(q[:i], "the ") && !strings.HasSuffix(strings.TrimSpace(q[:i]), ",") && i > 0 && strings.HasSuffix(q[:i], "in ") {
					t.Errorf("%s: %q needs \"the\"", tt.ID, q)
				}
			}
		}
	}
}

// TestMonthsWithoutAFullYear: with less than a year of data, like the
// Pagila sample database (February to August 2022), questions name the
// months with data from first day to last, not only "last month".
func TestMonthsWithoutAFullYear(t *testing.T) {
	day := func(s string) time.Time {
		d, err := time.Parse("2006-01-02", s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	cat := &model.Catalog{Name: "rental",
		Measures: []model.Measure{{Name: "rentals", Table: "rental", Unit: model.UnitCount, Spoken: "rentals"}},
		Calendar: &model.Calendar{Table: "rental", DateColumn: "rental_date", Year: "rental_date.year", Quarter: "rental_date.quarter",
			Month: "rental_date.month", QuarterFormat: "%d", MonthFormat: "2006-01", First: day("2022-02-14"), Last: day("2022-08-23")}}
	tests := gen.ModelQuestions(cat, "test", model.GenOptions{Max: 40, Now: day("2026-12-19"), Seed: 1}, map[string]bool{})
	months := map[string]bool{}
	for _, x := range tests {
		if x.Kind != gen.KindSingle {
			continue
		}
		if x.Query.Filters["rental.rental_date.year"] != "" {
			t.Errorf("%q filters on a year it doesn't need: %v", x.Question, x.Query.Filters)
		}
		for k, v := range x.Query.Filters {
			if strings.HasSuffix(k, "[rental_date.month]") {
				months[v] = true
			}
		}
	}
	want := map[string]bool{"2022-03": true, "2022-04": true, "2022-05": true, "2022-06": true, "2022-07": true}
	for m := range months {
		if !want[m] {
			t.Errorf("asked about %s, which isn't a full month of data", m)
		}
	}
	if len(months) < 3 {
		t.Errorf("months asked about: %v, want several of March to July 2022", months)
	}
	for _, x := range tests {
		if x.Kind == gen.KindSingle && !strings.Contains(x.Question, " 2022") {
			t.Errorf("a single question with no month: %q", x.Question)
		}
	}
}
