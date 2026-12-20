// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// SiteURL is where the "Tested with Countermark" link goes.
const SiteURL = "https://countermark.sh"

// Format is a report format name.
type Format string

const (
	HTML     Format = "html"
	Markdown Format = "md"
	JSON     Format = "json"
	JUnit    Format = "junit"
)

// ParseFormat checks a --format value.
func ParseFormat(s string) (Format, error) {
	switch f := Format(strings.ToLower(s)); f {
	case HTML, Markdown, JSON, JUnit:
		return f, nil
	case "markdown":
		return Markdown, nil
	}
	return "", fmt.Errorf("%q isn't a report format. Use html, md, json or junit", s)
}

// Write writes a report in the given format.
func Write(w io.Writer, f Format, in Input) error {
	v := Build(in)
	switch f {
	case HTML:
		return WriteHTML(w, v)
	case Markdown:
		_, err := io.WriteString(w, MarkdownText(v))
		return err
	case JSON:
		return WriteJSON(w, v)
	case JUnit:
		return WriteJUnit(w, v)
	}
	return fmt.Errorf("unknown format %q", f)
}

// FileName is the default output name for a format.
func FileName(f Format) string {
	switch f {
	case Markdown:
		return "countermark-report.md"
	case JSON:
		return "countermark-results.json"
	case JUnit:
		return "countermark-junit.xml"
	}
	return "countermark-report.html"
}

// JSONSchema names the layout of the JSON report.
const JSONSchema = "countermark.report/1"

// JSONReport is the --format json output. Format 1; fields are only ever added.
type JSONReport struct {
	Schema    string       `json:"schema"`
	Format    int          `json:"format"`
	Version   string       `json:"countermark_version"`
	Agent     string       `json:"agent"`
	Platform  string       `json:"platform,omitempty"`
	StartedAt time.Time    `json:"started_at"`
	Seconds   float64      `json:"duration_seconds"`
	Sample    bool         `json:"sample_data,omitempty"`
	Score     int          `json:"score"`
	Gate      int          `json:"gate,omitempty"`
	GatePass  bool         `json:"gate_passed"`
	Tolerance string       `json:"tolerance"`
	Counts    model.Counts `json:"counts"`
	Since     *JSONSince   `json:"since_last_run,omitempty"`
	Causes    []JSONCause  `json:"causes"`
	Conflicts []string     `json:"conflicts"`
	// Ambiguous lists answers that match another definition the database
	// also supports.
	Ambiguous []JSONAmbiguous `json:"ambiguous"`
	Tests     []JSONTest      `json:"tests"`
	// Repeat and Consistency are set only when each question was asked
	// more than once (run --repeat).
	Repeat      int              `json:"repeat,omitempty"`
	Consistency *JSONConsistency `json:"consistency,omitempty"`
	// Phrasings is set only when run asked other phrasings of each
	// question (run --phrasings).
	Phrasings *JSONPhrasings `json:"phrasings,omitempty"`
	// Credit says whether the "Tested with Countermark" link is on
	// (report.credit), for tools that write their own comment.
	Credit bool `json:"credit"`
	// RunID names the run saved in .countermark/runs. Provenance is what
	// the run was made from; countermark verify checks both.
	RunID      string            `json:"run_id,omitempty"`
	Provenance *model.Provenance `json:"provenance,omitempty"`
	// FromHistory is set when some tests came from query history.
	FromHistory *JSONHistory `json:"from_history,omitempty"`
}

// JSONHistory counts the tests gen took from query history. It never holds
// query text.
type JSONHistory struct {
	Marker  string `json:"marker"`
	Tests   int    `json:"tests"`
	Queries int64  `json:"queries"`
}

// JSONConsistency says how often repeated questions got the same answer.
type JSONConsistency struct {
	Repeat     int        `json:"repeat"`
	Asked      int        `json:"asked"`
	RightEvery int        `json:"right_every_time"`
	Flipped    int        `json:"flipped"`
	FlipRate   int        `json:"flip_rate"`
	Flips      []JSONFlip `json:"flips"`
	// MaxFlipRate is run --min-consistency, when set, and Passed whether
	// the flip rate kept within it.
	MaxFlipRate *int `json:"max_flip_rate,omitempty"`
	Passed      bool `json:"passed"`
}

// JSONPhrasings says how often other phrasings of a question got the same
// answer as the question itself.
type JSONPhrasings struct {
	// Max is the most other phrasings asked for each question.
	Max int `json:"max_per_question"`
	// Checked is the questions in the score whose phrasings were compared.
	Checked   int `json:"checked"`
	Sensitive int `json:"sensitive"`
	// Rate is the phrasing consistency rate: the questions whose phrasings
	// all got the same answer, as a percent of Checked.
	Rate      int                    `json:"consistency_rate"`
	Questions []JSONPhrasingQuestion `json:"sensitive_questions"`
	// FailOn is run --fail-on-phrasing. Passed is false only when FailOn
	// is set and a question was phrasing-sensitive.
	FailOn bool `json:"fail_on_phrasing"`
	Passed bool `json:"passed"`
}

// JSONPhrasingQuestion is a phrasing-sensitive question.
type JSONPhrasingQuestion struct {
	ID       string         `json:"id"`
	Verdict  string         `json:"verdict"`
	Expected string         `json:"expected"`
	Asked    []JSONPhrasing `json:"asked"`
}

// JSONPhrasing is one way a question was asked and the answer it got.
type JSONPhrasing struct {
	Question string `json:"question"`
	Got      string `json:"got"`
	Main     bool   `json:"main,omitempty"`
	Differs  bool   `json:"differs,omitempty"`
}

// JSONFlip is a question whose runs gave different answers.
type JSONFlip struct {
	ID       string   `json:"id"`
	Question string   `json:"question"`
	Answers  []string `json:"answers"`
}

// JSONAmbiguous is one answer that matches another definition of a measure.
type JSONAmbiguous struct {
	ID        string `json:"id"`
	Question  string `json:"question"`
	Got       string `json:"got"`
	Expected  string `json:"expected"`
	Used      string `json:"definition_used"`
	Supported string `json:"definition_supported"`
}

// JSONSince is the change from the previous run.
type JSONSince struct {
	ScoreDelta int      `json:"score_delta"`
	Fixed      []string `json:"fixed"`
	Broken     []string `json:"newly_broken"`
	Unchanged  int      `json:"unchanged"`
}

// JSONCause is one cause and how many failures it explains.
type JSONCause struct {
	Cause string `json:"cause"`
	Text  string `json:"text"`
	Count int    `json:"count"`
}

// JSONTest is one test and its result.
type JSONTest struct {
	ID            string `json:"id"`
	Grade         string `json:"grade"`
	Source        string `json:"source"`
	Question      string `json:"question"`
	Verdict       string `json:"verdict"`
	InScore       bool   `json:"in_score"`
	Expected      string `json:"expected"`
	Got           string `json:"got,omitempty"`
	Note          string `json:"note,omitempty"`
	Reply         string `json:"reply,omitempty"`
	ExpectedQuery string `json:"expected_query,omitempty"`
	AgentQuery    string `json:"agent_query,omitempty"`
	Why           string `json:"why,omitempty"`
	Fix           string `json:"fix,omitempty"`
	// Runs is each run's answer and Agreed whether they were all the same,
	// set only with run --repeat.
	Runs   []string `json:"runs,omitempty"`
	Agreed *bool    `json:"agreed,omitempty"`
	// Phrasings is the answer each other phrasing got, and
	// PhrasingSensitive whether any differs, set only with run --phrasings.
	Phrasings         []JSONPhrasing `json:"phrasings,omitempty"`
	PhrasingSensitive bool           `json:"phrasing_sensitive,omitempty"`
	// Origin is "history" for a test from query history, HistoryQueries
	// how many queries from history it's based on, and History says so in
	// words.
	Origin         string `json:"origin,omitempty"`
	HistoryQueries int64  `json:"history_queries,omitempty"`
	History        string `json:"history,omitempty"`
}

// JSONOf builds the JSON report.
func JSONOf(v View) JSONReport {
	j := JSONReport{Schema: JSONSchema, Format: 1, Version: v.Version, Agent: v.Agent, StartedAt: v.StartedAt, Seconds: v.Duration.Seconds(),
		Sample: v.Sample, Score: v.Score, Gate: v.Gate, GatePass: v.GatePass, Tolerance: v.Tolerance, Counts: v.Counts,
		Causes: []JSONCause{}, Conflicts: v.Conflicts, Ambiguous: []JSONAmbiguous{}, Tests: []JSONTest{}, Credit: v.Credit,
		RunID: v.RunID, Provenance: v.Provenance}
	if v.FromHistory > 0 {
		j.FromHistory = &JSONHistory{Marker: HistoryMarker, Tests: v.FromHistory, Queries: v.HistoryQueries}
	}
	for _, a := range v.Ambiguous {
		j.Ambiguous = append(j.Ambiguous, JSONAmbiguous{ID: a.ID, Question: a.Question, Got: a.Said, Expected: a.Right, Used: a.Used, Supported: a.Supported})
	}
	if c := v.Consistency; c != nil {
		j.Repeat = c.Repeat
		j.Consistency = &JSONConsistency{Repeat: c.Repeat, Asked: c.Asked, RightEvery: c.RightEvery, Flipped: c.Flipped,
			FlipRate: c.FlipRate, Flips: []JSONFlip{}, MaxFlipRate: c.MaxFlipRate, Passed: c.Passed}
		for _, f := range c.Flips {
			j.Consistency.Flips = append(j.Consistency.Flips, JSONFlip(f))
		}
	}
	if p := v.Phrasing; p != nil {
		j.Phrasings = &JSONPhrasings{Max: p.Max, Checked: p.Checked, Sensitive: p.Sensitive, Rate: p.Rate,
			Questions: []JSONPhrasingQuestion{}, FailOn: p.Gate, Passed: p.Passed}
		for _, q := range p.Questions {
			j.Phrasings.Questions = append(j.Phrasings.Questions, JSONPhrasingQuestion{ID: q.ID, Verdict: q.Verdict, Expected: q.Right, Asked: jsonPhrasings(q.Phrasing)})
		}
	}
	if j.Conflicts == nil {
		j.Conflicts = []string{}
	}
	if v.Since != nil && v.Delta != nil {
		j.Since = &JSONSince{ScoreDelta: *v.Delta, Fixed: nonNil(v.Since.FixedIDs), Broken: nonNil(v.Since.BrokenIDs), Unchanged: v.Since.Unchanged}
	}
	for _, c := range v.Causes {
		j.Causes = append(j.Causes, JSONCause{Cause: c.Key, Text: c.Text, Count: c.Count})
	}
	fails := map[string]Failure{}
	for _, f := range v.Failures {
		fails[f.ID] = f
	}
	for _, t := range v.Tests {
		jt := JSONTest{ID: t.ID, Grade: t.Grade, Source: t.Source, Question: t.Question, Verdict: t.Verdict, InScore: t.InScore,
			Expected: t.Right, Note: t.Note, Reply: t.Reply, Runs: t.Runs, Agreed: t.Agreed,
			Phrasings: jsonPhrasings(t.Phrasings), PhrasingSensitive: t.PhrasingSensitive}
		if t.History != "" {
			jt.Origin, jt.HistoryQueries, jt.History = model.OriginHistory, t.HistoryQueries, t.History
		}
		if t.Said != "-" {
			jt.Got = t.Said
		}
		if f, ok := fails[t.ID]; ok {
			jt.Reply, jt.ExpectedQuery, jt.Why, jt.Fix = f.Reply, f.ExpectedQuery, f.Why, f.Fix
			jt.AgentQuery = joinSegs(f.AgentQuery)
		}
		j.Tests = append(j.Tests, jt)
	}
	return j
}

func jsonPhrasings(ps []PhrasingSaid) []JSONPhrasing {
	if len(ps) == 0 {
		return nil
	}
	out := make([]JSONPhrasing, 0, len(ps))
	for _, p := range ps {
		out = append(out, JSONPhrasing{Question: p.Question, Got: p.Said, Main: p.Main, Differs: p.Differs})
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func joinSegs(s []Seg) string {
	var b strings.Builder
	for _, x := range s {
		b.WriteString(x.Text)
	}
	return b.String()
}

// WriteJSON writes the JSON report.
func WriteJSON(w io.Writer, v View) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(JSONOf(v))
}

// MarkdownText is the --format md output, also used by "Copy as Markdown".
func MarkdownText(v View) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Countermark: %s\n\n", v.Agent)
	if v.Sample {
		b.WriteString("_Sample data from `countermark demo`._\n\n")
	}
	fmt.Fprintf(&b, "**Score %d / 100**", v.Score)
	if v.Delta != nil {
		fmt.Fprintf(&b, " (%s since %s)", signed(*v.Delta), v.SinceDate)
	}
	fmt.Fprintf(&b, ". %d pass, %d fail, %d unclear", v.Counts.Pass, v.Counts.Fail, v.Counts.Unclear)
	if v.Counts.Ambiguous > 0 {
		fmt.Fprintf(&b, ", %d ambiguous", v.Counts.Ambiguous)
	}
	if v.Gate > 0 {
		if v.GatePass {
			fmt.Fprintf(&b, ". Gate %d: passed", v.Gate)
		} else {
			fmt.Fprintf(&b, ". Gate %d: failed", v.Gate)
		}
	}
	b.WriteString(".\n\n")
	if v.Since != nil {
		fmt.Fprintf(&b, "Since last run: %d fixed, %d newly broken, %d unchanged.\n\n", v.Since.Fixed, v.Since.Broken, v.Since.Unchanged)
	}
	if v.FromHistory > 0 {
		fmt.Fprintf(&b, "%s: %s, %s.\n\n", HistoryMarker, plural(v.FromHistory, "test"), model.HistoryNote(v.HistoryQueries))
	}
	if c := v.Consistency; c != nil {
		fmt.Fprintf(&b, "Each question asked %d times. **Right every time:** %d of %d. **Flip rate:** %d%% (%s gave different answers).\n\n",
			c.Repeat, c.RightEvery, c.Asked, c.FlipRate, plural(c.Flipped, "question"))
		if len(c.Flips) > 0 {
			b.WriteString("| Flipped | Question | Each run's answer |\n|---|---|---|\n")
			for _, f := range c.Flips {
				fmt.Fprintf(&b, "| %s | %s | %s |\n", f.ID, mdCell(f.Question), mdCell(strings.Join(f.Answers, ", ")))
			}
			b.WriteString("\n")
		}
	}
	if p := v.Phrasing; p != nil {
		b.WriteString(phrasingSummary(p) + "\n\n")
		if len(p.Questions) > 0 {
			b.WriteString("| Phrasing-sensitive | Asked as | Agent said |\n|---|---|---|\n")
			for _, q := range p.Questions {
				for i, ph := range q.Phrasing {
					id, said := "", mdCell(ph.Said)
					if i == 0 {
						id = q.ID
					}
					if ph.Differs {
						said = "**" + said + "** (different)"
					}
					fmt.Fprintf(&b, "| %s | %s | %s |\n", id, mdCell(ph.Question), said)
				}
			}
			b.WriteString("\n")
		}
	}
	if len(v.Causes) > 0 {
		b.WriteString("| Why it failed | Tests |\n|---|---:|\n")
		for _, c := range v.Causes {
			fmt.Fprintf(&b, "| %s | %d |\n", mdCell(c.Text), c.Count)
		}
		b.WriteString("\n")
	}
	if len(v.Failures) > 0 {
		b.WriteString("| Test | Question | Agent said | Right answer | Cause |\n|---|---|---:|---:|---|\n")
		for _, f := range v.Failures {
			q := f.Question
			if f.History != "" {
				q += " (from query history)"
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", f.ID, mdCell(q), mdCell(f.Said), mdCell(f.Right), f.Cause)
		}
		b.WriteString("\n")
	}
	if len(v.Ambiguous) > 0 {
		b.WriteString("| Ambiguous | Question | Agent said | Definition the agent used | Definition the evidence supports |\n|---|---|---:|---|---|\n")
		for _, a := range v.Ambiguous {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", a.ID, mdCell(a.Question), mdCell(a.Said), mdCell(a.Used), mdCell(a.Supported))
		}
		b.WriteString("\n")
	}
	var kept []string
	if v.Counts.GradeC > 0 {
		kept = append(kept, plural(v.Counts.GradeC, "grade C test"))
	}
	if v.Counts.Conflicts > 0 {
		kept = append(kept, plural(v.Counts.Conflicts, "source conflict"))
	}
	if v.Counts.Skipped > 0 {
		kept = append(kept, fmt.Sprintf("%d skipped", v.Counts.Skipped))
	}
	if len(kept) > 0 {
		fmt.Fprintf(&b, "Kept out of the score: %s.\n", strings.Join(kept, ", "))
	}
	if v.Proof != "" {
		b.WriteString("\n<sub>" + v.Proof + "</sub>\n")
	}
	if v.Credit {
		b.WriteString("\n<sub>Tested with [Countermark](" + SiteURL + ")</sub>\n")
	}
	return b.String()
}

// phrasingSummary is one line on phrasing consistency for Markdown:
// "Other phrasings asked: up to 2 per question. Phrasing consistency: 95%
// (1 of 20 questions got a different answer in other words)."
func phrasingSummary(p *Phrasing) string {
	s := fmt.Sprintf("Other phrasings asked: up to %d per question. ", p.Max)
	if p.Checked == 0 {
		s += "No question got a clear answer both as written and in other words, so nothing was compared."
	} else {
		s += fmt.Sprintf("**Phrasing consistency:** %d%% (%d of %s got a different answer in other words).",
			p.Rate, p.Sensitive, plural(p.Checked, "question"))
	}
	if p.Gate {
		if p.Passed {
			s += " Fail on phrasing: passed."
		} else {
			s += " Fail on phrasing: **failed**."
		}
	}
	return s
}

func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.ReplaceAll(s, "\n", " ")
}

func signed(d int) string {
	if d > 0 {
		return fmt.Sprintf("+%d", d)
	}
	return fmt.Sprint(d)
}

func plural(n int, s string) string {
	if n == 1 {
		return "1 " + s
	}
	return fmt.Sprintf("%d %ss", n, s)
}

type junitSuites struct {
	XMLName  xml.Name   `xml:"testsuites"`
	Name     string     `xml:"name,attr"`
	Tests    int        `xml:"tests,attr"`
	Failures int        `xml:"failures,attr"`
	Errors   int        `xml:"errors,attr"`
	Skipped  int        `xml:"skipped,attr"`
	Time     string     `xml:"time,attr"`
	Suites   []junitSet `xml:"testsuite"`
}

type junitSet struct {
	Name       string      `xml:"name,attr"`
	Tests      int         `xml:"tests,attr"`
	Failures   int         `xml:"failures,attr"`
	Errors     int         `xml:"errors,attr"`
	Skipped    int         `xml:"skipped,attr"`
	Timestamp  string      `xml:"timestamp,attr,omitempty"`
	Properties *junitProps `xml:"properties"`
	Cases      []junitCase `xml:"testcase"`
}

type junitCase struct {
	Name       string      `xml:"name,attr"`
	ClassName  string      `xml:"classname,attr"`
	Properties *junitProps `xml:"properties"`
	Failure    *junitText  `xml:"failure"`
	Error      *junitText  `xml:"error"`
	Skipped    *junitText  `xml:"skipped"`
	SystemOut  string      `xml:"system-out,omitempty"`
}

type junitProps struct {
	List []junitProp `xml:"property"`
}

type junitProp struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

type junitText struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr,omitempty"`
	Body    string `xml:",chardata"`
}

// WriteJUnit writes JUnit XML. Unclear answers count as failures, since they
// count against the score; tests kept out of the score are skipped.
func WriteJUnit(w io.Writer, v View) error {
	fails := map[string]Failure{}
	for _, f := range v.Failures {
		fails[f.ID] = f
	}
	set := junitSet{Name: "countermark: " + v.Agent}
	if v.FromHistory > 0 {
		set.Properties = &junitProps{List: []junitProp{{Name: "from_history", Value: fmt.Sprint(v.FromHistory)},
			{Name: "history_queries", Value: fmt.Sprint(v.HistoryQueries)}}}
	}
	if !v.StartedAt.IsZero() {
		set.Timestamp = v.StartedAt.UTC().Format("2006-01-02T15:04:05")
	}
	for _, t := range v.Tests {
		c := junitCase{Name: t.ID + " " + t.Question, ClassName: t.Source}
		if t.History != "" {
			c.Properties = &junitProps{List: []junitProp{{Name: "origin", Value: model.OriginHistory},
				{Name: "history", Value: HistoryMarker + ", " + t.History}}}
		}
		switch {
		case !t.InScore || t.Verdict == "conflict" || t.Verdict == "not-run":
			why := "kept out of the score"
			if t.Note != "" {
				why = t.Note
			}
			c.Skipped = &junitText{Message: why}
			set.Skipped++
		case t.Verdict == "fail":
			f := fails[t.ID]
			c.Failure = &junitText{Message: fmt.Sprintf("agent said %s, right answer %s", t.Said, t.Right), Type: t.Note,
				Body: strings.TrimSpace(f.Why + " Fix: " + f.Fix)}
			set.Failures++
		case t.Verdict == "unclear":
			body := "Right answer: " + t.Right
			if t.Reply != "" {
				body += "\nAgent said: " + t.Reply
			}
			c.Failure = &junitText{Message: t.Note, Type: "unclear", Body: body}
			set.Failures++
		case t.Verdict == "error":
			c.Error = &junitText{Message: t.Note}
			set.Errors++
		}
		if t.PhrasingSensitive && c.Skipped == nil {
			note := phrasingNote(t)
			gate := v.Phrasing != nil && v.Phrasing.Gate
			switch {
			case gate && c.Failure == nil && c.Error == nil:
				c.Failure = &junitText{Message: "phrasing-sensitive: another phrasing got a different answer", Type: "phrasing", Body: note}
				set.Failures++
			case gate && c.Failure != nil:
				c.Failure.Body = strings.TrimSpace(c.Failure.Body + "\n" + note)
			default:
				c.SystemOut = note
			}
		}
		set.Tests++
		set.Cases = append(set.Cases, c)
	}
	doc := junitSuites{Name: "countermark", Tests: set.Tests, Failures: set.Failures, Errors: set.Errors, Skipped: set.Skipped,
		Time: fmt.Sprintf("%.3f", v.Duration.Seconds()), Suites: []junitSet{set}}
	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}

// phrasingNote lists each way a test was asked and the answer it got.
func phrasingNote(t TestRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Phrasing-sensitive. Asked as %q: %s.", t.Question, t.Said)
	for _, p := range t.Phrasings {
		fmt.Fprintf(&b, " Asked as %q: %s", p.Question, p.Said)
		if p.Differs {
			b.WriteString(" (different)")
		}
		b.WriteString(".")
	}
	return b.String()
}

// BadgeColor is green at 85 and up, amber from 70 to 84, red below 70.
func BadgeColor(s int) string {
	switch {
	case s >= 85:
		return "#0B6E4F"
	case s >= 70:
		return "#B54708"
	default:
		return "#B42318"
	}
}

// Badge is an SVG badge: "countermark | 81/100".
func Badge(s int) []byte {
	value := fmt.Sprintf("%d/100", s)
	left, right := 86, 8+7*len(value)
	total := left + right
	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%[1]d" height="20" role="img" aria-label="countermark: %[2]s">
<title>countermark: %[2]s</title>
<clipPath id="r"><rect width="%[1]d" height="20" rx="3" fill="#fff"/></clipPath>
<g clip-path="url(#r)"><rect width="%[3]d" height="20" fill="#16181D"/><rect x="%[3]d" width="%[4]d" height="20" fill="%[5]s"/></g>
<g fill="#fff" text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" font-size="11">
<text x="%[6]d" y="14">countermark</text><text x="%[7]d" y="14">%[2]s</text></g>
</svg>
`, total, value, left, right, BadgeColor(s), left/2, left+right/2))
}
