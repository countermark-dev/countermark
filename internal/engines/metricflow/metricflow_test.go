// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package metricflow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

const fixture = `{
  "semantic_models": [
    {"name": "customers", "entities": [{"name": "customer", "type": "primary"}],
     "dimensions": [{"name": "ds", "type": "time"}, {"name": "customer_country", "type": "categorical", "label": "Country"}]},
    {"name": "transactions", "primary_entity": "transaction", "entities": [{"name": "customer", "type": "foreign"}],
     "dimensions": [{"name": "is_large", "type": "categorical"}]}
  ],
  "metrics": [
    {"name": "transaction_amount", "type": "simple", "label": "Transaction Amount (USD)"},
    {"name": "transactions", "type": "simple", "label": "Transactions"},
    {"name": "cancellation_rate", "type": "ratio"},
    {"name": "cumulative_transactions", "type": "cumulative"}
  ]
}`

func project(t *testing.T) string {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ManifestPath(dir), []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReadManifest(t *testing.T) {
	cat, err := ReadManifest(project(t), 7)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range cat.Measures {
		names = append(names, m.Name+":"+string(m.Unit))
	}
	if got := strings.Join(names, " "); got != "transaction_amount:currency transactions:count cancellation_rate:percent" {
		t.Errorf("measures = %s", got)
	}
	if len(cat.Dimensions) != 2 || cat.Dimensions[0].Column != "customer__customer_country" || cat.Dimensions[0].Noun != "country" ||
		cat.Dimensions[1].Column != "transaction__is_large" {
		t.Errorf("dimensions = %+v", cat.Dimensions)
	}
	if c := cat.Calendar; c == nil || c.Year != YearField || c.FiscalStart != 7 || c.FiscalYear != FiscalYearField {
		t.Errorf("calendar = %+v", c)
	}
	if _, err := ReadManifest(t.TempDir(), 0); err == nil || !strings.Contains(err.Error(), "dbt parse") {
		t.Errorf("missing manifest: %v", err)
	}
}

func TestCompile(t *testing.T) {
	e := &Engine{Command: "mf", FiscalStart: 7}
	ref := func(c string) string { return ref(c) }
	cases := []struct {
		q    model.Query
		want string
	}{
		{model.Query{Measure: "transactions"}, `mf query --metrics transactions`},
		{model.Query{Measure: "transactions", Filters: map[string]string{ref(YearField): "2022", ref("customer__customer_country"): "O'Hare"}},
			`mf query --metrics transactions --where "{{ Dimension('customer__customer_country') }} = 'O''Hare' AND {{ TimeDimension('metric_time', 'day') }} >= '2022-01-01' AND {{ TimeDimension('metric_time', 'day') }} < '2023-01-01'"`},
		{model.Query{Measure: "transactions", Filters: map[string]string{ref(YearField): "2022", ref(QuarterField): "2"}},
			`mf query --metrics transactions --where "{{ TimeDimension('metric_time', 'day') }} >= '2022-04-01' AND {{ TimeDimension('metric_time', 'day') }} < '2022-07-01'"`},
		{model.Query{Measure: "transactions", Filters: map[string]string{ref(MonthField): "2022-12"}},
			`mf query --metrics transactions --where "{{ TimeDimension('metric_time', 'day') }} >= '2022-12-01' AND {{ TimeDimension('metric_time', 'day') }} < '2023-01-01'"`},
		{model.Query{Measure: "transactions", Filters: map[string]string{ref(FiscalYearField): "2023", ref(FiscalQtrField): "1"}},
			`mf query --metrics transactions --where "{{ TimeDimension('metric_time', 'day') }} >= '2022-07-01' AND {{ TimeDimension('metric_time', 'day') }} < '2022-10-01'"`},
		{model.Query{Measure: "transactions", Top: &model.Top{By: ref("customer__customer_country"), N: 3}},
			`mf query --metrics transactions --group-by customer__customer_country --order -transactions --limit 3`},
		{model.Query{Measure: "transactions", Change: &model.Change{On: ref(YearField), From: "2021", To: "2022"}},
			"mf query --metrics transactions --where \"{{ TimeDimension('metric_time', 'day') }} >= '2022-01-01' AND {{ TimeDimension('metric_time', 'day') }} < '2023-01-01'\"\n" +
				"mf query --metrics transactions --where \"{{ TimeDimension('metric_time', 'day') }} >= '2021-01-01' AND {{ TimeDimension('metric_time', 'day') }} < '2022-01-01'\""},
	}
	for _, c := range cases {
		got, err := e.Compile(c.q)
		if err != nil {
			t.Errorf("%+v: %v", c.q, err)
			continue
		}
		if got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.q, got, c.want)
		}
		for _, l := range strings.Split(got, "\n") {
			if _, err := splitArgs(l); err != nil {
				t.Errorf("%s: %v", l, err)
			}
		}
	}
	for _, q := range []model.Query{
		{Table: "dbt", Measure: "x"},
		{Measure: "x", Filters: map[string]string{ref(QuarterField): "2"}},
		{Measure: "x", Filters: map[string]string{"Other[c]": "v"}},
		{Measure: "x", Filters: map[string]string{ref(YearField): "twenty"}},
	} {
		if _, err := e.Compile(q); err == nil {
			t.Errorf("%+v compiled", q)
		}
	}
	if _, err := (&Engine{Command: "mf"}).Compile(model.Query{Measure: "x", Filters: map[string]string{ref(FiscalYearField): "2023"}}); err == nil {
		t.Error("fiscal year with no fiscal_start compiled")
	}
}

func TestReadCSVWindows(t *testing.T) {
	r, err := readCSV([]byte("region,v\r\r\n\"North, East\",4\r\r\n\"\",\r\r\n"))
	if err != nil || len(r.Rows) != 2 || r.Rows[0][0].Text != "North, East" || *r.Rows[0][1].Num != 4 {
		t.Fatalf("%+v, %v", r, err)
	}
}

func TestSplitArgs(t *testing.T) {
	in := []string{"query", "--where", `a "b" \c $d`, "", "plain"}
	got, err := splitArgs(quoteArgs(in))
	if err != nil || strings.Join(got, "|") != strings.Join(in, "|") {
		t.Errorf("round trip = %q, %v", got, err)
	}
	if _, err := splitArgs(`mf "open`); err == nil {
		t.Error("unclosed quote passed")
	}
}

// fake answers mf with canned CSV, by the arguments it gets.
func fake(t *testing.T, answers map[string]string, calls *[]string) Runner {
	return func(ctx context.Context, dir, command string, args ...string) ([]byte, error) {
		var csvPath string
		var key []string
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "--csv":
				csvPath = args[i+1]
				i++
			case "--quiet":
			default:
				key = append(key, args[i])
			}
		}
		k := strings.Join(key, " ")
		*calls = append(*calls, k)
		if csvPath == "" {
			return []byte("mf, version 0.16.0\n"), nil
		}
		out, ok := answers[k]
		if !ok {
			t.Errorf("unexpected mf %s", k)
			return nil, exec.ErrNotFound
		}
		return nil, os.WriteFile(csvPath, []byte(out), 0o644)
	}
}

func TestExecute(t *testing.T) {
	var calls []string
	y := func(a, b string) string {
		return "{{ TimeDimension('metric_time', 'day') }} >= '" + a + "' AND {{ TimeDimension('metric_time', 'day') }} < '" + b + "'"
	}
	e := &Engine{Command: "mf", Metric: "transactions", Run: fake(t, map[string]string{
		"query --metrics transactions":                                                                       "transactions\n50\n",
		"query --metrics transactions --where " + y("2022-01-01", "2023-01-01"):                              "transactions\n30\n",
		"query --metrics transactions --where " + y("2021-01-01", "2022-01-01"):                              "transactions\n20\n",
		"query --metrics transactions --group-by customer__customer_country --order -transactions --limit 2": "customer__customer_country,transactions\nFR,12\nCA,9\n",
		"query --metrics transactions --group-by metric_time__day --order metric_time__day --limit 1":        "metric_time__day,transactions\n2022-03-07 00:00:00,2\n",
		"query --metrics transactions --group-by metric_time__day --order -metric_time__day --limit 1":       "metric_time__day,transactions\n2022-12-30 00:00:00,1\n",
	}, &calls)}
	ctx := context.Background()
	ref := func(c string) string { return ref(c) }

	text, _ := e.Compile(model.Query{Measure: "transactions"})
	r, err := e.Execute(ctx, text)
	if err != nil || len(r.Rows) != 1 || *r.Rows[0][0].Num != 50 {
		t.Fatalf("total = %+v, %v", r, err)
	}
	text, _ = e.Compile(model.Query{Measure: "transactions", Change: &model.Change{On: ref(YearField), From: "2021", To: "2022"}})
	r, err = e.Execute(ctx, text)
	if err != nil || *r.Rows[0][0].Num != 0.5 {
		t.Fatalf("change = %+v, %v", r, err)
	}
	text, _ = e.Compile(model.Query{Measure: "transactions", Top: &model.Top{By: ref("customer__customer_country"), N: 2}})
	r, err = e.Execute(ctx, text)
	if err != nil || len(r.Rows) != 2 || r.Rows[0][0].Text != "FR" {
		t.Fatalf("top = %+v, %v", r, err)
	}
	vals, err := e.SampleValues(ctx, model.Dimension{Table: Table, Column: "customer__customer_country"}, 2)
	if err != nil || strings.Join(vals, ",") != "FR,CA" {
		t.Errorf("samples = %v, %v", vals, err)
	}
	first, last, err := e.DateRange(ctx)
	if err != nil || first.Format("2006-01-02") != "2022-03-07" || last.Format("2006-01-02") != "2022-12-30" {
		t.Errorf("dates = %v %v %v", first, last, err)
	}
	if _, err := e.Execute(ctx, "mf validate-configs"); err == nil {
		t.Error("a command other than mf query ran")
	}
	if _, err := e.Execute(ctx, "rm -rf ."); err == nil {
		t.Error("a command other than mf query ran")
	}
	for _, c := range calls {
		if !strings.HasPrefix(c, "query ") {
			t.Errorf("ran mf %s", c)
		}
	}
}

// TestLive runs against a real dbt project when COUNTERMARK_MF_PROJECT names
// one, like the one mf tutorial makes.
func TestLive(t *testing.T) {
	dir := os.Getenv("COUNTERMARK_MF_PROJECT")
	if dir == "" {
		t.Skip("set COUNTERMARK_MF_PROJECT to a dbt project with MetricFlow")
	}
	cat, err := ReadManifest(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Dir: dir, Command: "mf", Run: Exec, Metric: "transactions"}
	ctx := context.Background()
	first, last, err := e.DateRange(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d metrics, %d dimensions, %s to %s", len(cat.Measures), len(cat.Dimensions), first.Format("2006-01-02"), last.Format("2006-01-02"))
	for _, q := range []model.Query{
		{Measure: "transaction_amount", Filters: map[string]string{ref(YearField): first.Format("2006")}},
		{Measure: "transactions", Top: &model.Top{By: ref("customer__customer_country"), N: 3}},
	} {
		text, err := e.Compile(q)
		if err != nil {
			t.Fatal(err)
		}
		r, err := e.Execute(ctx, text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		t.Logf("%s -> %v rows %v", text, len(r.Rows), r.Rows[0][len(r.Rows[0])-1].Num != nil)
	}
}

func ref(col string) string { return Table + "[" + col + "]" }

func TestSpoken(t *testing.T) {
	for _, c := range []struct{ name, label, want string }{
		{"revenue_usd", "Revenue (USD)", "revenue"},
		{"cancellations_mx", "Cancellations in Mexico", "cancellations in Mexico"},
		{"transaction_usd_na", "Transaction Amount in NA", "transaction amount in NA"},
		{"new_customers", "New Customer", "new customers"},
		{"quick_buy_transactions", "Quick Buy Transactions", "quick buy transactions"},
		{"orders", "", "orders"},
	} {
		if got := spoken(c.name, c.label); got != c.want {
			t.Errorf("spoken(%q, %q) = %q, want %q", c.name, c.label, got, c.want)
		}
	}
}

func TestPluralOf(t *testing.T) {
	for in, want := range map[string]string{"customer country": "customer countries", "region": "regions", "day": "days"} {
		if got := pluralOf(in); got != want {
			t.Errorf("pluralOf(%q) = %q, want %q", in, got, want)
		}
	}
}
