// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package gen writes test questions from sources of truth and gets their
// expected answers from a query engine. It's deterministic: the same inputs
// and seed give the same tests. No language model is involved.
package gen

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/countermark-dev/countermark/internal/model"
)

// Kinds of generated question.
const (
	KindSingle   = "single"
	KindFiltered = "filtered"
	KindChange   = "change"
	KindTop      = "top"
	KindFiscal   = "fiscal"
	KindRelative = "relative"
	KindExample  = "example"
	KindFile     = "file"
	KindTable    = "table"
)

// DefaultMix is the share of each kind when no plan is given.
var DefaultMix = []struct {
	Kind  string
	Share float64
}{
	{KindFiltered, 0.40}, {KindFiscal, 0.20}, {KindSingle, 0.10}, {KindChange, 0.10}, {KindTop, 0.10}, {KindRelative, 0.10},
}

// PlanFor splits max tests over the kinds of question.
func PlanFor(max int, hasFiscal bool) map[string]int {
	plan := map[string]int{}
	left := max
	for i, k := range DefaultMix {
		share := k.Share
		if k.Kind == KindFiscal && !hasFiscal {
			continue
		}
		n := int(float64(max) * share)
		if !hasFiscal && k.Kind == KindFiltered {
			n += int(float64(max) * 0.20)
		}
		if i == len(DefaultMix)-1 {
			n = left
		}
		if n > left {
			n = left
		}
		plan[k.Kind] = n
		left -= n
	}
	if left > 0 {
		plan[KindFiltered] += left
	}
	return plan
}

// candidate is a question before it has an ID or an answer.
type candidate struct {
	kind    string
	measure model.Measure
	query   model.Query
	period  period
	filter  *filterPhrase
	top     int
	dimPl   string
	from    string
	alts    []model.Alternate
	rel     *model.Relative
}

type period struct {
	long  string // "in 2025", or "in calendar year 2025" when there's a fiscal calendar
	short string // "2025"
	bare  string // "in 2025": kept as one phrasing, to see how the agent reads a bare year
}

type filterPhrase struct {
	value string
	long  string // "for Bikes", "in Canada"
}

// ModelQuestions writes questions from a semantic model.
// taken holds query keys already covered by other sources; they're skipped.
func ModelQuestions(cat *model.Catalog, source string, opt model.GenOptions, taken map[string]bool) []model.Test {
	plan := opt.Plan
	if len(plan) == 0 {
		plan = PlanFor(opt.Max, hasFiscal(cat.Calendar))
	}
	var out []model.Test
	if len(opt.History) > 0 {
		// Questions from history come first and take their place in the
		// plan; the usual questions fill the rest, so coverage stays wide.
		out = historyTests(cat, source, opt, taken)
		plan = lessPlan(plan, out)
	}
	for _, kind := range []string{KindFiltered, KindFiscal, KindSingle, KindChange, KindTop, KindRelative} {
		n := plan[kind]
		if n <= 0 {
			continue
		}
		cands := candidates(cat, kind, opt)
		if kind != KindRelative {
			r := rand.New(rand.NewPCG(uint64(opt.Seed), uint64(len(kind))*0x9e3779b97f4a7c15))
			r.Shuffle(len(cands), func(i, j int) { cands[i], cands[j] = cands[j], cands[i] })
		}
		for _, c := range cands {
			if n == 0 {
				break
			}
			key := c.query.Key()
			if taken[key] {
				continue
			}
			taken[key] = true
			out = append(out, c.test(source, opt.Phrasings))
			n--
		}
	}
	return out
}

func candidates(cat *model.Catalog, kind string, opt model.GenOptions) []candidate {
	cal := cat.Calendar
	if cal == nil {
		return nil
	}
	yearRef := cal.Table + "[" + cal.Year + "]"
	years := fullYears(cal)
	yearPeriod := func(y string) period {
		if hasFiscal(cal) {
			return period{long: "in calendar year " + y, short: y, bare: "in " + y}
		}
		return period{long: "in " + y, short: y, bare: "in " + y}
	}
	// The periods to ask about: every full year, or with less than a year
	// of data, every full month.
	type slot struct {
		p    period
		f    map[string]string
		year string // set for a year
	}
	var slots []slot
	for _, y := range years {
		slots = append(slots, slot{p: yearPeriod(y), f: map[string]string{yearRef: y}, year: y})
	}
	if len(slots) == 0 {
		for _, start := range fullMonths(cal) {
			f, ok := periodFilters(cal, PeriodMonth, start)
			if !ok {
				break
			}
			label := PeriodLabel(PeriodMonth, start)
			slots = append(slots, slot{p: period{long: "in " + label, short: label, bare: "in " + label}, f: f})
		}
	}
	with := func(s slot, extra map[string]string) map[string]string {
		f := map[string]string{}
		for k, v := range s.f {
			f[k] = v
		}
		for k, v := range extra {
			f[k] = v
		}
		return f
	}
	alts := func(s slot, q model.Query) []model.Alternate {
		if s.year == "" {
			return nil
		}
		return yearAlternate(cal, q, s.year)
	}
	var out []candidate
	switch kind {
	case KindSingle:
		for _, m := range cat.Measures {
			for _, s := range slots {
				q := model.Query{Measure: m.Name, Filters: with(s, nil)}
				out = append(out, candidate{kind: kind, measure: m, period: s.p, query: q, alts: alts(s, q)})
			}
		}
	case KindFiltered:
		for _, m := range cat.Measures {
			for _, d := range cat.Dimensions {
				if doublesPlace(m, d) {
					continue // "cancellations in Mexico in NA" names two places
				}
				vals := opt.Values[d.Ref()]
				for _, v := range vals {
					f := filterPhrase{value: v, long: filterFor(d, v)}
					if yes, ok := twoValues(vals); ok {
						f = twoValueFilter(d, yes, v)
					}
					for _, s := range slots {
						q := model.Query{Measure: m.Name, Filters: with(s, map[string]string{d.Ref(): v})}
						ff := f
						out = append(out, candidate{kind: kind, measure: m, period: s.p,
							filter: &ff, query: q, alts: alts(s, q)})
					}
				}
			}
		}
	case KindChange:
		for _, m := range cat.Measures {
			if m.Unit != model.UnitCurrency && m.Unit != model.UnitCount {
				continue
			}
			for i := 1; i < len(years); i++ {
				out = append(out, candidate{kind: kind, measure: m, period: yearPeriod(years[i]), from: years[i-1],
					query: model.Query{Measure: m.Name, Change: &model.Change{On: yearRef, From: years[i-1], To: years[i]}},
					alts:  append(changeAlternate(m, yearRef, years[i-1], years[i]), fiscalChangeAlternate(cal, m.Name, years[i-1], years[i])...)})
			}
		}
	case KindTop:
		for _, m := range cat.Measures {
			for _, d := range cat.Dimensions {
				if len(opt.Values[d.Ref()]) < 4 || doublesPlace(m, d) {
					continue
				}
				for _, s := range slots {
					out = append(out, candidate{kind: kind, measure: m, period: s.p, top: 3, dimPl: plural(d),
						query: model.Query{Measure: m.Name, Filters: with(s, nil), Top: &model.Top{By: d.Ref(), N: 3}}})
				}
			}
		}
	case KindFiscal:
		if cal.HasRetail() {
			return retailCandidates(cat)
		}
		if !cal.HasFiscal() {
			return nil
		}
		fyRef := cal.Table + "[" + cal.FiscalYear + "]"
		fqRef := cal.Table + "[" + cal.FiscalQtr + "]"
		for _, m := range cat.Measures {
			for _, fy := range fullFiscalYears(cal) {
				for q := 1; q <= 4; q++ {
					p := period{long: fmt.Sprintf("in Q%d of fiscal %d", q, fy), short: fmt.Sprintf("fiscal Q%d %d", q, fy)}
					out = append(out, candidate{kind: kind, measure: m, period: p,
						query: model.Query{Measure: m.Name, Filters: map[string]string{fyRef: cal.FiscalYearValue(fy), fqRef: cal.FiscalQtrValue(q)}},
						alts:  fiscalAlternate(cal, m.Name, fy, q)})
				}
			}
		}
	case KindRelative:
		now := opt.Now
		if now.IsZero() {
			now = time.Now().UTC()
		}
		asOf := now.UTC().Format("2006-01-02")
		for _, m := range cat.Measures {
			for _, r := range []struct{ unit, words string }{{PeriodQuarter, "last quarter"}, {PeriodMonth, "last month"}} {
				start := PeriodStart(r.unit, now, -1)
				if r.unit == PeriodMonth && start.Before(cal.First) {
					continue
				}
				f, ok := periodFilters(cal, r.unit, start)
				if !ok {
					continue
				}
				calCopy := *cal
				out = append(out, candidate{kind: kind, measure: m, period: period{long: r.words, short: r.words, bare: r.words},
					query: model.Query{Measure: m.Name, Filters: f},
					alts:  relativeAlternates(cal, m.Name, r.unit, start),
					rel:   &model.Relative{Unit: r.unit, Offset: -1, Period: PeriodKey(r.unit, start), AsOf: asOf, Calendar: &calCopy}})
			}
		}
	}
	return out
}

// hasFiscal reports whether a calendar has fiscal years: from a start
// month, or from a retail calendar table.
func hasFiscal(c *model.Calendar) bool { return c.HasFiscal() || c.HasRetail() }

// retailCandidates are the questions about a retail calendar's fiscal
// quarters, periods and 53rd weeks, named the way retail does: "Q1 of
// fiscal 2025", "fiscal period 3 of FY2025", "the 53rd week of fiscal
// 2024". Each one is for a span with data from its first day to its last.
func retailCandidates(cat *model.Catalog) []candidate {
	cal := cat.Calendar
	rc := cal.Retail
	first, last := dayOf(cal.First), dayOf(cal.Last)
	inData := func(s, e time.Time) bool { return !s.Before(first) && !e.After(last) }
	ref := func(f string) string { return cal.Table + "[" + f + "]" }
	var out []candidate
	for _, m := range cat.Measures {
		for _, y := range rc.Years {
			fy := strconv.Itoa(y.Year)
			if cal.FiscalQtr != "" {
				for q := 1; q <= 4; q++ {
					var ps []model.RetailPeriod
					for _, p := range y.Periods {
						if p.Quarter == q {
							ps = append(ps, p)
						}
					}
					if len(ps) == 0 || !inData(ps[0].Start, ps[len(ps)-1].End) {
						continue
					}
					right := fmt.Sprintf("fiscal Q%d %d", q, y.Year)
					out = append(out, candidate{kind: KindFiscal, measure: m,
						period: period{long: fmt.Sprintf("in Q%d of fiscal %d", q, y.Year), short: right},
						query:  model.Query{Measure: m.Name, Filters: map[string]string{ref(cal.FiscalYear): fy, ref(cal.FiscalQtr): strconv.Itoa(q)}},
						alts:   monthsAlternate(cal, m.Name, ps, right)})
				}
			}
			if cal.FiscalPeriod != "" {
				for _, p := range y.Periods {
					if !inData(p.Start, p.End) {
						continue
					}
					right := fmt.Sprintf("fiscal period %d of FY%d", p.Number, y.Year)
					out = append(out, candidate{kind: KindFiscal, measure: m,
						period: period{long: "in " + right, short: fmt.Sprintf("FY%d period %d", y.Year, p.Number)},
						query:  model.Query{Measure: m.Name, Filters: map[string]string{ref(cal.FiscalYear): fy, ref(cal.FiscalPeriod): strconv.Itoa(p.Number)}},
						alts:   monthsAlternate(cal, m.Name, []model.RetailPeriod{p}, right)})
				}
			}
			if cal.FiscalWeek != "" && y.Weeks == 53 && inData(y.End.AddDate(0, 0, -6), y.End) {
				out = append(out, candidate{kind: KindFiscal, measure: m,
					period: period{long: fmt.Sprintf("in the 53rd week of fiscal %d", y.Year), short: fmt.Sprintf("week 53 of fiscal %d", y.Year)},
					query:  model.Query{Measure: m.Name, Filters: map[string]string{ref(cal.FiscalYear): fy, ref(cal.FiscalWeek): "53"}}})
			}
		}
	}
	return out
}

func dayOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// fullYears lists calendar years with data for every month.
func fullYears(c *model.Calendar) []string {
	var out []string
	for y := c.First.Year(); y <= c.Last.Year(); y++ {
		start := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
		end := time.Date(y, 12, 1, 0, 0, 0, 0, time.UTC)
		if !start.Before(monthStart(c.First)) && !end.After(monthStart(c.Last)) {
			out = append(out, strconv.Itoa(y))
		}
	}
	return out
}

// fullMonths lists the months with data from their first day to their last.
func fullMonths(c *model.Calendar) []time.Time {
	var out []time.Time
	first := monthStart(c.First)
	if !first.Equal(c.First.UTC().Truncate(24 * time.Hour)) {
		first = first.AddDate(0, 1, 0)
	}
	for m := first; !m.AddDate(0, 1, -1).After(c.Last.UTC()); m = m.AddDate(0, 1, 0) {
		out = append(out, m)
	}
	return out
}

// fullFiscalYears lists fiscal years (named by the year they end in) with data for every month.
func fullFiscalYears(c *model.Calendar) []int {
	var out []int
	for fy := c.First.Year(); fy <= c.Last.Year()+1; fy++ {
		start := time.Date(fy-1, time.Month(c.FiscalStart), 1, 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 11, 0)
		if !start.Before(monthStart(c.First)) && !end.After(monthStart(c.Last)) {
			out = append(out, fy)
		}
	}
	return out
}

func monthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func prepFor(d model.Dimension) string {
	n := strings.ToLower(d.Column + " " + d.Noun)
	for _, w := range []string{"country", "region", "city", "state", "market", "territory", "store", "location"} {
		if strings.Contains(n, w) {
			return "in"
		}
	}
	return "for"
}

// isPlace reports whether a dimension names places, so its filter reads "in".
func isPlace(d model.Dimension) bool { return prepFor(d) == "in" }

// doublesPlace reports whether a measure already names a place ("cancellations
// in Mexico") and the dimension is a place too, so a question would name two.
func doublesPlace(m model.Measure, d model.Dimension) bool {
	return isPlace(d) && strings.Contains(" "+Spoken(m)+" ", " in ")
}

// twoValues reports whether a text dimension has just two values, one the
// other with "Not", "Non" or "No" in front: "Quick Buy" and "Not Quick Buy".
// It returns the plain one.
func twoValues(vals []string) (string, bool) {
	if len(vals) != 2 {
		return "", false
	}
	for _, pair := range [][2]string{{vals[0], vals[1]}, {vals[1], vals[0]}} {
		yes, no := strings.TrimSpace(pair[0]), strings.ToLower(strings.TrimSpace(pair[1]))
		for _, pre := range []string{"not ", "non-", "non ", "no "} {
			if yes != "" && no == pre+strings.ToLower(yes) {
				return yes, true
			}
		}
	}
	return "", false
}

// twoValueFilter words a filter on a two-value dimension the way people say
// it: "for Quick Buy transactions", "for transactions that weren't Quick Buy".
func twoValueFilter(d model.Dimension, yes, v string) filterPhrase {
	things := thingsOf(d, yes)
	v = strings.TrimSpace(v)
	if strings.EqualFold(v, yes) {
		return filterPhrase{value: yes, long: "for " + yes + " " + things}
	}
	// "Non-Member" reads well in front of a noun: "for Non-Member customers".
	// "Not Quick Buy" doesn't: "for transactions that weren't Quick Buy".
	if l := strings.ToLower(v); strings.HasPrefix(l, "non-") || strings.HasPrefix(l, "non ") {
		return filterPhrase{value: "non-" + yes, long: "for " + v + " " + things}
	}
	return filterPhrase{value: "non-" + yes, long: "for " + things + " that weren't " + yes}
}

// labelWords name a kind of label, not a thing: "customer type" describes
// customers, so its plural thing is "customers".
var labelWords = map[string]bool{"type": true, "types": true, "status": true, "kind": true, "group": true, "segment": true, "flag": true, "category": true}

// labelNouns are dimensions whose values are names of a kind, not things on
// their own: "Partner" is a channel, so the filter reads "for the Partner
// channel", not "for Partner".
var labelNouns = []string{"channel", "segment", "tier", "plan", "method", "platform", "source"}

func filterFor(d model.Dimension, v string) string {
	noun := strings.ToLower(strings.TrimSpace(d.Noun))
	for _, w := range labelNouns {
		if noun == w || strings.HasSuffix(noun, " "+w) {
			return "for the " + v + " " + noun
		}
	}
	return prepFor(d) + " " + withArticle(v)
}

// thingsOf names what a dimension describes, in the plural: the noun without
// the value's words ("quick buy transaction" less "Quick Buy" is
// "transactions"), else the table's name.
func thingsOf(d model.Dimension, yes string) string {
	drop := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(yes)) {
		drop[w] = true
	}
	var left []string
	words := strings.Fields(strings.ToLower(strings.NewReplacer("_", " ", "-", " ").Replace(d.Noun)))
	for len(words) > 1 && labelWords[words[len(words)-1]] {
		words = words[:len(words)-1]
	}
	for _, w := range words {
		if !drop[w] {
			left = append(left, w)
		}
	}
	n := strings.Join(left, " ")
	if n == "" {
		n = strings.ToLower(strings.TrimSpace(d.Table))
	}
	if n == "" || n == "dbt" {
		return "rows"
	}
	return pluralNoun(n)
}

func pluralNoun(n string) string {
	switch {
	case strings.HasSuffix(n, "s"):
		return n
	case strings.HasSuffix(n, "y") && !strings.HasSuffix(n, "ay") && !strings.HasSuffix(n, "ey") && !strings.HasSuffix(n, "oy"):
		return n[:len(n)-1] + "ies"
	}
	return n + "s"
}

func plural(d model.Dimension) string {
	if d.Plural != "" {
		return d.Plural
	}
	n := strings.ToLower(d.Column)
	switch {
	case strings.HasSuffix(n, "y"):
		return n[:len(n)-1] + "ies"
	case strings.HasSuffix(n, "s"):
		return n
	}
	return n + "s"
}

// Spoken is how people say a measure in a question: "Avg Order Value" is "average order value".
func Spoken(m model.Measure) string {
	if m.Spoken != "" {
		return m.Spoken
	}
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(m.Name), "%"))
	words := strings.Fields(s)
	for i, w := range words {
		lw := strings.ToLower(w)
		switch lw {
		case "avg":
			lw = "average"
		case "amt":
			lw = "amount"
		case "qty":
			lw = "quantity"
		}
		if isAcronym(w) {
			continue
		}
		words[i] = lw
	}
	return strings.Join(words, " ")
}

func isAcronym(w string) bool {
	if len(w) < 2 {
		return false
	}
	for _, r := range w {
		if !unicode.IsUpper(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func capFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// countPrefix cuts "number of" and the like from a measure's name, so
// "number of orders" counts orders. ok says whether there was one.
func countPrefix(m string) (rest string, ok bool) {
	for _, p := range []string{"total number of ", "number of ", "count of ", "no. of ", "num of "} {
		if r, ok := strings.CutPrefix(strings.ToLower(m), p); ok && r != "" {
			return m[len(p):], true
		}
	}
	return m, false
}

// measureWords is how questions say a measure.
type measureWords struct {
	// name is the measure as said: "number of sales", "total quantity".
	name string
	// count asks with "How many".
	count bool
	// thing is what a count counts: "sales". Empty when neither the
	// measure nor its table says, and the question asks "What was the count".
	thing string
}

// rowWords name rows, not things: a count of them counts the table's rows.
var rowWords = map[string]bool{"count": true, "row": true, "rows": true, "record": true, "records": true, "total": true}

// quantityNames are measures that add up a quantity column. They aren't
// things to count: "What was the total quantity", not "How many quantity".
var quantityNames = map[string]bool{"quantity": true, "quantities": true, "qty": true, "total quantity": true, "sum of quantity": true, "quantity total": true}

// wordsFor says how questions name a measure. A count named Count, Row
// count or Number of rows is asked about by what it counts, the table's
// rows, and number_of_sales by sales.
func wordsFor(m model.Measure) measureWords {
	s := Spoken(m)
	// number_of_sales, as a column name, is said as words.
	sp := strings.ReplaceAll(s, "_", " ")
	if quantityNames[strings.ToLower(sp)] {
		return measureWords{name: "total quantity"}
	}
	w := measureWords{name: s}
	rest, prefixed := countPrefix(sp)
	if prefixed {
		w.name = strings.ToLower(sp[:len(sp)-len(rest)]) + plainWords(rest)
	}
	if m.Unit != model.UnitCount && !prefixed {
		return w
	}
	w.count = true
	thing := lowerWords(s)
	if prefixed {
		thing = plainWords(rest)
	} else if x, ok := strings.CutSuffix(strings.ToLower(sp), " count"); ok && x != "" {
		// "Customer count" counts customers.
		thing = pluralNoun(plainWords(sp[:len(x)]))
	}
	if rowWords[strings.ToLower(thing)] {
		thing = tableThings(m.Table)
	}
	w.thing = thing
	return w
}

// lowerWords puts words in lower case, except acronyms: a name like
// "Orders" is said "orders".
func lowerWords(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		if !isAcronym(w) {
			words[i] = strings.ToLower(w)
		}
	}
	return strings.Join(words, " ")
}

// plainWords says a name in words: underscores become spaces, and words in
// capitals only at the start lose them, so "Sales_CL" is "sales" and
// "Online Sales" is "online sales". Acronyms stay as they are.
func plainWords(s string) string {
	words := strings.Fields(strings.NewReplacer("_", " ").Replace(s))
	// A Log Analytics custom table ends in _CL: it isn't part of the name.
	if len(words) > 1 && words[len(words)-1] == "CL" {
		words = words[:len(words)-1]
	}
	for i, w := range words {
		if !isAcronym(w) {
			words[i] = strings.ToLower(w)
		}
	}
	return strings.Join(words, " ")
}

// tableThings names a table's rows in the plural, by its plain name:
// "Sales" is "sales" and "fact_order_lines" is "order lines". Empty when the
// name doesn't say: a table that only holds measures, say.
func tableThings(table string) string {
	t := strings.Trim(strings.TrimSpace(table), "'\"[]`")
	if i := strings.LastIndex(t, "."); i >= 0 {
		t = strings.Trim(t[i+1:], "'\"[]`")
	}
	if t == "" || strings.HasPrefix(t, "_") || strings.Contains(strings.ToLower(t), "measure") {
		return ""
	}
	var b strings.Builder
	r := []rune(t)
	for i, c := range r {
		if i > 0 && unicode.IsUpper(c) && unicode.IsLower(r[i-1]) {
			b.WriteRune(' ')
		}
		b.WriteRune(c)
	}
	words := strings.Fields(strings.ToLower(plainWords(strings.NewReplacer("-", " ").Replace(b.String()))))
	for len(words) > 1 && (words[0] == "fact" || words[0] == "dim" || words[0] == "tbl" || words[0] == "vw") {
		words = words[1:]
	}
	if len(words) == 0 || (len(words) == 1 && (words[0] == "dbt" || rowWords[words[0]])) {
		return ""
	}
	words[len(words)-1] = pluralNoun(words[len(words)-1])
	return strings.Join(words, " ")
}

// templates per kind: formal, short, casual. %[1]s measure, %[2]s period, %[3]s filter, %[4]s short period, %[5]s filter value.
func (c candidate) phrasings() []string {
	w := wordsFor(c.measure)
	m := w.name
	isCount := w.count
	p, ps, pb := c.period.long, c.period.short, c.period.bare
	if pb == "" {
		pb = p
	}
	switch c.kind {
	case KindSingle, KindFiscal, KindRelative:
		if isCount {
			if thing, ok := strings.CutSuffix(m, " sold"); ok {
				return []string{
					fmt.Sprintf("How many %s did we sell %s?", thing, p),
					fmt.Sprintf("%s %s?", capFirst(m), ps),
					fmt.Sprintf("how many %s %s", m, pb),
				}
			}
			n := w.thing
			if n == "" {
				return []string{
					fmt.Sprintf("What was the count %s?", p),
					fmt.Sprintf("Count %s?", ps),
					fmt.Sprintf("what's the count %s", pb),
				}
			}
			return []string{
				fmt.Sprintf("How many %s did we have %s?", n, p),
				fmt.Sprintf("%s %s?", capFirst(m), ps),
				fmt.Sprintf("how many %s %s", n, pb),
			}
		}
		if isPluralMeasure(m) {
			return []string{
				fmt.Sprintf("What were %s %s?", m, p),
				fmt.Sprintf("%s %s?", capFirst(m), ps),
				fmt.Sprintf("what were our %s %s", m, pb),
			}
		}
		return []string{
			fmt.Sprintf("What was %s %s?", the(m), p),
			fmt.Sprintf("%s %s?", capFirst(m), ps),
			fmt.Sprintf("what's our %s %s", m, pb),
		}
	case KindFiltered:
		f, v := c.filter.long, c.filter.value
		if isCount {
			if thing, ok := strings.CutSuffix(m, " sold"); ok {
				return []string{
					fmt.Sprintf("How many %s did we sell %s %s?", thing, f, p),
					fmt.Sprintf("%s %s %s?", ps, v, m),
					fmt.Sprintf("number of %s %s %s", m, f, pb),
				}
			}
			n := w.thing
			if n == "" {
				return []string{
					fmt.Sprintf("What was the count %s %s?", f, p),
					fmt.Sprintf("%s %s count?", ps, v),
					fmt.Sprintf("what's the count %s %s", f, pb),
				}
			}
			return []string{
				fmt.Sprintf("How many %s were there %s %s?", n, f, p),
				fmt.Sprintf("%s %s %s?", ps, v, m),
				fmt.Sprintf("number of %s %s %s", n, f, pb),
			}
		}
		if isPluralMeasure(m) {
			return []string{
				fmt.Sprintf("What were %s %s %s?", m, f, p),
				fmt.Sprintf("%s %s %s?", ps, v, m),
				fmt.Sprintf("what were %s %s %s", m, f, pb),
			}
		}
		return []string{
			fmt.Sprintf("What was %s %s %s?", the(m), f, p),
			fmt.Sprintf("%s %s %s?", ps, v, m),
			fmt.Sprintf("what's %s %s %s", m, f, pb),
		}
	case KindChange:
		from := c.from
		if strings.HasPrefix(p, "in calendar year ") {
			from = "calendar year " + c.from
		}
		return []string{
			fmt.Sprintf("By what percent did %s change from %s to %s?", changeSubject(w), from, ps),
			fmt.Sprintf("Percent change in %s, %s to %s?", m, c.from, ps),
			fmt.Sprintf("by what percent is %s up or down %s vs %s", changeSubject(w), pb, c.from),
		}
	case KindTop:
		return []string{
			fmt.Sprintf("What were the top %d %s by %s %s?", c.top, c.dimPl, m, p),
			fmt.Sprintf("Top %d %s by %s, %s?", c.top, c.dimPl, m, ps),
			fmt.Sprintf("which %d %s had the highest %s %s", c.top, c.dimPl, m, pb),
		}
	}
	return nil
}

func (c candidate) test(source string, phrasings int) model.Test {
	ph := c.phrasings()
	t := model.Test{
		Grade:    model.GradeA,
		Source:   source,
		Kind:     c.kind,
		Question: ph[0],
		Unit:     c.measure.Unit,
	}
	if phrasings < 1 {
		phrasings = 1
	}
	if phrasings > len(ph) {
		phrasings = len(ph)
	}
	t.Phrasings = append([]string(nil), ph[1:phrasings]...)
	q := c.query
	t.Query = &q
	t.Alternates = c.alts
	t.Relative = c.rel
	switch c.kind {
	case KindChange:
		t.Unit = model.UnitPercent
	case KindTop:
		t.Unit = model.UnitList
	}
	t.SourceHash = Hash(source, q.Key(), c.measure.Expression, ph[0])
	return t
}

// Hash is a short stable fingerprint of what a test was built from.
func Hash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// ExampleTests turns example or verified queries into grade A tests.
func ExampleTests(cat *model.Catalog, source string) []model.Test {
	var out []model.Test
	for _, ex := range cat.Examples {
		out = append(out, model.Test{
			Grade:      model.GradeA,
			Source:     source,
			Kind:       KindExample,
			Question:   ex.Question,
			QueryText:  ex.Text,
			Unit:       ex.Unit,
			Notes:      fmt.Sprintf("example query %d", ex.Number),
			SourceHash: Hash(source, ex.Question, ex.Text),
		})
	}
	return out
}

// TableTests writes simple counts, sums and distinct counts on plain tables (grade C).
func TableTests(cat *model.Catalog, source string, max int) []model.Test {
	var out []model.Test
	add := func(q model.Query, question string, unit model.Unit) {
		if max > 0 && len(out) >= max {
			return
		}
		qq := q
		out = append(out, model.Test{
			Grade: model.GradeC, Source: source, Kind: KindTable, Question: question, Query: &qq, Unit: unit,
			SourceHash: Hash(source, q.Key(), question),
		})
	}
	for _, t := range cat.Tables {
		add(model.Query{Table: t.Name, Agg: model.AggCount}, fmt.Sprintf("How many rows are in the %s table?", t.Name), model.UnitCount)
		for _, c := range t.Columns {
			if c.Key && !strings.EqualFold(c.Name, t.Name+"Key") {
				add(model.Query{Table: t.Name, Agg: model.AggDistinct, Column: c.Name},
					fmt.Sprintf("How many different %s values are in the %s table?", c.Name, t.Name), model.UnitCount)
			}
		}
		for _, c := range t.Columns {
			if c.Numeric {
				add(model.Query{Table: t.Name, Agg: model.AggSum, Column: c.Name},
					fmt.Sprintf("What is the total of %s in the %s table?", c.Name, t.Name), model.UnitNumber)
			}
		}
	}
	return out
}

// SortForFile orders tests for the test file: by ID.
func SortForFile(tests []model.Test) {
	sort.SliceStable(tests, func(i, j int) bool { return tests[i].ID < tests[j].ID })
}

// withArticle adds "the" to names that take it in English: "the United
// Kingdom", "the Netherlands". Other values are left as they are.
func withArticle(v string) string {
	lower := strings.ToLower(v)
	if strings.HasPrefix(lower, "the ") {
		return v
	}
	if strings.HasPrefix(lower, "united ") {
		return "the " + v
	}
	for _, s := range []string{" republic", " kingdom", " islands", " emirates", " states"} {
		if strings.HasSuffix(lower, s) {
			return "the " + v
		}
	}
	switch lower {
	case "netherlands", "philippines", "bahamas", "gambia", "maldives", "seychelles", "uk", "us", "usa", "uae":
		return "the " + v
	}
	return v
}

// massNouns read well without "the": "What was revenue in 2025?".
var massNouns = map[string]bool{"revenue": true, "profit": true, "cost": true, "costs": true, "income": true, "spend": true, "sales": true}

// singularS are words that end in s but name one thing.
var singularS = map[string]bool{"gross": true, "loss": true, "status": true, "bonus": true, "basis": true, "analysis": true,
	"news": true, "series": true, "plus": true, "minus": true, "gas": true, "tax": true, "ratio": true}

// isPluralMeasure reports whether a measure is said in the plural, so it
// takes "were": "What were cancellations in 2025?", "What were sales?".
// "revenue", "the average order value" and "the cancellation rate" are not.
func isPluralMeasure(m string) bool {
	words := strings.Fields(strings.ToLower(m))
	if len(words) == 0 {
		return false
	}
	// "cancellations in Mexico": the noun is the word before "in" or "for".
	last := words[len(words)-1]
	for i, w := range words {
		if (w == "in" || w == "for") && i > 0 {
			last = words[i-1]
			break
		}
	}
	return strings.HasSuffix(last, "s") && !strings.HasSuffix(last, "ss") && !strings.HasSuffix(last, "us") &&
		!strings.HasSuffix(last, "is") && !singularS[last]
}

// the puts "the" before a measure name unless it reads well without:
// "the average order value", but "revenue" and "cancellations".
func the(m string) string {
	if massNouns[strings.ToLower(m)] || strings.HasPrefix(strings.ToLower(m), "the ") || isPluralMeasure(m) {
		return m
	}
	return "the " + m
}

// changeSubject is what changed: "the number of customers", "the average order value".
func changeSubject(w measureWords) string {
	switch {
	case w.count && w.thing == "":
		return "the count"
	case w.count:
		return "the number of " + w.thing
	}
	return the(w.name)
}
