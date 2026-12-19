// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"context"
	"embed"
	"fmt"
	"math"
	"math/bits"
	"sort"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/engines/dax"
	"github.com/countermark-dev/countermark/internal/model"
)

//go:embed sample
var sampleFS embed.FS

// Example is an example query on the sample agent, with the structured query it means.
type Example struct {
	model.ExampleQuery `yaml:",inline"`
	Query              model.Query       `yaml:"query"`
	Inline             map[string]string `yaml:"inline"`
}

type sampleModel struct {
	Name       string            `yaml:"name"`
	Measures   []model.Measure   `yaml:"measures"`
	Dimensions []model.Dimension `yaml:"dimensions"`
	Calendar   *model.Calendar   `yaml:"calendar"`
	Tables     []model.Table     `yaml:"tables"`
	Examples   []Example         `yaml:"examples"`
	Catalog    model.Catalog     `yaml:"-"`
}

var (
	modelOnce sync.Once
	sample    *sampleModel
)

func loadModel() *sampleModel {
	modelOnce.Do(func() {
		b, err := sampleFS.ReadFile("sample/model.yaml")
		if err != nil {
			panic(err)
		}
		var m sampleModel
		if err := yaml.Unmarshal(b, &m); err != nil {
			panic(fmt.Sprintf("the built-in sample model doesn't parse: %v", err))
		}
		m.Calendar.First = firstDay
		m.Calendar.Last = lastDay
		m.Catalog = model.Catalog{Name: m.Name, Measures: m.Measures, Dimensions: m.Dimensions, Calendar: m.Calendar, Tables: m.Tables}
		for i := range m.Examples {
			ex := &m.Examples[i]
			text, err := dax.Compile(ex.Query, dax.Options{Inline: ex.Inline})
			if err != nil {
				panic(err)
			}
			ex.Text = text
			ex.Dialect = "dax"
			if mm, ok := m.Catalog.Measure(ex.Query.Measure); ok && ex.Query.Top == nil {
				ex.Unit = mm.Unit
			}
		}
		sample = &m
	})
	return sample
}

// Catalog returns the sample model with its example queries.
func Catalog() *model.Catalog {
	m := loadModel()
	c := m.Catalog
	c.Examples = nil
	for _, e := range m.Examples {
		c.Examples = append(c.Examples, e.ExampleQuery)
	}
	return &c
}

// Examples returns the example queries with their structured form.
func Examples() []Example { return loadModel().Examples }

// Engine runs queries on the sample data. It speaks DAX, like Power BI.
type Engine struct {
	d     *Dataset
	mu    sync.Mutex
	texts map[string]model.Query
}

// NewEngine returns an engine over the sample data.
func NewEngine() *Engine {
	e := &Engine{d: Data(), texts: map[string]model.Query{}}
	for _, ex := range Examples() {
		e.texts[ex.Text] = ex.Query
	}
	return e
}

// Dialect is DAX.
func (e *Engine) Dialect() string { return "dax" }

// Compile writes DAX and remembers what it meant, so Execute can run it.
func (e *Engine) Compile(q model.Query) (string, error) {
	text, err := dax.Compile(q, dax.Options{})
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	e.texts[text] = q
	e.mu.Unlock()
	return text, nil
}

// Execute runs DAX that this engine wrote or that's an example query.
func (e *Engine) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	q, ok := e.texts[text]
	e.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("the sample engine only runs queries it wrote or the sample's example queries")
	}
	ans, err := e.Evaluate(q)
	if err != nil {
		return nil, err
	}
	t := &model.ResultTable{Columns: []string{"v"}}
	if ans.Num != nil {
		v := *ans.Num
		t.Rows = [][]model.Value{{{Num: &v}}}
	}
	for _, s := range ans.List {
		t.Rows = append(t.Rows, []model.Value{{Text: s}})
	}
	return t, nil
}

// SampleValues returns the most common values of a column, most common first.
func (e *Engine) SampleValues(ctx context.Context, dim model.Dimension, n int) ([]string, error) {
	get, err := e.column(dim.Ref())
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for i := range e.d.lines {
		counts[get(&e.d.lines[i])]++
	}
	vals := make([]string, 0, len(counts))
	for v := range counts {
		vals = append(vals, v)
	}
	sort.Slice(vals, func(i, j int) bool {
		if counts[vals[i]] != counts[vals[j]] {
			return counts[vals[i]] > counts[vals[j]]
		}
		return vals[i] < vals[j]
	})
	if n > 0 && len(vals) > n {
		vals = vals[:n]
	}
	return vals, nil
}

func (e *Engine) column(ref string) (func(*line) string, error) {
	switch strings.ToLower(strings.ReplaceAll(ref, "'", "")) {
	case "product[category]":
		return func(l *line) string { return categories[l.category].name }, nil
	case "customer[country]":
		return func(l *line) string { return countries[l.country].name }, nil
	case "date[year]":
		return func(l *line) string { return strconv.Itoa(int(l.year)) }, nil
	case "date[quarter]":
		return func(l *line) string { return "Q" + strconv.Itoa(quarter(int(l.month))) }, nil
	case "date[month]":
		return func(l *line) string { return fmt.Sprintf("%04d-%02d", l.year, l.month) }, nil
	case "date[fiscal year]":
		return func(l *line) string { return "FY" + strconv.Itoa(fiscalYear(int(l.year), int(l.month))) }, nil
	case "date[fiscal quarter]":
		return func(l *line) string { return "FQ" + strconv.Itoa(fiscalQuarter(int(l.month))) }, nil
	}
	return nil, fmt.Errorf("the sample model has no column %s", ref)
}

type acc struct {
	gross, disc, cost int64
	qty, returned     int64
	lines             int64
	orders, customers bitset
}

func newAcc(d *Dataset) *acc {
	return &acc{orders: newBitset(d.orders + 1), customers: newBitset(customerCount)}
}

func (a *acc) add(l *line) {
	a.gross += l.price * int64(l.qty)
	a.disc += l.discount
	a.cost += l.cost
	a.qty += int64(l.qty)
	a.returned += int64(l.returned)
	a.lines++
	a.orders.set(int(l.order))
	a.customers.set(int(l.customer))
}

func (a *acc) measure(name string) (float64, error) {
	rev := float64(a.gross-a.disc) / 100
	switch strings.ToLower(name) {
	case "revenue":
		return round(rev, 2), nil
	case "sales amount":
		return round(float64(a.gross)/100, 2), nil
	case "orders":
		return float64(a.orders.count()), nil
	case "gross margin %":
		if rev == 0 {
			return 0, nil
		}
		return round((rev-float64(a.cost)/100)/rev, 6), nil
	case "avg order value":
		n := a.orders.count()
		if n == 0 {
			return 0, nil
		}
		return round(rev/float64(n), 2), nil
	case "units sold":
		return float64(a.qty), nil
	case "returns rate":
		if a.qty == 0 {
			return 0, nil
		}
		return round(float64(a.returned)/float64(a.qty), 6), nil
	case "customers":
		return float64(a.customers.count()), nil
	// Expressions the sample agent writes by hand.
	case "return quantity": // SUM(Sales[ReturnQuantity])
		return float64(a.returned), nil
	case "customer key count": // COUNT(Sales[CustomerKey]): one per order line
		return float64(a.lines), nil
	}
	return 0, fmt.Errorf("the sample model has no measure %q", name)
}

func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}

type pred func(*line) bool

func (e *Engine) predicates(filters map[string]string) ([]pred, error) {
	var ps []pred
	for ref, val := range filters {
		get, err := e.column(ref)
		if err != nil {
			return nil, err
		}
		want := val
		ps = append(ps, func(l *line) bool { return get(l) == want })
	}
	return ps, nil
}

func (e *Engine) aggregate(filters map[string]string, extra pred) (*acc, error) {
	ps, err := e.predicates(filters)
	if err != nil {
		return nil, err
	}
	a := newAcc(e.d)
	for i := range e.d.lines {
		l := &e.d.lines[i]
		ok := true
		for _, p := range ps {
			if !p(l) {
				ok = false
				break
			}
		}
		if ok && (extra == nil || extra(l)) {
			a.add(l)
		}
	}
	return a, nil
}

// Evaluate runs a structured query on the sample data.
func (e *Engine) Evaluate(q model.Query) (model.Answer, error) {
	if q.Table != "" {
		v, err := e.table(q)
		return model.NumAnswer(v), err
	}
	switch {
	case q.Top != nil:
		get, err := e.column(q.Top.By)
		if err != nil {
			return model.Answer{}, err
		}
		groups := map[string]*acc{}
		ps, err := e.predicates(q.Filters)
		if err != nil {
			return model.Answer{}, err
		}
		for i := range e.d.lines {
			l := &e.d.lines[i]
			ok := true
			for _, p := range ps {
				if !p(l) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
			k := get(l)
			if groups[k] == nil {
				groups[k] = newAcc(e.d)
			}
			groups[k].add(l)
		}
		type kv struct {
			k string
			v float64
		}
		var all []kv
		for k, a := range groups {
			v, err := a.measure(q.Measure)
			if err != nil {
				return model.Answer{}, err
			}
			all = append(all, kv{k, v})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].v != all[j].v {
				return all[i].v > all[j].v
			}
			return all[i].k < all[j].k
		})
		var out []string
		for i := 0; i < q.Top.N && i < len(all); i++ {
			out = append(out, all[i].k)
		}
		return model.Answer{List: out}, nil
	case q.Change != nil:
		at := func(v string) (float64, error) {
			f := copyFilters(q.Filters)
			f[q.Change.On] = v
			a, err := e.aggregate(f, nil)
			if err != nil {
				return 0, err
			}
			return a.measure(q.Measure)
		}
		from, err := at(q.Change.From)
		if err != nil {
			return model.Answer{}, err
		}
		to, err := at(q.Change.To)
		if err != nil {
			return model.Answer{}, err
		}
		if from == 0 {
			return model.Answer{}, fmt.Errorf("can't work out a change from zero")
		}
		return model.NumAnswer(round((to-from)/from, 6)), nil
	default:
		a, err := e.aggregate(q.Filters, nil)
		if err != nil {
			return model.Answer{}, err
		}
		v, err := a.measure(q.Measure)
		return model.NumAnswer(v), err
	}
}

func copyFilters(f map[string]string) map[string]string {
	out := make(map[string]string, len(f)+1)
	for k, v := range f {
		out[k] = v
	}
	return out
}

func (e *Engine) table(q model.Query) (float64, error) {
	d := e.d
	switch strings.ToLower(q.Table) {
	case "sales":
		switch q.Agg {
		case model.AggCount:
			return float64(len(d.lines)), nil
		case model.AggDistinct:
			switch strings.ToLower(q.Column) {
			case "orderid":
				return float64(d.orders), nil
			case "customerkey":
				b := newBitset(customerCount)
				for i := range d.lines {
					b.set(int(d.lines[i].customer))
				}
				return float64(b.count()), nil
			case "productkey":
				b := newBitset(len(d.productCategory))
				for i := range d.lines {
					b.set(int(d.lines[i].product))
				}
				return float64(b.count()), nil
			}
		case model.AggSum:
			var s int64
			cents := true
			for i := range d.lines {
				l := &d.lines[i]
				switch strings.ToLower(q.Column) {
				case "quantity":
					s += int64(l.qty)
					cents = false
				case "returnquantity":
					s += int64(l.returned)
					cents = false
				case "salesamount":
					s += l.price * int64(l.qty)
				case "discountamount":
					s += l.discount
				case "totalcost":
					s += l.cost
				default:
					return 0, fmt.Errorf("the sample table Sales has no numeric column %s", q.Column)
				}
			}
			if cents {
				return float64(s) / 100, nil
			}
			return float64(s), nil
		}
	case "customer":
		switch {
		case q.Agg == model.AggCount, q.Agg == model.AggDistinct && strings.EqualFold(q.Column, "CustomerKey"):
			return customerCount, nil
		case q.Agg == model.AggDistinct && strings.EqualFold(q.Column, "Country"):
			return float64(len(countries)), nil
		}
	case "product":
		if q.Agg == model.AggCount || q.Agg == model.AggDistinct {
			return float64(len(d.productCategory)), nil
		}
	}
	return 0, fmt.Errorf("the sample data can't answer %s %s %s", q.Agg, q.Table, q.Column)
}

type bitset []uint64

func newBitset(n int) bitset { return make(bitset, (n+63)/64) }

func (b bitset) set(i int) { b[i/64] |= 1 << (uint(i) % 64) }

func (b bitset) count() int {
	n := 0
	for _, w := range b {
		n += bits.OnesCount64(w)
	}
	return n
}
