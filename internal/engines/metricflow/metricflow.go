// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package metricflow reads dbt MetricFlow metrics and works out right answers
// with the mf command line: mf query only reads.
//
// The catalog comes from target/semantic_manifest.json, which dbt parse
// writes. Each query is one or two mf query command lines; a change from one
// year to the next is two, and the engine divides them.
package metricflow

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// Table is the name dimension refs use: dbt[customer__region].
const Table = "dbt"

// Calendar fields. They're worked out from metric_time, not columns.
const (
	YearField       = "metric_time__year"
	QuarterField    = "metric_time__quarter"
	MonthField      = "metric_time__month"
	FiscalYearField = "metric_time__fiscal_year"
	FiscalQtrField  = "metric_time__fiscal_quarter"
	dayField        = "metric_time__day"
)

// Runner runs mf with args in dir and returns what it printed. Errors carry
// what it printed to stderr.
type Runner func(ctx context.Context, dir, command string, args ...string) ([]byte, error)

// Exec runs the real command.
func Exec(ctx context.Context, dir, command string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 600 {
			msg = msg[len(msg)-600:]
		}
		var nf *exec.Error
		if errors.As(err, &nf) {
			return nil, &NotFound{Command: command}
		}
		return nil, fmt.Errorf("%s %s: %w: %s", command, strings.Join(args[:1], " "), err, msg)
	}
	return out.Bytes(), nil
}

// NotFound means the mf command isn't installed or isn't on PATH.
type NotFound struct{ Command string }

func (e *NotFound) Error() string {
	return e.Command + " isn't installed or isn't on PATH"
}

// Engine runs mf query in a dbt project.
type Engine struct {
	Dir         string // the dbt project folder
	Command     string // "mf"
	Run         Runner
	FiscalStart int      // 1 to 12; 0 or 1 means no fiscal calendar
	Metric      string   // the metric used for samples and the date range
	Metrics     []string // the others, tried for samples when Metric can't be grouped by a dimension

	// mu runs one mf at a time: DuckDB, the usual local warehouse, lets only
	// one process open its file.
	mu sync.Mutex
}

func (e *Engine) Dialect() string { return "metricflow" }

// manifest is the part of semantic_manifest.json Countermark reads.
type manifest struct {
	SemanticModels []struct {
		Name          string `json:"name"`
		PrimaryEntity string `json:"primary_entity"`
		Entities      []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"entities"`
		Dimensions []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Label string `json:"label"`
		} `json:"dimensions"`
	} `json:"semantic_models"`
	Metrics []struct {
		Name        string `json:"name"`
		Label       string `json:"label"`
		Description string `json:"description"`
		Type        string `json:"type"`
	} `json:"metrics"`
}

// ManifestPath is where dbt parse writes the semantic manifest.
func ManifestPath(dir string) string { return filepath.Join(dir, "target", "semantic_manifest.json") }

// ReadManifest reads the project's metrics and categorical dimensions into a
// catalog, with no dates yet: DateRange fills those in.
func ReadManifest(dir string, fiscalStart int) (*model.Catalog, error) {
	b, err := os.ReadFile(ManifestPath(dir))
	if err != nil {
		return nil, fmt.Errorf("can't read %s: %w. Run dbt parse in the project first", filepath.ToSlash(ManifestPath(dir)), err)
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("can't read %s: %w", filepath.ToSlash(ManifestPath(dir)), err)
	}
	cat := &model.Catalog{Name: filepath.Base(absDir(dir))}
	seen := map[string]bool{}
	for _, sm := range m.SemanticModels {
		entity := sm.PrimaryEntity
		if entity == "" {
			for _, e := range sm.Entities {
				if e.Type == "primary" || e.Type == "natural" || e.Type == "unique" {
					entity = e.Name
					break
				}
			}
		}
		if entity == "" {
			continue
		}
		for _, d := range sm.Dimensions {
			if d.Type != "categorical" {
				continue
			}
			name := entity + "__" + d.Name
			if seen[name] {
				continue
			}
			seen[name] = true
			noun := strings.ToLower(d.Label)
			if noun == "" {
				noun = strings.ReplaceAll(d.Name, "_", " ")
			}
			cat.Dimensions = append(cat.Dimensions, model.Dimension{Table: Table, Column: name, Noun: noun, Plural: pluralOf(noun)})
		}
	}
	sort.Slice(cat.Dimensions, func(i, j int) bool { return cat.Dimensions[i].Column < cat.Dimensions[j].Column })
	for _, mt := range m.Metrics {
		if mt.Type == "cumulative" {
			continue // a running total has no one right answer for a year
		}
		name := mt.Name
		cat.Measures = append(cat.Measures, model.Measure{Name: name, Table: Table, Unit: unitOf(name, mt.Type),
			Description: mt.Description, Spoken: spoken(name, mt.Label)})
	}
	if len(cat.Measures) == 0 {
		return nil, fmt.Errorf("%s has no metrics", filepath.ToSlash(ManifestPath(dir)))
	}
	cal := &model.Calendar{Table: Table, DateColumn: "metric_time", Year: YearField, Quarter: QuarterField, Month: MonthField,
		QuarterFormat: "%d", MonthFormat: "2006-01"}
	if fiscalStart > 1 {
		cal.FiscalYear, cal.FiscalQtr, cal.FiscalStart = FiscalYearField, FiscalQtrField, fiscalStart
		cal.FiscalYearFormat, cal.FiscalQtrFormat = "%d", "%d"
	}
	cat.Calendar = cal
	return cat, nil
}

var unitNote = regexp.MustCompile(`\s*\([^)]*\)`)

// spoken is how questions name a metric: its label, as a person says it,
// with notes like "(USD)" left out, or its name when it has no label.
// "Revenue (USD)" is "revenue" and "Cancellations in Mexico" keeps "Mexico".
// A label that is just the singular of the name, like "New Customer" for
// new_customers, gives way to the name.
func spoken(name, label string) string {
	fromName := strings.ReplaceAll(name, "_", " ")
	l := strings.Join(strings.Fields(unitNote.ReplaceAllString(label, "")), " ")
	if l == "" {
		return fromName
	}
	words := strings.Fields(l)
	for i, w := range words {
		if i > 0 && (strings.EqualFold(words[i-1], "in") || strings.EqualFold(words[i-1], "for")) {
			continue // a place or name after "in" or "for" keeps its capital
		}
		if len(w) > 1 && strings.ToUpper(w[:1]) == w[:1] && strings.ToLower(w[1:]) == w[1:] {
			words[i] = strings.ToLower(w)
		}
	}
	l = strings.Join(words, " ")
	if strings.EqualFold(l+"s", fromName) {
		return fromName
	}
	return l
}

// pluralOf is the plural of a dimension's noun, for "the top 3 customer
// countries", so questions never show a name like customer__customer_country.
func pluralOf(noun string) string {
	switch {
	case strings.HasSuffix(noun, "s"):
		return noun
	case strings.HasSuffix(noun, "y") && !strings.ContainsAny(noun[max(0, len(noun)-2):len(noun)-1], "aeiou"):
		return noun[:len(noun)-1] + "ies"
	}
	return noun + "s"
}

func absDir(d string) string {
	if a, err := filepath.Abs(d); err == nil {
		return a
	}
	return d
}

var (
	pctWords   = regexp.MustCompile(`(^|_)(pct|percent|percentage|rate|ratio|margin|share)($|_)`)
	moneyWords = regexp.MustCompile(`(^|_)(revenue|amount|cost|costs|price|sales|profit|spend|value|income|aov|usd|eur|gbp)($|_)`)
	countWords = regexp.MustCompile(`(^|_)(count|orders|customers|users|units|quantity|qty|items|visits|sessions|transactions)($|_)`)
)

func unitOf(name, typ string) model.Unit {
	n := strings.ToLower(name)
	switch {
	case pctWords.MatchString(n) || (typ == "ratio" && !moneyWords.MatchString(n)):
		return model.UnitPercent
	case moneyWords.MatchString(n):
		return model.UnitCurrency
	case countWords.MatchString(n):
		return model.UnitCount
	}
	return model.UnitNumber
}

// Compile writes the mf query command lines for q, one per line.
func (e *Engine) Compile(q model.Query) (string, error) {
	if q.Table != "" || q.Measure == "" {
		return "", errors.New("dbt metrics answer questions about a metric, not a table")
	}
	where, rng, err := e.filters(q.Filters, "")
	if err != nil {
		return "", err
	}
	line := func(extra []string, r *span) string {
		args := []string{"query", "--metrics", q.Measure}
		w := append([]string{}, where...)
		if r != nil {
			w = append(w, r.where()...)
		}
		if len(w) > 0 {
			args = append(args, "--where", strings.Join(w, " AND "))
		}
		return e.Command + " " + quoteArgs(append(args, extra...))
	}
	switch {
	case q.Top != nil:
		t, col, ok := model.ParseRef(q.Top.By)
		if !ok || t != Table {
			return "", fmt.Errorf("can't group by %q", q.Top.By)
		}
		return line([]string{"--group-by", col, "--order", "-" + q.Measure, "--limit", strconv.Itoa(q.Top.N)}, rng), nil
	case q.Change != nil:
		_, from, err := e.filters(map[string]string{q.Change.On: q.Change.From}, "")
		if err != nil {
			return "", err
		}
		_, to, err := e.filters(map[string]string{q.Change.On: q.Change.To}, "")
		if err != nil {
			return "", err
		}
		if from == nil || to == nil {
			return "", fmt.Errorf("a change needs a period, not %s", q.Change.On)
		}
		return line(nil, rng.and(to)) + "\n" + line(nil, rng.and(from)), nil
	}
	return line(nil, rng), nil
}

// span is a range of days, [From, To).
type span struct{ From, To time.Time }

func (s *span) and(o *span) *span {
	if s == nil {
		return o
	}
	if o == nil {
		return s
	}
	r := *s
	if o.From.After(r.From) {
		r.From = o.From
	}
	if o.To.Before(r.To) {
		r.To = o.To
	}
	return &r
}

func (s *span) where() []string {
	d := "{{ TimeDimension('metric_time', 'day') }}"
	return []string{d + " >= '" + s.From.Format("2006-01-02") + "'", d + " < '" + s.To.Format("2006-01-02") + "'"}
}

// filters turns filters into where conditions on dimensions and one range
// of days for the calendar fields.
func (e *Engine) filters(f map[string]string, _ string) ([]string, *span, error) {
	var where []string
	var year, qtr, fy, fq int
	var month string
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	num := func(col, v string) (int, error) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("%s needs a number, not %q", col, v)
		}
		return n, nil
	}
	for _, k := range keys {
		v := f[k]
		t, col, ok := model.ParseRef(k)
		if !ok || t != Table {
			return nil, nil, fmt.Errorf("filter %s isn't a dbt dimension", k)
		}
		var err error
		switch col {
		case YearField:
			year, err = num(col, v)
		case QuarterField:
			qtr, err = num(col, v)
		case MonthField:
			month = v
		case FiscalYearField:
			fy, err = num(col, v)
		case FiscalQtrField:
			fq, err = num(col, v)
		default:
			where = append(where, "{{ Dimension('"+col+"') }} = '"+strings.ReplaceAll(v, "'", "''")+"'")
		}
		if err != nil {
			return nil, nil, err
		}
	}
	var r *span
	date := func(y, m int) time.Time {
		return time.Date(y, time.Month(1), 1, 0, 0, 0, 0, time.UTC).AddDate(0, m-1, 0)
	}
	switch {
	case month != "":
		t, err := time.Parse("2006-01", month)
		if err != nil {
			return nil, nil, fmt.Errorf("month needs the form 2006-01, not %q", month)
		}
		r = &span{t, t.AddDate(0, 1, 0)}
	case year != 0 && qtr != 0:
		s := date(year, 3*(qtr-1)+1)
		r = &span{s, s.AddDate(0, 3, 0)}
	case year != 0:
		r = &span{date(year, 1), date(year+1, 1)}
	case fy != 0:
		if e.FiscalStart < 2 {
			return nil, nil, errors.New("a fiscal period needs fiscal_start under engine.dbt")
		}
		// Fiscal year N ends in calendar year N.
		s := date(fy-1, e.FiscalStart)
		if fq != 0 {
			s = s.AddDate(0, 3*(fq-1), 0)
			r = &span{s, s.AddDate(0, 3, 0)}
		} else {
			r = &span{s, s.AddDate(1, 0, 0)}
		}
	case qtr != 0 || fq != 0:
		return nil, nil, errors.New("a quarter needs a year")
	}
	return where, r, nil
}

// Execute runs the command lines. One line gives its table; two give the
// change from the second to the first, as a fraction.
func (e *Engine) Execute(ctx context.Context, text string) (*model.ResultTable, error) {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) == 0 || len(lines) > 2 {
		return nil, errors.New("expected one or two mf query lines")
	}
	var tables []*model.ResultTable
	for _, l := range lines {
		args, err := splitArgs(strings.TrimSpace(l))
		if err != nil {
			return nil, err
		}
		if len(args) < 2 || args[1] != "query" {
			return nil, fmt.Errorf("only mf query runs, not %q", l)
		}
		t, err := e.query(ctx, args[1:])
		if err != nil {
			return nil, err
		}
		tables = append(tables, t)
	}
	if len(tables) == 1 {
		return tables[0], nil
	}
	to, ok1 := single(tables[0])
	from, ok2 := single(tables[1])
	if !ok1 || !ok2 || from == 0 {
		return &model.ResultTable{Columns: []string{"v"}}, nil
	}
	v := (to - from) / from
	return &model.ResultTable{Columns: []string{"v"}, Rows: [][]model.Value{{{Num: &v}}}}, nil
}

func single(t *model.ResultTable) (float64, bool) {
	if t == nil || len(t.Rows) != 1 || len(t.Rows[0]) == 0 {
		return 0, false
	}
	c := t.Rows[0][len(t.Rows[0])-1]
	if c.Num == nil {
		return 0, false
	}
	return *c.Num, true
}

// query runs mf with args (starting with "query"), writing CSV to a temp file.
// --quiet also keeps mf's spinner off, which fails on some Windows consoles.
func (e *Engine) query(ctx context.Context, args []string) (*model.ResultTable, error) {
	f, err := os.CreateTemp("", "countermark-mf-*.csv")
	if err != nil {
		return nil, err
	}
	path := f.Name()
	_ = f.Close()
	defer os.Remove(path)
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.Run(ctx, e.Dir, e.Command, append(args, "--csv", path, "--quiet")...); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return readCSV(b)
}

func readCSV(b []byte) (*model.ResultTable, error) {
	// mf on Windows ends lines with \r\r\n.
	b = bytes.ReplaceAll(b, []byte("\r"), nil)
	r := csv.NewReader(bytes.NewReader(b))
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("can't read mf's CSV: %w", err)
	}
	t := &model.ResultTable{}
	if len(rows) == 0 {
		return t, nil
	}
	t.Columns = rows[0]
	for _, row := range rows[1:] {
		var out []model.Value
		for _, c := range row {
			if n, err := strconv.ParseFloat(strings.TrimSpace(c), 64); err == nil {
				out = append(out, model.Value{Num: &n})
			} else {
				out = append(out, model.Value{Text: c})
			}
		}
		t.Rows = append(t.Rows, out)
	}
	return t, nil
}

// SampleValues lists up to n values of a dimension, biggest first by a
// metric that can be grouped by it: the engine's metric, or the next one that
// works.
func (e *Engine) SampleValues(ctx context.Context, dim model.Dimension, n int) ([]string, error) {
	metrics := append([]string{e.Metric}, e.Metrics...)
	var first error
	for i, m := range metrics {
		if m == "" || (i > 0 && m == e.Metric) {
			continue
		}
		t, err := e.query(ctx, []string{"query", "--metrics", m, "--group-by", dim.Column, "--order", "-" + m, "--limit", strconv.Itoa(n)})
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		col := colIndex(t, dim.Column)
		var out []string
		for _, row := range t.Rows {
			if col < len(row) {
				v := row[col]
				if v.Text != "" {
					out = append(out, v.Text)
				} else if v.Num != nil {
					out = append(out, model.FormatPlain(*v.Num))
				}
			}
		}
		return out, nil
	}
	if first == nil {
		first = errors.New("no metric to group by")
	}
	return nil, fmt.Errorf("no metric groups by %s: %w", dim.Column, first)
}

func colIndex(t *model.ResultTable, name string) int {
	for i, c := range t.Columns {
		if strings.EqualFold(c, name) {
			return i
		}
	}
	return 0
}

// DateRange finds the first and last days with data for the engine's metric.
func (e *Engine) DateRange(ctx context.Context) (time.Time, time.Time, error) {
	get := func(order string) (time.Time, error) {
		t, err := e.query(ctx, []string{"query", "--metrics", e.Metric, "--group-by", dayField, "--order", order, "--limit", "1"})
		if err != nil {
			return time.Time{}, err
		}
		if len(t.Rows) == 0 {
			return time.Time{}, errors.New("no dates")
		}
		return parseDay(t.Rows[0][colIndex(t, dayField)].Text)
	}
	first, err := get(dayField)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	last, err := get("-" + dayField)
	return first, last, err
}

func parseDay(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, l := range []string{"2006-01-02", "2006-01-02 15:04:05", "2006-01-02T15:04:05", time.RFC3339Nano} {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("not a date: %q", s)
}

// quoteArgs writes args so splitArgs reads them back, and a shell reads them the same.
func quoteArgs(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if a != "" && !strings.ContainsAny(a, " '\"\\{}$`") {
			out[i] = a
			continue
		}
		out[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(a) + `"`
	}
	return strings.Join(out, " ")
}

func splitArgs(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	in, esc, have := false, false, false
	for _, r := range s {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && in:
			esc = true
		case r == '"':
			in = !in
			have = true
		case r == ' ' && !in:
			if have || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if in {
		return nil, errors.New("unclosed quote in mf command line")
	}
	if have || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out, nil
}
