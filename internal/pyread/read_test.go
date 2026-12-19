// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pyread

import (
	"errors"
	goparser "go/parser"
	gotoken "go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// want is what a test expects Read to find. Empty fields aren't checked.
type want struct {
	aggs     []string // "fn:Column"
	filters  []string // "Column part op value"
	groupBy  string
	top      int
	resample string
	op       string
	period   string // the period's label
	sources  string
}

func check(t *testing.T, src string, w want) *Query {
	t.Helper()
	q, err := Read(src)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	var aggs []string
	for _, a := range q.Aggs {
		aggs = append(aggs, a.Fn+":"+a.Column)
	}
	if w.aggs != nil && strings.Join(aggs, ", ") != strings.Join(w.aggs, ", ") {
		t.Errorf("aggs = %v, want %v", aggs, w.aggs)
	}
	var fs []string
	for _, c := range q.Filters {
		s := c.Column + " " + c.Part + " " + c.Op + " " + strings.Join(c.Values, "|")
		if c.Fold {
			s += " fold"
		}
		fs = append(fs, strings.Join(strings.Fields(s), " "))
	}
	if w.filters != nil && strings.Join(fs, ", ") != strings.Join(w.filters, ", ") {
		t.Errorf("filters = %q, want %q", fs, w.filters)
	}
	if w.groupBy != "" && strings.Join(q.GroupBy, ",") != w.groupBy {
		t.Errorf("group by = %v, want %s", q.GroupBy, w.groupBy)
	}
	if q.Top != w.top {
		t.Errorf("top = %d, want %d", q.Top, w.top)
	}
	if q.Resample != w.resample {
		t.Errorf("resample = %q, want %q", q.Resample, w.resample)
	}
	if w.op != "" && q.Op != w.op {
		t.Errorf("op = %q, want %q", q.Op, w.op)
	}
	if w.period != "" {
		p, ok := q.Period()
		if !ok {
			t.Errorf("no period, want %s", w.period)
		} else if p.Label() != w.period {
			t.Errorf("period = %q, want %q", p.Label(), w.period)
		}
	}
	if w.sources != "" && strings.Join(q.Sources, ",") != w.sources {
		t.Errorf("sources = %v, want %s", q.Sources, w.sources)
	}
	return q
}

func TestShapes(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want want
	}{
		{"read and sum", `
import pandas as pd
sales = pd.read_csv('/mnt/data/sales.csv')
sales['SalesAmount'].sum()
`, want{aggs: []string{"sum:SalesAmount"}, filters: []string{}, sources: "/mnt/data/sales.csv"}},

		{"filter by column and value", `
df = pd.read_csv('sales.csv')
df[df['Country'] == 'Canada']['SalesAmount'].sum()
`, want{aggs: []string{"sum:SalesAmount"}, filters: []string{"Country == Canada"}}},

		{"filter with value on the left", `
canada = sales[1000 < sales['Units']]
canada.Units.sum()
`, want{aggs: []string{"sum:Units"}, filters: []string{"Units > 1000"}}},

		{"lower-cased filter", `
sub = df[(df['FY']==2026)&(df['Category'].str.lower()=='clothing')]
sub['ReturnQuantity'].sum()/sub['Quantity'].sum()
`, want{aggs: []string{"sum:ReturnQuantity", "sum:Quantity"}, filters: []string{"FY fiscal-year == 2026", "Category == clothing fold"}, op: "/", period: "fiscal 2026"}},

		{"isin", `
df.loc[df['Category'].isin(['Bikes', 'Helmets']), 'Units'].sum()
`, want{aggs: []string{"sum:Units"}, filters: []string{"Category in Bikes|Helmets"}}},

		{"query string", `
sales.query("Country == 'Canada' and Year == 2026")['SalesAmount'].sum()
`, want{aggs: []string{"sum:SalesAmount"}, filters: []string{"Country == Canada", "Year year == 2026"}, period: "calendar 2026"}},

		{"date range with strings", `
start='2026-04-01'; end='2026-06-30'
q = sales[(sales['OrderDate']>=start)&(sales['OrderDate']<=end)]
q['SalesAmount'].mean()
`, want{aggs: []string{"mean:SalesAmount"}, filters: []string{"OrderDate >= 2026-04-01", "OrderDate <= 2026-06-30"}, period: "Q2 2026"}},

		{"date range with timestamps and between", `
mask = sales['OrderDate'].between(pd.Timestamp('2026-01-01'), pd.Timestamp('2026-01-31'))
sales[mask]['OrderID'].nunique()
`, want{aggs: []string{"nunique:OrderID"}, period: "January 2026"}},

		{"exclusive end date", `
s = sales[(sales.OrderDate >= datetime(2025, 1, 1)) & (sales.OrderDate < datetime(2026, 1, 1))]
len(s)
`, want{aggs: []string{"size:"}, period: "calendar 2025"}},

		{"year part", `
sales[sales['OrderDate'].dt.year == 2024]['CustomerKey'].nunique()
`, want{aggs: []string{"nunique:CustomerKey"}, filters: []string{"OrderDate year == 2024"}, period: "calendar 2024"}},

		{"year and quarter parts", `
d = sales['OrderDate']
q4 = sales[(d.dt.year == 2026) & (d.dt.quarter == 4)]
q4['SalesAmount'].sum()
`, want{aggs: []string{"sum:SalesAmount"}, period: "Q4 2026"}},

		{"year column worked out first", `
sales['Year'] = sales['OrderDate'].dt.year
sales[sales['Year'] == 2025].shape[0]
`, want{aggs: []string{"size:"}, filters: []string{"OrderDate year == 2025"}, period: "calendar 2025"}},

		{"fiscal year with np.where", `
df['FY']=np.where(df['OrderDate'].dt.month>=4, df['OrderDate'].dt.year+1, df['OrderDate'].dt.year)
df[df['FY']==2026]['SalesAmount'].sum()
`, want{aggs: []string{"sum:SalesAmount"}, filters: []string{"FY fiscal-year == 2026"}, period: "fiscal 2026"}},

		{"fiscal year by adding a month test", `
df['FY'] = df['OrderDate'].dt.year + (df['OrderDate'].dt.month >= 7).astype(int)
df[df['FY'] == 2026]['Units'].sum()
`, want{aggs: []string{"sum:Units"}, period: "fiscal 2026"}},

		{"groupby sum sort head", `
top = sales.groupby('Country')['Units'].sum().sort_values(ascending=False).head(3)
top
`, want{aggs: []string{"sum:Units"}, groupBy: "Country", top: 3}},

		{"groupby nlargest", `
sales.groupby(['Country'])['SalesAmount'].sum().nlargest(5)
`, want{aggs: []string{"sum:SalesAmount"}, groupBy: "Country", top: 5}},

		{"groupby agg dict", `
sales.groupby('Category').agg({'Units': 'sum'})
`, want{aggs: []string{"sum:Units"}, groupBy: "Category"}},

		{"named aggregation", `
sales.groupby('Category').agg(units=('Units', 'sum'), orders=('OrderID', 'nunique'))
`, want{aggs: []string{"sum:Units", "nunique:OrderID"}, groupBy: "Category"}},

		{"count", `
sales[sales['Country']=='France']['OrderID'].count()
`, want{aggs: []string{"count:OrderID"}, filters: []string{"Country == France"}}},

		{"value counts", `
sales['Country'].value_counts().head(3)
`, want{aggs: []string{"count:Country"}, groupBy: "Country", top: 3}},

		{"merge", `
df = sales.merge(cust, on='CustomerKey', how='left')
uk = df[df['Country'] == 'United Kingdom']
uk['CustomerKey'].nunique()
`, want{aggs: []string{"nunique:CustomerKey"}, filters: []string{"Country == United Kingdom"}, sources: "sales,cust"}},

		{"pd.merge", `
df = pd.merge(sales, prod, on='ProductKey')
df[df.Category == 'Bikes'].Units.sum()
`, want{aggs: []string{"sum:Units"}, sources: "sales,prod"}},

		{"resample by month", `
sales.resample('M', on='OrderDate')['SalesAmount'].sum()
`, want{aggs: []string{"sum:SalesAmount"}, resample: "month"}},

		{"resample by quarter", `
sales.set_index('OrderDate').resample('Q')['Units'].sum()
`, want{aggs: []string{"sum:Units"}, resample: "quarter"}},

		{"resample by year", `
sales.resample('YE', on='OrderDate').agg({'SalesAmount': 'sum'})
`, want{aggs: []string{"sum:SalesAmount"}, resample: "year"}},

		{"difference of two years", `
a = sales[sales.OrderDate.dt.year == 2026]['SalesAmount'].sum()
b = sales[sales.OrderDate.dt.year == 2025]['SalesAmount'].sum()
a - b
`, want{aggs: []string{"sum:SalesAmount", "sum:SalesAmount"}, op: "-"}},

		{"printed answer", `
total = sales['Units'].sum()
print(f"Units: {total}")
print(total)
`, want{aggs: []string{"sum:Units"}}},

		{"round of a result", `
round(float(sales['Margin'].mean()), 2)
`, want{aggs: []string{"mean:Margin"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			check(t, tc.src, tc.want)
		})
	}
}

func TestLiveRunQueries(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// t-0151 asked about last quarter, Q4 2026, and the agent picked April to June.
	q := check(t, read("live-0151.py"), want{
		aggs:    []string{"sum:SalesAmount - DiscountAmount", "sum:SalesAmount - DiscountAmount", "sum:TotalCost", "sum:SalesAmount - DiscountAmount"},
		filters: []string{"OrderDate >= 2026-04-01", "OrderDate <= 2026-06-30"},
		period:  "Q2 2026",
	})
	p, _ := q.Period()
	if !p.From.Equal(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)) || !p.To.Equal(time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("t-0151 period = %v to %v", p.From, p.To)
	}

	// t-0163 asked about 2026 and the agent worked out a fiscal year from April.
	q = check(t, read("live-0163.py"), want{
		aggs:    []string{"nunique:CustomerKey"},
		filters: []string{"Country == United Kingdom", "FY fiscal-year == 2026"},
		period:  "fiscal 2026",
		sources: "sales,cust",
	})
	p, _ = q.Period()
	if !p.Known || !p.From.Equal(time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC)) || !p.To.Equal(time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("t-0163 period = %v to %v, known %v", p.From, p.To, p.Known)
	}
	if fy := q.Filters[1].Fiscal; fy == nil || fy.StartMonth != 4 || fy.DateColumn != "OrderDate" {
		t.Errorf("t-0163 fiscal year = %+v", fy)
	}

	// t-0135 loads one file and works nothing out.
	if _, err := Read(read("live-0135.py")); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("t-0135: err = %v, want ErrNoAnswer", err)
	}
}

func TestUnreadable(t *testing.T) {
	for name, src := range map[string]string{
		"syntax error":         "df[df['a'] == ]",
		"unclosed bracket":     "df[(df['a'] == 1]",
		"answer from a loop":   "total = 0\nfor x in rows:\n    total += x\ntotal",
		"apply with a lambda":  "df['Units'].apply(lambda x: x * 2).sum()",
		"or of filters":        "df[(df['a'] == 1) | (df['b'] == 2)]['c'].sum()",
		"negated filter":       "df[~(df['a'] == 1)]['c'].sum()",
		"unknown filter value": "x = get_value()\ndf[df['a'] == x]['c'].sum()",
		"answer is rows":       "df[df['a'] == 1]",
		"dropped duplicates":   "df.drop_duplicates()['c'].sum()",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Read(src)
			var u *Unreadable
			if !errors.As(err, &u) {
				t.Fatalf("err = %v, want Unreadable", err)
			}
		})
	}
}

func TestNoAnswer(t *testing.T) {
	for _, src := range []string{
		"",
		"# just a comment",
		"import pandas as pd\nprod = pd.read_csv('product.csv')",
	} {
		if _, err := Read(src); !errors.Is(err, ErrNoAnswer) {
			t.Errorf("%q: err = %v, want ErrNoAnswer", src, err)
		}
	}
}

func TestParsesPython(t *testing.T) {
	// Valid Python that pyread doesn't follow must still parse.
	src := `
"""Docstring."""
from datetime import datetime, timedelta
import numpy as np, pandas as pd

@decorator
def helper(a, b=lambda x: x + 1, *args, **kw) -> int:
    if a:
        return a
    elif b:
        pass
    else:
        raise ValueError("no")

class C(object):
    x: int = 5

try:
    y = {k: v for k, v in zip([1, 2], [3, 4])}
except (KeyError, ValueError) as e:
    y = None
finally:
    z = [i ** 2 for i in range(3) if i % 2 == 0]

with open('f') as fh, open('g') as gh:
    s = fh.read()

while False:
    break

w = (1 if y else 2)
v = not y and (y is not None) or 3 in z
t = x[1:2, ::3]
u = {*z, 1}
r = f"{a!r:>10}" rb'\x00' 'x'
n = 0x1F + 1_000 + 1e-3 + 2j
total = \
    1 + 2
`
	if _, err := Parse(src); err != nil {
		t.Fatal(err)
	}
}

func TestSpans(t *testing.T) {
	src := "df[df['Country'] == 'Canada']['Units'].sum()"
	q, err := Read(src)
	if err != nil {
		t.Fatal(err)
	}
	f := q.Filters[0]
	if got := src[f.Span.Start:f.Span.End]; got != "df['Country'] == 'Canada'" {
		t.Errorf("filter span = %q", got)
	}
	a := q.Aggs[0]
	if got := src[a.Span.Start:a.Span.End]; got != src {
		t.Errorf("agg span = %q", got)
	}
}

// TestNeverRuns keeps pyread from running anything: it may only read text.
func TestNeverRuns(t *testing.T) {
	banned := map[string]bool{"os/exec": true, "syscall": true, "net": true, "net/http": true, "plugin": true, "unsafe": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := gotoken.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := goparser.ParseFile(fset, name, nil, goparser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if p := strings.Trim(imp.Path.Value, `"`); banned[p] || p == "os" {
				t.Errorf("%s imports %s", name, p)
			}
		}
	}
}
