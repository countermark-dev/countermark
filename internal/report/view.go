// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package report turns a run into an HTML page, Markdown, JSON, JUnit XML and a badge.
package report

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// Input is what a report is made from.
type Input struct {
	Run      *model.Run
	Previous *model.Run // the run before, for "since last run"; may be nil
	Currency string     // currency symbol for money values, like "$"; may be empty
	Sample   bool       // the run used sample data (countermark demo)
	NoCredit bool       // leave out the "Tested with Countermark" link
	// MaxFlipRate is run --min-consistency: the highest flip rate allowed.
	// Nil when there's no such check.
	MaxFlipRate *int
	// FailOnPhrasing is run --fail-on-phrasing: any phrasing-sensitive
	// question fails the run.
	FailOnPhrasing bool
	// FullReplies keeps unclear replies as they are (--debug=full). Off, their
	// numbers and IDs are hidden.
	FullReplies bool
}

// View is a run worked into the shape every format needs.
type View struct {
	Agent     string
	Subtitle  string
	Version   string
	StartedAt time.Time
	Duration  time.Duration
	Sample    bool

	Score     int
	Gate      int
	GatePass  bool
	Counts    model.Counts
	Scored    int
	Tolerance string
	Headline  string // "A and B": the grades in the score

	Delta     *int
	SinceDate string
	Since     *Since

	Causes    []CauseRow
	Weakest   []MeasureRow
	Failures  []Failure
	Conflicts []string
	// Ambiguous lists answers that match another definition of the measure
	// the database also supports. They are not failures and not in the score.
	Ambiguous []AmbiguousRow
	// AmbiguousGate is set when run --fail-on-ambiguous made them fail the run.
	AmbiguousGate bool
	Tests         []TestRow

	// Repeat is how many times each question was asked; 1 for most runs.
	Repeat int
	// Consistency is set only when each question was asked more than once.
	Consistency *Consistency
	// Phrasing is set only when run asked other phrasings (run --phrasings).
	Phrasing *Phrasing
	// Credit shows the "Tested with Countermark" link.
	Credit bool
	// RunID names the saved run; Provenance is what it was made from.
	RunID      string
	Provenance *model.Provenance
	// Proof is one line saying what the run was made from, for the footer.
	Proof string
	// FromHistory counts the tests gen took from query history, and
	// HistoryQueries the queries from history they're based on.
	FromHistory    int
	HistoryQueries int64
}

// HistoryMarker is how every report format marks a test from query history.
const HistoryMarker = "From query history"

// Consistency says how often questions asked more than once got the same
// answer.
type Consistency struct {
	Repeat     int // times each question was asked
	Asked      int // questions in the score that got an answer
	RightEvery int // questions right in every run
	Flipped    int // questions whose runs gave different answers
	FlipRate   int // Flipped as a percent of Asked
	Same       int // 100 minus FlipRate
	Flips      []Flip
	// MaxFlipRate is the highest flip rate allowed, nil for no check, and
	// Passed whether the run kept within it.
	MaxFlipRate *int
	Passed      bool
}

// Phrasing says how often other phrasings of a question got the same
// answer as the question itself.
type Phrasing struct {
	Max       int // most other phrasings asked for each question
	Checked   int // questions in the score whose phrasings were compared
	Sensitive int // questions where another phrasing got a different answer
	Rate      int // phrasing consistency: questions whose phrasings agreed, as a percent of Checked
	Questions []PhrasingRow
	// Gate is set with run --fail-on-phrasing. Passed is false only when
	// Gate is set and a question was phrasing-sensitive.
	Gate   bool
	Passed bool
}

// PhrasingRow is a phrasing-sensitive question: the main question first,
// then each other phrasing, with the answer each got.
type PhrasingRow struct {
	ID       string
	Right    string
	Verdict  string // the main question's verdict
	Phrasing []PhrasingSaid
}

// PhrasingSaid is one way the question was asked and the answer it got.
type PhrasingSaid struct {
	Question string
	Said     string
	// Main marks the question as written in the test; Differs a phrasing
	// whose answer matches none of the main question's.
	Main    bool
	Differs bool
}

// Flip is a question whose runs gave different answers.
type Flip struct {
	ID, Question string
	Answers      []string // each run's answer, in order
}

// Since compares this run with the one before.
type Since struct {
	Fixed, Broken, Unchanged int
	FixedIDs, BrokenIDs      []string
}

// CauseRow is one line of "Why it failed".
type CauseRow struct {
	Key   string
	Text  string // long form for the report
	Short string // terminal form
	Count int
	Width int // bar width in percent of the biggest cause
}

// MeasureRow is one line of "Weakest measures".
type MeasureRow struct {
	Measure string
	Tests   int
	Percent int
	Color   string // green, amber or red
}

// Seg is a piece of a query; Hl marks the part that differs from the right query.
type Seg struct {
	Text string
	Hl   bool
}

// Failure is one failed test, with everything needed to fix it.
type Failure struct {
	ID, Question string
	Grade        string
	SourceLabel  string
	// History is "based on N queries from history" for a test from query
	// history, else empty.
	History       string
	Said          string
	Reply         string
	Right         string
	RightLabel    string
	OffBy         string
	EngineLabel   string
	ExpectedQuery string
	AgentQuery    []Seg
	Cause         string
	Why, Fix      string
	Prompt        string
	// Runs is each run's answer when the question was asked more than once.
	Runs []string
}

// AmbiguousRow is one answer that matches another definition of a measure.
type AmbiguousRow struct {
	ID, Question string
	Said         string
	Right        string
	// Used is the definition the agent's number matches; Supported the one
	// the evidence supports.
	Used, Supported string
}

// TestRow is one line in the full test list.
type TestRow struct {
	ID, Question string
	Grade        string
	Source       string
	Verdict      string // pass, fail, unclear, error, conflict, not-run
	InScore      bool
	Said         string
	Right        string
	Note         string
	// Reply is the agent's reply for an unclear answer, from UnclearReply.
	Reply string
	// Runs is each run's answer when the question was asked more than once.
	Runs []string
	// Agreed is set with Runs: whether every run gave the same answer.
	Agreed *bool
	// Phrasings is the answer each other phrasing got, set only when run
	// asked them; PhrasingSensitive whether any of them differs.
	Phrasings         []PhrasingSaid
	PhrasingSensitive bool
	// History is "based on N queries from history" for a test from query
	// history, else empty; HistoryQueries is N.
	History        string
	HistoryQueries int64
}

// Build works a run into a View.
func Build(in Input) View {
	r := in.Run
	v := View{
		Agent: r.Agent.Name, Version: r.Version, StartedAt: r.StartedAt, Duration: r.Duration, Sample: in.Sample,
		Score: r.Score, Gate: r.Gate, GatePass: (r.Gate == 0 || r.Score >= r.Gate) && r.Counts.Errors == 0, Counts: r.Counts,
		Scored: r.Counts.Scored(), Tolerance: r.Tolerance, Repeat: max(r.Repeat, 1), Credit: !in.NoCredit,
		RunID: r.ID, Provenance: r.Provenance, Proof: proofLine(r),
	}
	var hs []string
	for _, g := range r.Headline {
		hs = append(hs, string(g))
	}
	if len(hs) == 0 {
		hs = []string{"A", "B"}
	}
	v.Headline = hs[0]
	if len(hs) > 1 {
		v.Headline = strings.Join(hs[:len(hs)-1], ", ") + " and " + hs[len(hs)-1]
	}
	var sub []string
	for _, s := range []string{r.Agent.Platform, r.Agent.Location} {
		if s != "" {
			sub = append(sub, s)
		}
	}
	if !r.StartedAt.IsZero() {
		sub = append(sub, r.StartedAt.Format("Jan 2, 2006 15:04"))
	}
	if r.Duration > 0 {
		sub = append(sub, humanDuration(r.Duration))
	}
	if r.Version != "" {
		sub = append(sub, "countermark "+r.Version)
	}
	v.Subtitle = strings.Join(sub, " · ")

	tests := map[string]model.Test{}
	for _, t := range r.Tests {
		tests[t.ID] = t
	}
	results := map[string]model.Result{}
	for _, res := range r.Results {
		results[res.TestID] = res
	}

	if p := in.Previous; p != nil {
		d := r.Score - p.Score
		v.Delta = &d
		v.SinceDate = SinceLabel(p.StartedAt, r.StartedAt)
		v.Since = compare(r, p)
	}

	groups := score.GroupFailures(r.Results)
	biggest := 0
	if len(groups) > 0 {
		biggest = len(groups[0].TestIDs)
	}
	groupOf := map[string]int{}
	for i, g := range groups {
		v.Causes = append(v.Causes, CauseRow{Key: g.Cause.Key, Text: g.Cause.Long(), Short: g.Cause.Short(),
			Count: len(g.TestIDs), Width: score.Percent(len(g.TestIDs), biggest)})
		for _, id := range g.TestIDs {
			groupOf[id] = i
		}
	}

	for _, m := range score.WeakestMeasures(r.Tests, r.Results, r.Headline, 4) {
		v.Weakest = append(v.Weakest, MeasureRow{Measure: m.Measure, Tests: m.Tests, Percent: m.Percent, Color: band(m.Percent)})
	}

	tol, err := score.ParseTolerance(r.Tolerance)
	if err != nil {
		tol = score.DefaultTolerance
	}
	for _, g := range groups {
		for _, id := range g.TestIDs {
			t, res := tests[id], results[id]
			v.Failures = append(v.Failures, failure(t, res, g, tol, in.Currency, in.Run.Agent.Kind))
		}
	}

	v.Conflicts = conflicts(r.Tests, in.Currency)

	if c := score.ConsistencyOf(r.Repeat, r.Tests, r.Results, r.Headline); c != nil {
		v.Consistency = &Consistency{Repeat: c.Repeat, Asked: c.Asked, RightEvery: c.RightEvery,
			Flipped: c.Flipped, FlipRate: c.FlipRate, Same: c.Same, MaxFlipRate: in.MaxFlipRate,
			Passed: in.MaxFlipRate == nil || c.FlipRate <= *in.MaxFlipRate}
		for _, id := range c.FlipIDs {
			t := tests[id]
			v.Consistency.Flips = append(v.Consistency.Flips, Flip{ID: id, Question: t.Question, Answers: RunsSaid(results[id], t.Unit, in.Currency)})
		}
	}

	if c := score.PhrasingOf(r.Phrasings, r.Tests, r.Results, r.Headline); c != nil {
		v.Phrasing = &Phrasing{Max: c.Max, Checked: c.Checked, Sensitive: c.Sensitive, Rate: c.Rate,
			Gate: in.FailOnPhrasing, Passed: !in.FailOnPhrasing || c.Sensitive == 0}
		for _, id := range c.SensitiveIDs {
			t, res := tests[id], results[id]
			v.Phrasing.Questions = append(v.Phrasing.Questions, PhrasingRow{ID: id, Right: model.FormatAnswer(t.Expected, t.Unit, in.Currency),
				Verdict: string(res.Verdict), Phrasing: PhrasingsSaid(t, res, in.Currency)})
		}
	}

	for _, t := range r.Tests {
		row := TestRow{ID: t.ID, Question: t.Question, Grade: string(t.Grade), Source: gen.Describe(t.Source),
			InScore: score.InScore(t, r.Headline), Right: model.FormatAnswer(t.Expected, t.Unit, in.Currency)}
		if t.FromHistory() {
			row.History, row.HistoryQueries = model.HistoryNote(t.HistoryQueries), t.HistoryQueries
			v.FromHistory++
			v.HistoryQueries += t.HistoryQueries
		}
		res, ok := results[t.ID]
		switch {
		case t.Status == model.StatusConflict:
			row.Verdict, row.Note = "conflict", "sources disagree, not asked"
		case t.Status == model.StatusStale:
			row.Verdict, row.Note = "not-run", "the right answer is for an earlier period, not asked"
		case !ok:
			row.Verdict = "not-run"
		default:
			row.Verdict = string(res.Verdict)
			row.Said = said(res, t.Unit, in.Currency)
			if r.Repeat > 1 && len(res.Attempts) > 0 {
				row.Runs = RunsSaid(res, t.Unit, in.Currency)
				agreed := res.Answers <= 1
				row.Agreed = &agreed
			}
			if len(res.Phrasings) > 0 {
				row.Phrasings = PhrasingsSaid(t, res, in.Currency)[1:]
				row.PhrasingSensitive = res.PhrasingSensitive()
			}
			switch res.Verdict {
			case model.Fail:
				row.Note = causeOf(res).Label()
			case model.Ambiguous:
				row.Note = "matches " + res.CauseAgent
				v.Ambiguous = append(v.Ambiguous, AmbiguousRow{ID: t.ID, Question: t.Question, Said: row.Said, Right: row.Right,
					Used: res.CauseAgent, Supported: res.CauseRight})
			case model.Unclear:
				row.Note = unclearNote(res)
				row.Reply = UnclearReply(res.Reply, in.FullReplies)
			case model.Errored:
				row.Note = res.Error
			}
		}
		v.Tests = append(v.Tests, row)
	}
	return v
}

// proofLine says what the run was made from, so anyone with the files and
// the data can check it: countermark verify.
func proofLine(r *model.Run) string {
	p := r.Provenance
	if p == nil {
		return ""
	}
	short := func(h string) string {
		if len(h) > 12 {
			return h[:12]
		}
		if h == "" {
			return "none"
		}
		return h
	}
	tables := fmt.Sprintf("%d tables", len(p.Data))
	if len(p.Data) == 1 {
		tables = "1 table"
	}
	return fmt.Sprintf("Run %s. Config sha256 %s, tests sha256 %s, data fingerprints for %s. Check them with countermark verify.",
		r.ID, short(p.ConfigSHA256), short(p.TestsSHA256), tables)
}

func band(p int) string {
	switch {
	case p >= 85:
		return "green"
	case p >= 50:
		return "amber"
	default:
		return "red"
	}
}

func causeOf(r model.Result) score.Cause {
	c := score.Cause{Key: r.Cause, Agent: r.CauseAgent, Right: r.CauseRight, Spans: r.Diff}
	if c.Key == "" {
		c.Key = score.CauseUnknown
	}
	return c
}

func unclearNote(r model.Result) string {
	if r.Reply == "" {
		return "empty reply"
	}
	return "no clear number in reply"
}

// RunsSaid is each attempt's answer, in order, for a question asked more
// than once.
func RunsSaid(r model.Result, u model.Unit, currency string) []string {
	out := make([]string, 0, len(r.Attempts))
	for _, a := range r.Attempts {
		out = append(out, answerSaid(a.Verdict, a.Got, a.GotText, a.Reply, u, currency))
	}
	return out
}

// PhrasingsSaid is the main question and each other phrasing asked, with
// the answer each got. With run --repeat the main question's answer is
// every run's, joined.
func PhrasingsSaid(t model.Test, r model.Result, currency string) []PhrasingSaid {
	main := answerSaid(r.Verdict, r.Got, r.GotText, r.Reply, t.Unit, currency)
	if len(r.Attempts) > 1 {
		main = strings.Join(RunsSaid(r, t.Unit, currency), ", ")
	}
	out := []PhrasingSaid{{Question: t.Question, Said: main, Main: true}}
	for _, p := range r.Phrasings {
		out = append(out, PhrasingSaid{Question: p.Question, Said: answerSaid(p.Verdict, p.Got, p.GotText, p.Reply, t.Unit, currency), Differs: p.Differs})
	}
	return out
}

// answerSaid is one answer as the agent wrote it, or why there's none.
func answerSaid(v model.Verdict, got model.Answer, gotText, reply string, u model.Unit, currency string) string {
	switch {
	case v == model.Errored:
		return "no answer"
	case gotText != "":
		return gotText
	case got.Num != nil || len(got.List) > 0:
		return model.FormatAnswer(got, u, currency)
	case reply == "":
		return "empty reply"
	default:
		return "no clear number"
	}
}

// said is what the agent answered, as it wrote it when possible.
func said(r model.Result, u model.Unit, currency string) string {
	if r.GotText != "" {
		return r.GotText
	}
	if r.Got.Num != nil || len(r.Got.List) > 0 {
		return model.FormatAnswer(r.Got, u, currency)
	}
	return "-"
}

func compare(cur, prev *model.Run) *Since {
	before := map[string]model.Verdict{}
	for _, r := range prev.Results {
		before[r.TestID] = r.Verdict
	}
	in := map[string]bool{}
	for _, t := range cur.Tests {
		in[t.ID] = score.InScore(t, cur.Headline) && t.Status != model.StatusConflict
	}
	s := &Since{}
	for _, r := range cur.Results {
		if !in[r.TestID] || r.Verdict == model.Errored {
			continue
		}
		old, ok := before[r.TestID]
		if !ok {
			continue
		}
		switch {
		case old != model.Pass && r.Verdict == model.Pass:
			s.Fixed++
			s.FixedIDs = append(s.FixedIDs, r.TestID)
		case old == model.Pass && r.Verdict != model.Pass:
			s.Broken++
			s.BrokenIDs = append(s.BrokenIDs, r.TestID)
		default:
			s.Unchanged++
		}
	}
	return s
}

func failure(t model.Test, res model.Result, g score.Group, tol score.Tolerance, currency, kind string) Failure {
	c := causeOf(res)
	why, fix := c.Explain()
	if res.AgentQueryNote != "" && c.Key != score.CauseMisreported {
		why += " " + res.AgentQueryNote
	}
	if kind == "fabric" && (strings.HasPrefix(fix, "tell the agent") || strings.HasPrefix(fix, "make the agent's instructions")) {
		fix += " " + FabricWhere
	}
	f := Failure{
		ID: t.ID, Question: t.Question, Grade: string(t.Grade), SourceLabel: gen.Describe(t.Source),
		Said: said(res, t.Unit, currency), Reply: res.Reply,
		Right: model.FormatAnswer(t.Expected, t.Unit, currency), RightLabel: rightLabel(t),
		EngineLabel: engineLabel(t.ComputedBy), ExpectedQuery: t.QueryText,
		AgentQuery: segments(res.AgentQuery, res.Diff), Cause: c.Label(), Why: why, Fix: fix,
	}
	if t.FromHistory() {
		f.History = model.HistoryNote(t.HistoryQueries)
	}
	if t.Tolerance != "" {
		if tt, err := score.ParseTolerance(t.Tolerance); err == nil {
			tol = tt
		}
	}
	if res.OffBy > 0 {
		f.OffBy = fmt.Sprintf("Off by %s. Allowed: %s.", pct(res.OffBy), tol.String())
	} else if t.Expected.Num != nil {
		f.OffBy = fmt.Sprintf("Allowed: %s.", tol.String())
	} else {
		f.OffBy = "Names and order must match."
	}
	if len(res.Attempts) > 1 {
		f.Runs = RunsSaid(res, t.Unit, currency)
	}
	f.Prompt = fixPrompt(t, res, c, len(g.TestIDs)-1, f, kind)
	return f
}

func pct(f float64) string {
	p := f * 100
	switch {
	case p >= 1000:
		return model.Commas(math.Round(p), 0) + "%"
	case p >= 10:
		return fmt.Sprintf("%.0f%%", p)
	default:
		return fmt.Sprintf("%.1f%%", p)
	}
}

func rightLabel(t model.Test) string {
	kind, _, _ := strings.Cut(t.Source, ":")
	switch {
	case t.Grade == model.GradeC:
		return "Your table says"
	case kind == "example-queries" || kind == "verified-queries":
		return "Your example query says"
	case kind == "file" || t.Grade == model.GradeB:
		return "Your question file says"
	default:
		return "Your model says"
	}
}

func engineLabel(computedBy string) string {
	c := strings.ToLower(computedBy)
	switch {
	case strings.HasPrefix(c, "sample"):
		return "the sample engine"
	case strings.Contains(c, "powerbi") || strings.Contains(c, "fabric"):
		return "Power BI"
	case strings.Contains(c, "databricks"):
		return "Databricks"
	case strings.Contains(c, "snowflake"):
		return "Snowflake"
	case strings.HasPrefix(c, "file"):
		return "your question file"
	case c == "":
		return "your source"
	default:
		return computedBy
	}
}

// segments splits a query into plain and highlighted parts.
func segments(q string, spans []model.Span) []Seg {
	if q == "" {
		return nil
	}
	sp := append([]model.Span(nil), spans...)
	sort.Slice(sp, func(a, b int) bool { return sp[a].Start < sp[b].Start })
	var out []Seg
	at := 0
	for _, s := range sp {
		if s.Start < at || s.End > len(q) || s.Start >= s.End {
			continue
		}
		if s.Start > at {
			out = append(out, Seg{Text: q[at:s.Start]})
		}
		out = append(out, Seg{Text: q[s.Start:s.End], Hl: true})
		at = s.End
	}
	if at < len(q) {
		out = append(out, Seg{Text: q[at:]})
	}
	return out
}

func highlighted(segs []Seg) string {
	var parts []string
	for _, s := range segs {
		if s.Hl {
			parts = append(parts, strings.TrimSpace(s.Text))
		}
	}
	return strings.Join(parts, " and ")
}

// fixPrompt is text to paste into the agent's settings or a chat with whoever owns it.
func fixPrompt(t model.Test, res model.Result, c score.Cause, others int, f Failure, platform string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "My data agent answered %q with %s. The correct answer is %s", t.Question, f.Said, f.Right)
	kind, _, _ := strings.Cut(t.Source, ":")
	switch m := t.MeasureName(); {
	case m != "" && (kind == "semantic-model" || kind == "metric-view" || kind == "semantic-view"):
		fmt.Fprintf(&b, " from the [%s] measure", m)
	case kind == "example-queries" || kind == "verified-queries" || kind == "manual" || kind == "":
		fmt.Fprintf(&b, " from %s", strings.ToLower(f.SourceLabel[:1])+f.SourceLabel[1:])
	default:
		fmt.Fprintf(&b, " from %s", f.SourceLabel)
	}
	b.WriteString(".")
	if c.Key == score.CauseFlip && len(f.Runs) > 1 {
		fmt.Fprintf(&b, " Asked %d times, it answered %s.", len(f.Runs), strings.Join(f.Runs, ", then "))
	}
	if h := highlighted(f.AgentQuery); h != "" {
		fmt.Fprintf(&b, " The agent's query used %s instead.", h)
	}
	switch {
	case others == 1:
		b.WriteString(" 1 other question fails the same way.")
	case others > 1:
		fmt.Fprintf(&b, " %d other questions fail the same way.", others)
	}
	again := "countermark run --only failed"
	if len(res.Attempts) > 1 {
		again += fmt.Sprintf(" --repeat %d", len(res.Attempts))
	}
	if platform == "fabric" {
		fmt.Fprintf(&b, " In Fabric, add to the data agent's instructions that %s, publish the agent, then run `%s`.", instruction(c), again)
		return b.String()
	}
	fmt.Fprintf(&b, " Update the agent's instructions so %s, then run `%s`.", instruction(c), again)
	return b.String()
}

// FabricWhere says where a Fabric data agent's instructions go. In the
// Fabric live test, date rules there fixed every "last month" and "last
// quarter" question; a draft isn't used until it's published.
const FabricWhere = "In Fabric, these go in the data agent's instructions. Publish the agent after changing them: the agent answers from its published version."

func instruction(c score.Cause) string {
	switch c.Key {
	case score.CauseWrongMeasure:
		return fmt.Sprintf("%s always uses [%s]", strings.ToLower(c.Right), c.Right)
	case score.CauseFiscal:
		if strings.HasPrefix(c.Right, "calendar") {
			return "a year on its own means the calendar year, and it answers for a fiscal year only when the question says fiscal"
		}
		return "years and quarters mean fiscal years and fiscal quarters"
	case score.CausePeriod:
		return `today is the current date, and "last month" and "last quarter" mean the full period before the one today is in`
	case score.CauseFilterValue:
		return fmt.Sprintf("%q is matched to %q in the data", c.Agent, c.Right)
	case score.CauseMissedFilter:
		return fmt.Sprintf("it always filters on %s when the question asks for it", c.Right)
	case score.CauseUnits:
		if c.Right != "" {
			return fmt.Sprintf("this question is answered as %s", c.Right)
		}
		return "it states the unit of every number"
	case score.CauseDoubleCount:
		return "it counts distinct values, not rows, for this measure"
	case score.CauseRounding:
		return "it gives exact numbers, not rounded ones"
	case score.CauseNoAnswer:
		return "it says which data it's missing when it can't work out an answer"
	case score.CauseFlip:
		return "it says exactly which measure, filters and period to use for this question, so it gives the same answer every time"
	default:
		return "it answers this kind of question with the right measure and filters"
	}
}

// conflicts describes pairs of tests whose sources disagree.
func conflicts(tests []model.Test, currency string) []string {
	byID := map[string]model.Test{}
	for _, t := range tests {
		byID[t.ID] = t
	}
	seen := map[string]bool{}
	var out []string
	for _, t := range tests {
		if t.Status != model.StatusConflict || t.ConflictOf == "" || seen[t.ID] {
			continue
		}
		o, ok := byID[t.ConflictOf]
		if !ok {
			continue
		}
		seen[t.ID], seen[o.ID] = true, true
		a := model.FormatAnswer(t.Expected, t.Unit, currency)
		bv := model.FormatAnswer(o.Expected, o.Unit, currency)
		s := fmt.Sprintf("%s and %s give different answers to %q: %s and %s", gen.Describe(t.Source), gen.Describe(o.Source), t.Question, a, bv)
		if t.Expected.Num != nil && o.Expected.Num != nil && *o.Expected.Num != 0 {
			s += fmt.Sprintf(" (%s apart)", pct(math.Abs(*t.Expected.Num-*o.Expected.Num)/math.Abs(*o.Expected.Num)))
		}
		out = append(out, s+". Decide which one is right, then fix the other.")
	}
	return out
}

// humanDuration writes 6m 12s, 9s or 320 ms.
func humanDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
	default:
		d = d.Round(time.Second)
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

// SinceLabel is how the previous run is named: "Jan 27", or "last run" when
// both ran the same day.
func SinceLabel(prev, cur time.Time) string {
	if prev.Format("2006-01-02") == cur.Format("2006-01-02") {
		return "last run"
	}
	return prev.Format("Jan 2")
}
