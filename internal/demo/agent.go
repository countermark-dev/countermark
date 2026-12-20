// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/engines/dax"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// Mistake is something the sample agent gets wrong on purpose.
type Mistake string

const (
	NoMistake       Mistake = ""
	WrongMeasure    Mistake = "wrong-measure"    // Sales Amount for revenue
	CalendarQuarter Mistake = "calendar-quarter" // reads fiscal Q3 as July to September
	ShortName       Mistake = "short-name"       // filters "UK", the data says "United Kingdom"
	CountForRate    Mistake = "count-for-rate"   // returns a count of returns, not a rate
	CountRows       Mistake = "count-rows"       // counts order lines, not distinct customers
	DropFilter      Mistake = "drop-filter"      // forgets the product or country filter
	NoNumber        Mistake = "no-number"        // gives no number
)

// hand-written expressions the agent uses instead of the model's measures.
var agentInline = map[string]string{
	"Sales Amount":       "SUM(Sales[SalesAmount])",
	"Return Quantity":    "SUM(Sales[ReturnQuantity])",
	"Customer Key Count": "COUNT(Sales[CustomerKey])",
}

type entry struct {
	id    string
	query model.Query
	unit  model.Unit
	// spoken subject for replies, for example "Bikes" or "Canada".
	subject string
	// variant is 0 for the main question and n for its nth other phrasing.
	variant int
}

// Agent is the sample agent: "SalesAgent", a Fabric data agent over the sample model.
type Agent struct {
	eng   *Engine
	index map[string]entry
	plan  map[string]Mistake
	fixed bool
	// slip is the test whose casual phrasing the agent reads with the
	// wrong measure, so run --phrasings has a phrasing-sensitive question.
	slip    string
	Latency time.Duration // average time per answer; 0 answers at once
}

// AgentName is the sample agent's name.
const AgentName = "SalesAgent"

// NewAgent builds the sample agent for these tests. With fixed set, it makes no mistakes.
func NewAgent(tests []model.Test, plan map[string]Mistake, fixed bool) *Agent {
	a := &Agent{eng: NewEngine(), index: map[string]entry{}, plan: plan, fixed: fixed}
	ex := map[string]Example{}
	for _, e := range Examples() {
		ex[gen.NormQuestion(e.Question)] = e
	}
	fq := map[string]fileQuestion{}
	for _, f := range fileQuestions {
		fq[gen.NormQuestion(f.Question)] = f
	}
	for _, t := range tests {
		var q model.Query
		switch {
		case t.Query != nil:
			q = *t.Query
		case ex[gen.NormQuestion(t.Question)].Text != "":
			q = ex[gen.NormQuestion(t.Question)].Query
		case fq[gen.NormQuestion(t.Question)].Question != "":
			q = fq[gen.NormQuestion(t.Question)].Query
		default:
			continue
		}
		e := entry{id: t.ID, query: q, unit: t.Unit}
		for _, k := range []string{"Product[Category]", "Customer[Country]"} {
			if v := q.Filters[k]; v != "" {
				e.subject = v
			}
		}
		for i, text := range append([]string{t.Question}, t.Phrasings...) {
			v := e
			v.variant = i
			a.index[gen.NormQuestion(text)] = v
		}
		if a.slip == "" && t.Status == model.StatusActive && q.Measure == "Revenue" && q.Top == nil && q.Change == nil && len(t.Phrasings) >= 2 && plan[t.ID] == NoMistake {
			a.slip = t.ID
		}
	}
	return a
}

// Describe says what the sample agent is and where its answers come from.
func (a *Agent) Describe(ctx context.Context) (*model.AgentInfo, error) {
	info := &model.AgentInfo{Kind: "demo", Name: AgentName, Platform: "Fabric data agent", Location: "Northwind Sales (sample)",
		Sources: []string{"Sales semantic model"}}
	for _, e := range Examples() {
		info.Examples = append(info.Examples, e.ExampleQuery)
	}
	return info, nil
}

// Ask answers one question.
func (a *Agent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	e, ok := a.index[gen.NormQuestion(question)]
	if a.Latency > 0 {
		h := fnv.New32a()
		h.Write([]byte(question))
		d := a.Latency/2 + time.Duration(h.Sum32()%1000)*a.Latency/1000
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if !ok {
		return &model.Reply{Text: "I couldn't find anything about that in the Sales model."}, nil
	}
	m := NoMistake
	if !a.fixed {
		m = a.plan[e.id]
		if e.id == a.slip && e.variant == 2 {
			// Asked casually, it takes "revenue" to mean Sales Amount.
			m = WrongMeasure
		}
	}
	return a.answer(e, m)
}

func (a *Agent) answer(e entry, m Mistake) (*model.Reply, error) {
	if m == NoNumber {
		return &model.Reply{Text: noNumberReply(e)}, nil
	}
	q := apply(e.query, m)
	ans, err := a.eng.Evaluate(q)
	if err != nil {
		return nil, err
	}
	text, err := dax.Compile(q, dax.Options{Inline: agentInline})
	if err != nil {
		return nil, err
	}
	r := &model.Reply{Query: text, Dialect: "dax"}
	unit := e.unit
	if m == CountForRate || m == CountRows {
		unit = model.UnitCount
	}
	r.Text = phrase(e, ans, unit)
	return r, nil
}

// apply changes a correct query into the one the agent writes when it makes mistake m.
func apply(q model.Query, m Mistake) model.Query {
	out := q
	out.Filters = map[string]string{}
	for k, v := range q.Filters {
		out.Filters[k] = v
	}
	switch m {
	case WrongMeasure:
		out.Measure = "Sales Amount"
	case CalendarQuarter:
		fy, fq := out.Filters["Date[Fiscal Year]"], out.Filters["Date[Fiscal Quarter]"]
		delete(out.Filters, "Date[Fiscal Year]")
		delete(out.Filters, "Date[Fiscal Quarter]")
		out.Filters["Date[Year]"] = strings.TrimPrefix(fy, "FY")
		out.Filters["Date[Quarter]"] = "Q" + strings.TrimPrefix(fq, "FQ")
	case ShortName:
		if out.Filters["Customer[Country]"] == "United Kingdom" {
			out.Filters["Customer[Country]"] = "UK"
		}
	case CountForRate:
		out.Measure = "Return Quantity"
	case CountRows:
		out.Measure = "Customer Key Count"
	case DropFilter:
		for _, k := range []string{"Product[Category]", "Customer[Country]"} {
			if _, ok := out.Filters[k]; ok {
				delete(out.Filters, k)
				break
			}
		}
	}
	return out
}

func noNumberReply(e entry) string {
	switch {
	case e.query.Top != nil:
		return "I can't rank those from the data I have access to."
	case e.query.Change != nil:
		return "Which year do you want to compare with?"
	default:
		return "I don't have enough information to answer that."
	}
}

// phrase writes the reply the way data agents do: short, sure of itself, rounded when it can be.
func phrase(e entry, ans model.Answer, unit model.Unit) string {
	h := fnv.New32a()
	h.Write([]byte(e.id))
	// Other phrasings get the number written another way: "$1.2M" for
	// "$1,203,457.12". Both are right.
	style := (h.Sum32() + uint32(e.variant)) % 4
	if len(ans.List) > 0 {
		names := ans.List
		if len(names) == 1 {
			return names[0] + "."
		}
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + "."
	}
	if ans.Num == nil {
		return "I don't have enough information to answer that."
	}
	v := *ans.Num
	if e.query.Change != nil {
		pct := v * 100
		if pct >= 0 {
			return fmt.Sprintf("It went up %s%% compared with %s.", trimFloat(pct, 1), e.query.Change.From)
		}
		return fmt.Sprintf("It changed by %s%% compared with %s.", trimFloat(pct, 1), e.query.Change.From)
	}
	num := format(v, unit, style)
	subj := e.subject
	switch {
	case unit == model.UnitCurrency && subj != "" && style == 1:
		return fmt.Sprintf("%s brought in about %s.", subj, num)
	case style == 0:
		return num
	case style == 2:
		return "That comes to " + num + "."
	default:
		return "It was " + num + "."
	}
}

// format rounds a number the way people say it, but never so far that it stops being right.
func format(v float64, unit model.Unit, style uint32) string {
	ok := func(shown float64) bool {
		return math.Abs(shown-v) <= score.DefaultTolerance.Allowed(v, unit)*0.6
	}
	switch unit {
	case model.UnitCurrency:
		if style == 1 || style == 2 {
			for _, d := range []int{1, 2} {
				if math.Abs(v) >= 1e6 {
					s := math.Round(v/1e6*math.Pow10(d)) / math.Pow10(d)
					if ok(s * 1e6) {
						return "$" + strconv.FormatFloat(s, 'f', d, 64) + "M"
					}
				}
			}
		}
		return "$" + commas(v, 2)
	case model.UnitPercent:
		for _, d := range []int{1, 2, 3} {
			s := math.Round(v*100*math.Pow10(d)) / math.Pow10(d)
			if ok(s / 100) {
				return strconv.FormatFloat(s, 'f', d, 64) + "%"
			}
		}
		return strconv.FormatFloat(v*100, 'f', 4, 64) + "%"
	case model.UnitCount:
		return commas(v, 0)
	default:
		return commas(v, 2)
	}
}

func trimFloat(v float64, d int) string {
	return strconv.FormatFloat(math.Round(v*math.Pow10(d))/math.Pow10(d), 'f', d, 64)
}

var commas = model.Commas

// MistakeCounts is how many of each mistake the plan should hold.
type MistakeCounts struct {
	WrongMeasure, CalendarQuarter, ShortName, CountForRate, CountRows, DropFilter, NoNumber int
}

// Plan picks which tests the sample agent gets wrong. It walks tests in ID
// order and only picks a test when the mistake really changes the result, so
// the counts come out exactly the same on every machine.
func Plan(tests []model.Test, want MistakeCounts, headline []model.Grade) map[string]Mistake {
	a := NewAgent(tests, nil, true)
	sorted := append([]model.Test(nil), tests...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	plan := map[string]Mistake{}
	type rule struct {
		m     Mistake
		n     int
		match func(q model.Query) bool
	}
	simple := func(q model.Query) bool { return q.Top == nil && q.Change == nil }
	rules := []rule{
		{CalendarQuarter, want.CalendarQuarter, func(q model.Query) bool { return q.Filters["Date[Fiscal Quarter]"] != "" && simple(q) }},
		{ShortName, want.ShortName, func(q model.Query) bool { return q.Filters["Customer[Country]"] == "United Kingdom" && simple(q) }},
		{CountForRate, want.CountForRate, func(q model.Query) bool { return q.Measure == "Returns Rate" && simple(q) }},
		{CountRows, want.CountRows, func(q model.Query) bool { return q.Measure == "Customers" && simple(q) }},
		{DropFilter, want.DropFilter, func(q model.Query) bool {
			return simple(q) && (q.Filters["Product[Category]"] != "" || q.Filters["Customer[Country]"] != "")
		}},
		{WrongMeasure, want.WrongMeasure, func(q model.Query) bool { return q.Measure == "Revenue" }},
	}
	for _, r := range rules {
		left := r.n
		for _, t := range sorted {
			if left == 0 {
				break
			}
			if !score.InScore(t, headline) || plan[t.ID] != NoMistake {
				continue
			}
			e, ok := a.index[gen.NormQuestion(t.Question)]
			if !ok || !r.match(e.query) {
				continue
			}
			reply, err := a.answer(e, r.m)
			if err != nil {
				continue
			}
			if score.Judge(t, reply, score.DefaultTolerance).Verdict != model.Fail {
				continue
			}
			plan[t.ID] = r.m
			left--
		}
	}
	// No number: rankings first, then comparisons, then anything.
	left := want.NoNumber
	for _, pick := range []func(q model.Query) bool{
		func(q model.Query) bool { return q.Top != nil },
		func(q model.Query) bool { return q.Change != nil },
		func(q model.Query) bool { return true },
	} {
		for _, t := range sorted {
			if left == 0 {
				break
			}
			if !score.InScore(t, headline) || plan[t.ID] != NoMistake {
				continue
			}
			if e, ok := a.index[gen.NormQuestion(t.Question)]; ok && pick(e.query) {
				plan[t.ID] = NoNumber
				left--
			}
		}
	}
	return plan
}
