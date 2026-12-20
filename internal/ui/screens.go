// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package ui

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Help is the screen for `countermark` with no arguments.
func Help(w io.Writer, m Mode, version string) {
	p := Printer{w, m}
	p.Blank()
	head := "countermark " + version + " · tests for data agents"
	if m.Color {
		p.Line("%s %s", m.Logo(), m.Bold(head))
	} else {
		p.Line("%s", head)
	}
	p.Blank()
	section := func(title string, rows [][2]string) {
		p.Line("%s", m.Bold(title))
		for _, r := range rows {
			p.Line("  %s%s", Pad(r[0], 22), m.Grey(r[1]))
		}
		p.Blank()
	}
	section("Start here", [][2]string{
		{"countermark demo", "Try it on sample data (1 min)"},
		{"countermark init", "Connect your agent and sources"},
	})
	section("Testing", [][2]string{
		{"countermark doctor", "Check access and permissions"},
		{"countermark gen", "Write the tests"},
		{"countermark run", "Ask the agent and score it"},
		{"countermark report", "Open or export the report"},
		{"countermark diff", "Compare two runs"},
	})
	p.Line("%s", m.Bold("Other"))
	p.Line("  %s", "auth signout · telemetry · self-update · version")
	p.Blank()
	p.Line("%s Docs %s   %s", m.Arrow(), m.Blue("countermark.sh/docs"), m.Grey("Help on one command: countermark run --help"))
	p.Blank()
}

// FoundSource is one source of truth init found.
type FoundSource struct {
	Grade  string
	Name   string
	Detail string
}

// InitFound is the screen after init signs in and looks around.
func InitFound(w io.Writer, m Mode, signedInAs, found string, sources []FoundSource) {
	p := Printer{w, m}
	p.Blank()
	if signedInAs != "" {
		p.Line("%s Signed in as %s", m.Ok(), signedInAs)
	}
	p.Line("%s %s", m.Ok(), found)
	p.Blank()
	p.Line("%s", m.Bold("Sources of truth I found"))
	for _, s := range sources {
		p.Line("  %s %s%s", m.Grade(s.Grade), Pad(s.Name, 30), m.Grey(s.Detail))
	}
	p.Blank()
}

// Check is one doctor check.
type Check struct {
	Name    string
	OK      bool
	Warn    bool
	Detail  string // "320 ms"
	Why     string
	Fix     string // text before the command
	Command string
	Note    string // printed after the summary: what still works, or what it costs
}

// Doctor is the doctor screen.
func Doctor(w io.Writer, m Mode, agent string, checks []Check) (ready, warnings, problems int) {
	p := Printer{w, m}
	p.Blank()
	p.Line("Checking %s", m.Bold(agent))
	p.Blank()
	var notes []string
	for _, c := range checks {
		switch {
		case c.OK:
			ready++
			p.Line("%s %s%s", m.Status("ok"), Pad(c.Name, 40), m.Grey(c.Detail))
			if c.Note != "" {
				notes = append(notes, c.Note)
			}
		default:
			sym := m.Status("fail")
			if c.Warn {
				sym = m.Status("warn")
				warnings++
			} else {
				problems++
			}
			if c.Detail != "" {
				p.Line("%s %s%s", sym, Pad(c.Name, 40), m.Grey(c.Detail))
			} else {
				p.Line("%s %s", sym, c.Name)
			}
			if c.Why != "" {
				p.Line("  %s", c.Why)
			}
			switch {
			case c.Fix != "" || c.Command != "":
				fix := c.Fix
				if c.Command != "" {
					fix = strings.TrimSpace(fix + " " + m.Blue(c.Command))
				}
				p.Line("  %s Fix: %s", m.Arrow(), fix)
			case !c.Warn:
				// Every failure gets a fix line, even one with no known fix.
				p.Line("  %s Fix: see the full error, then fix what it names: %s", m.Arrow(), m.Blue("countermark doctor --debug"))
			}
			if c.Note != "" {
				notes = append(notes, c.Note)
			}
		}
	}
	p.Blank()
	summary := fmt.Sprintf("%d ready", ready)
	if warnings > 0 {
		summary += fmt.Sprintf(" · %s", m.Amber(plural(warnings, "warning")))
	}
	if problems > 0 {
		summary += fmt.Sprintf(" · %s", m.Red(plural(problems, "problem")))
	}
	p.Line("%s", summary)
	seen := map[string]bool{}
	for _, n := range notes {
		if !seen[n] {
			seen[n] = true
			p.Line("%s", n)
		}
	}
	p.Blank()
	return
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// Steps draws gen's steps: one line per step, a progress bar on the current one.
type Steps struct {
	p       Printer
	mu      sync.Mutex
	current string
	start   time.Time
	drawn   bool
	label   string // "running DAX on Power BI"
	now     func() time.Time
}

// NewSteps starts the steps view with a heading.
func NewSteps(w io.Writer, m Mode, heading, running string) *Steps {
	s := &Steps{p: Printer{w, m}, label: running, now: time.Now}
	if m.Color || m.Animate {
		s.p.Blank()
		s.p.Line("%s", m.Bold(heading))
		s.p.Blank()
	} else {
		s.p.Raw("%s", strings.ToLower(heading[:1])+heading[1:])
	}
	return s
}

// Start begins a step.
func (s *Steps) Start(step string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current, s.start = step, s.now()
}

// Done finishes a step with a short summary.
func (s *Steps) Done(step, summary string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.p.M
	s.clear()
	if m.Color || m.Animate {
		s.p.Line("%s %s%s", m.StepSym(), Pad(step, 24), summary)
	} else {
		s.p.Raw("[ok] %s: %s", strings.ToLower(step), summary)
	}
}

// Progress redraws the current step's bar.
func (s *Steps) Progress(done, total int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.p.M
	if !m.Animate || total == 0 {
		return
	}
	s.clear()
	left := ""
	if done > 0 {
		el := s.now().Sub(s.start)
		rem := time.Duration(float64(el) / float64(done) * float64(total-done))
		left = " · about " + Duration(rem.Round(time.Second)) + " left"
	}
	s.p.Line("%s %s%s %d/%d", m.StepSym(), Pad(s.current, 24), m.Bar(done, total, 20), done, total)
	s.p.Line("  %s", m.Grey(s.label+left))
	s.drawn = true
}

func (s *Steps) clear() {
	if s.drawn {
		fmt.Fprint(s.p.W, "\x1b[2A\x1b[J")
		s.drawn = false
	}
}

// Latest is one recent answer shown under the live run.
type Latest struct {
	Verdict  string // pass, fail, unclear
	Question string
	Got      string
	Expected string
	Note     string
}

// RunView draws the live run.
type RunView struct {
	p                   Printer
	mu                  sync.Mutex
	total, conc         int
	pass, fail, unclear int
	start               time.Time
	latest              []Latest
	lines               int
	now                 func() time.Time
	agent               string
	sample              bool // the demo: answers come at once, so no note about slow agents
	stop, stopped       chan struct{}
	// repeat is how many times each question is asked (run --repeat), and
	// answers how many single answers are in, so progress moves with each
	// answer, not only when a question's last answer arrives.
	repeat, answers int
}

// PlainEvery is how often plain mode prints a progress line during a run,
// so a long run in CI never looks stuck.
var PlainEvery = 30 * time.Second

// FirstAnswerNote is shown until the first answer of a run comes back.
const FirstAnswerNote = "Waiting for the first answer. Agents that run code can take 30 seconds or more."

// NewRunView starts the live view of a run. In a terminal it redraws every
// second, so the time keeps moving while the agent is slow to answer. sample
// is true for the demo, whose answers come at once: it leaves out the note
// about agents that run code.
//
// repeat is how many times each question is asked; 0 or 1 for once.
func NewRunView(w io.Writer, m Mode, agent string, total, concurrency, repeat int, sample bool) *RunView {
	v := &RunView{p: Printer{w, m}, total: total, conc: concurrency, start: time.Now(), now: time.Now, agent: agent, sample: sample, repeat: max(repeat, 1)}
	times := ""
	if v.repeat > 1 {
		times = fmt.Sprintf(", %d times each", v.repeat)
	}
	switch {
	case m.Animate:
		v.p.Blank()
		v.p.Line("Asking %s %d questions%s · %d at a time", m.Bold(agent), total, times, concurrency)
		v.p.Blank()
		v.tick(time.Second, v.draw)
	case sample:
		v.p.Raw("[....] asking %d questions%s.", total, times)
	default:
		v.p.Raw("[....] asking %d questions%s. Agents that run code can take 30 seconds or more each.", total, times)
		v.tick(PlainEvery, v.plainProgress)
	}
	return v
}

// Answered records one answer to a question asked more than once, before
// all of its answers are in. Questions asked once need only Add.
func (v *RunView) Answered() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.answers++
	if v.p.M.Animate {
		v.draw()
	}
}

// plainProgress is the line plain mode prints every PlainEvery.
func (v *RunView) plainProgress() {
	done := v.pass + v.fail + v.unclear
	el := DurationCompact(v.now().Sub(v.start).Round(time.Second))
	if v.repeat > 1 {
		v.p.Raw("[....] %d of %d answers in, %d of %d questions done, %s", v.answers, v.total*v.repeat, done, v.total, el)
		return
	}
	v.p.Raw("[....] %d of %d questions answered, %s", done, v.total, el)
}

// tick calls f every interval until Finish.
func (v *RunView) tick(every time.Duration, f func()) {
	v.stop, v.stopped = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(v.stopped)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-v.stop:
				return
			case <-t.C:
				v.mu.Lock()
				f()
				v.mu.Unlock()
			}
		}
	}()
}

// Add records one answer and redraws.
func (v *RunView) Add(l Latest) {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch l.Verdict {
	case "pass":
		v.pass++
	case "fail":
		v.fail++
	default:
		v.unclear++
	}
	v.latest = append(v.latest, l)
	if len(v.latest) > 4 {
		v.latest = v.latest[len(v.latest)-4:]
	}
	if v.p.M.Animate {
		v.draw()
	}
}

func (v *RunView) draw() {
	m := v.p.M
	if v.lines > 0 {
		fmt.Fprintf(v.p.W, "\x1b[%dA\x1b[J", v.lines)
	}
	done := v.pass + v.fail + v.unclear
	el := v.now().Sub(v.start)
	// With --repeat, progress counts single answers.
	got, all, unit := done, v.total, ""
	if v.repeat > 1 {
		got, all, unit = max(v.answers, done*v.repeat), v.total*v.repeat, " answers"
	}
	left := ""
	if got > 0 && got < all {
		rem := time.Duration(float64(el) / float64(got) * float64(all-got))
		left = " · about " + Duration(rem.Round(time.Second)) + " left"
	}
	n := 0
	// Each line is cut to the terminal's width: a line that wrapped would
	// take two rows, and the next redraw would leave old rows behind.
	line := func(format string, a ...any) {
		out := Fit(v.p.clean("  "+fmt.Sprintf(format, a...)), m.Width-1)
		if !m.Color {
			out = strings.Replace(out, "…", ".", 1)
		}
		fmt.Fprintln(v.p.W, out)
		n++
	}
	line("%s %d/%d%s   %s%s", m.Bar(got, all, 20), got, all, unit, Duration(el.Round(time.Second)), m.Grey(left))
	waiting := v.total - done
	waitWord := "waiting"
	if v.repeat > 1 {
		waitWord = "questions waiting"
	}
	line("%s %d  %s %d  %s %d%s", m.Ok(), v.pass, m.FailSym(), v.fail, m.Unclear(), v.unclear, m.Grey(fmt.Sprintf(" · %d %s", waiting, waitWord)))
	v.p.Blank()
	n++
	if done == 0 && got > 0 {
		line("%s", m.Grey(fmt.Sprintf("Waiting for every question's %d answers.", v.repeat)))
	} else if done == 0 && v.sample {
		line("%s", m.Grey("Waiting for the first answer."))
	} else if done == 0 && Columns(FirstAnswerNote) > m.Width-3 {
		// Too wide to fit: one sentence a line, so none of it is cut.
		for _, s := range strings.SplitAfter(FirstAnswerNote, ". ") {
			line("%s", m.Grey(strings.TrimSpace(s)))
		}
	} else if done == 0 {
		line("%s", m.Grey(FirstAnswerNote))
	} else {
		line("%s", m.Grey("latest"))
		for _, l := range v.latest {
			line("%s", latestLine(m, l))
		}
	}
	v.lines = n
}

func latestLine(m Mode, l Latest) string {
	sym := m.Ok()
	switch l.Verdict {
	case "fail":
		sym = m.FailSym()
	case "unclear":
		sym = m.Unclear()
	}
	q := Pad(Truncate(l.Question, 36), 37)
	switch l.Verdict {
	case "fail":
		return fmt.Sprintf("%s %s%s  %s", sym, q, l.Got, m.Grey("expected "+l.Expected))
	case "unclear":
		return fmt.Sprintf("%s %s%s", sym, q, m.Grey(l.Note))
	}
	return fmt.Sprintf("%s %s%s", sym, q, l.Got)
}

// Finish clears the live lines and prints how long it took.
func (v *RunView) Finish() time.Duration {
	if v.stop != nil {
		close(v.stop)
		<-v.stopped
		v.stop = nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	el := v.now().Sub(v.start)
	if v.p.M.Animate {
		if v.lines > 0 {
			fmt.Fprintf(v.p.W, "\x1b[%dA\x1b[J", v.lines)
			v.lines = 0
		}
	} else {
		v.p.Raw("[ok] done in %s", DurationCompact(el))
	}
	return el
}

// Cause is one row of "Why it failed".
type Cause struct {
	Count int
	Text  string
}

// Result is the result block at the end of a run.
type Result struct {
	Agent   string
	Score   int
	Delta   *int // change since the last run
	Since   string
	Pass    int
	Fail    int
	Unclear int
	// Ambiguous answers match another definition of a measure; with
	// FailOnAmbiguous they fail the run.
	Ambiguous       int
	FailOnAmbiguous bool
	Causes          []Cause
	GradeC          int
	Conflicts       int
	Skipped         int
	ReportPath      string
	Opened          bool
	Gate            int
	Files           []string // plain mode: every file written
	// Repeat is set only when each question was asked more than once.
	Repeat *Repeat
	// Phrasing is set only when run asked other phrasings (run --phrasings).
	Phrasing *Phrasing
}

// Phrasing is the phrasing part of a result, for run --phrasings.
type Phrasing struct {
	Checked   int // questions whose phrasings were compared
	Sensitive int // questions where another phrasing got a different answer
	Rate      int // phrasing consistency, as a percent of Checked
	FailOn    bool
	Questions []Flip // each sensitive question, with every phrasing's answer
}

// Repeat is the consistency part of a result, for run --repeat.
type Repeat struct {
	Runs       int // times each question was asked
	Asked      int
	RightEvery int
	Flipped    int
	FlipRate   int
	Max        int // --min-consistency: the highest flip rate allowed; below 0 for none
	Flips      []Flip
}

// Flip is a question whose runs gave different answers.
type Flip struct {
	Question string
	Answers  []string
}

// shownFlips is how many flipped questions the terminal lists.
const shownFlips = 5

func (r *Repeat) over() bool { return r.Max >= 0 && r.FlipRate > r.Max }

// ResultBlock draws the result. The green bar on the left marks it, and it's
// the only block like it in the whole CLI.
func ResultBlock(w io.Writer, m Mode, r Result) {
	p := Printer{w, m}
	if !m.Color && !m.Animate {
		resultPlain(p, r)
		return
	}
	bar := m.Green("┃")
	if !m.Color {
		bar = "|"
	}
	p.Blank()
	p.Line("%s %s", bar, m.Bold(r.Agent))
	p.Line("%s", bar)
	delta := ""
	if r.Delta != nil {
		d := *r.Delta
		switch {
		case d > 0:
			delta = "   " + m.Green(fmt.Sprintf("▲ %d since %s", d, r.Since))
		case d < 0:
			delta = "   " + m.Red(fmt.Sprintf("▼ %d since %s", -d, r.Since))
		default:
			delta = "   " + m.Grey("no change since "+r.Since)
		}
		if !m.Color {
			delta = strings.NewReplacer("▲", "up", "▼", "down").Replace(delta)
		}
	}
	p.Line("%s Score %s / 100%s", bar, m.Number(fmt.Sprint(r.Score)), delta)
	p.Line("%s %s %d pass   %s %d fail   %s %d unclear", bar, m.Ok(), r.Pass, m.FailSym(), r.Fail, m.Unclear(), r.Unclear)
	if r.Ambiguous > 0 {
		note := "matches another definition, see the report"
		if r.FailOnAmbiguous {
			note = "fails the run (--fail-on-ambiguous)"
		}
		p.Line("%s %s %d ambiguous   %s", bar, m.Unclear(), r.Ambiguous, m.Grey(note))
	}
	if rp := r.Repeat; rp != nil {
		rate := fmt.Sprintf("%d%%", rp.FlipRate)
		switch {
		case rp.over():
			rate = m.Red(rate) + m.Grey(fmt.Sprintf(" (allowed: %d%%)", rp.Max))
		case rp.Flipped > 0:
			rate = m.Number(rate)
		}
		p.Line("%s Asked %d times each. Right every time %s of %d   Flip rate %s", bar, rp.Runs, m.Number(fmt.Sprint(rp.RightEvery)), rp.Asked, rate)
	}
	if ph := r.Phrasing; ph != nil {
		rate := "-"
		if ph.Checked > 0 {
			rate = fmt.Sprintf("%d%%", ph.Rate)
		}
		if ph.Sensitive > 0 {
			rate = m.Number(rate)
		}
		note := ""
		if ph.FailOn && ph.Sensitive > 0 {
			note = "   " + m.Red("fails the run (--fail-on-phrasing)")
		}
		p.Line("%s Other phrasings: %d of %d gave a different answer   Phrasing consistency %s%s", bar, ph.Sensitive, ph.Checked, rate, note)
	}
	if ph := r.Phrasing; ph != nil && len(ph.Questions) > 0 {
		p.Blank()
		p.Line("%s", m.Bold(fmt.Sprintf("Different answers in other words (%d)", len(ph.Questions))))
		for i, f := range ph.Questions {
			if i == shownFlips {
				p.Line("  %s", m.Grey(fmt.Sprintf("... %d more in the report", len(ph.Questions)-shownFlips)))
				break
			}
			p.Line("  %s", f.Question)
			p.Line("  %s", m.Grey(strings.Join(f.Answers, " · ")))
		}
	}
	if rp := r.Repeat; rp != nil && len(rp.Flips) > 0 {
		p.Blank()
		p.Line("%s", m.Bold(fmt.Sprintf("Different answers between runs (%d)", len(rp.Flips))))
		for i, f := range rp.Flips {
			if i == shownFlips {
				p.Line("  %s", m.Grey(fmt.Sprintf("... %d more in the report", len(rp.Flips)-shownFlips)))
				break
			}
			p.Line("  %s", f.Question)
			p.Line("  %s", m.Grey(strings.Join(f.Answers, " · ")))
		}
	}
	if len(r.Causes) > 0 {
		p.Blank()
		p.Line("%s", m.Bold("Why it failed"))
		top := r.Causes
		if len(top) > 3 {
			top = top[:3]
		}
		maxC := top[0].Count
		for _, c := range top {
			n := c.Count * 11 / max(maxC, 1)
			if n < 1 {
				n = 1
			}
			block := strings.Repeat("█", n)
			if !m.Color {
				block = strings.Repeat("#", n)
			}
			p.Line("%s %s %s", Pad(m.Red(block), 12), Pad(fmt.Sprint(c.Count), 3), c.Text)
		}
	}
	p.Blank()
	var kept []string
	if r.GradeC > 0 {
		kept = append(kept, fmt.Sprintf("%d grade C", r.GradeC))
	}
	if r.Conflicts > 0 {
		kept = append(kept, plural(r.Conflicts, "source conflict"))
	}
	if r.Skipped > 0 {
		kept = append(kept, fmt.Sprintf("%d skipped", r.Skipped))
	}
	if len(kept) > 0 {
		p.Line("%s", m.Grey("Kept out of the score: "+strings.Join(kept, " · ")))
	}
	if r.ReportPath != "" {
		opened := ""
		if r.Opened {
			opened = " (opened)"
		}
		p.Line("%s Report %s%s", m.Arrow(), m.Blue(r.ReportPath), opened)
	}
	p.Blank()
}

func resultPlain(p Printer, r Result) {
	for _, f := range r.Files {
		p.Raw("wrote %s", f)
	}
	if r.Gate > 0 {
		if r.Score >= r.Gate {
			p.Raw("[ok] score %d is above gate %d", r.Score, r.Gate)
		} else {
			p.Raw("[fail] score %d is below gate %d", r.Score, r.Gate)
		}
	}
	line := fmt.Sprintf("score=%d pass=%d fail=%d unclear=%d gate=%d", r.Score, r.Pass, r.Fail, r.Unclear, r.Gate)
	if r.Ambiguous > 0 {
		if r.FailOnAmbiguous {
			p.Raw("[fail] %d ambiguous: answers match another definition of a measure", r.Ambiguous)
		} else {
			p.Raw("[note] %d ambiguous: answers match another definition of a measure", r.Ambiguous)
		}
		line += fmt.Sprintf(" ambiguous=%d", r.Ambiguous)
	}
	if rp := r.Repeat; rp != nil {
		p.Raw("asked %d times each: right every time %d of %d, flip rate %d%%", rp.Runs, rp.RightEvery, rp.Asked, rp.FlipRate)
		for _, f := range rp.Flips {
			p.Raw("flipped: %s (%s)", f.Question, strings.Join(f.Answers, ", "))
		}
		if rp.Max >= 0 {
			if rp.over() {
				p.Raw("[fail] flip rate %d%% is above %d%%", rp.FlipRate, rp.Max)
			} else {
				p.Raw("[ok] flip rate %d%% is within %d%%", rp.FlipRate, rp.Max)
			}
		}
		line += fmt.Sprintf(" repeat=%d flip_rate=%d", rp.Runs, rp.FlipRate)
	}
	if ph := r.Phrasing; ph != nil {
		p.Raw("other phrasings: %d of %d gave a different answer, phrasing consistency %d%%", ph.Sensitive, ph.Checked, ph.Rate)
		for _, f := range ph.Questions {
			p.Raw("phrasing-sensitive: %s (%s)", f.Question, strings.Join(f.Answers, ", "))
		}
		if ph.FailOn {
			if ph.Sensitive > 0 {
				p.Raw("[fail] %d phrasing-sensitive", ph.Sensitive)
			} else {
				p.Raw("[ok] no phrasing-sensitive question")
			}
		}
		line += fmt.Sprintf(" phrasing_sensitive=%d phrasing_rate=%d", ph.Sensitive, ph.Rate)
	}
	// The last line is always key=value, for scripts.
	p.Raw("%s", line)
}

// DiffView is the diff screen.
type DiffView struct {
	From, To  string // "Jan 27", "today"
	ScoreFrom int
	ScoreTo   int
	Fixed     []string
	Broken    []DiffBroken
	Unchanged int
	All       bool
	// FlipFrom and FlipTo are each run's flip rate, set when it asked each
	// question more than once (run --repeat).
	FlipFrom, FlipTo *int
	// Flipping are the questions that now give different answers between
	// runs but didn't before.
	Flipping []DiffFlip
}

// DiffFlip is a question that gave different answers between runs.
type DiffFlip struct {
	Question string
	Answers  string // each run's answer, joined
}

// flipText writes "8%", or "asked once" for a run without --repeat.
func flipText(rate *int) string {
	if rate == nil {
		return "asked once"
	}
	return fmt.Sprintf("%d%%", *rate)
}

// DiffBroken is a test that passed before and fails now.
type DiffBroken struct {
	Question string
	Was, Now string
}

// Diff draws the diff screen.
func Diff(w io.Writer, m Mode, d DiffView) {
	p := Printer{w, m}
	p.Blank()
	delta := d.ScoreTo - d.ScoreFrom
	arrow := ""
	switch {
	case delta > 0:
		arrow = m.Green(fmt.Sprintf("▲ %d", delta))
	case delta < 0:
		arrow = m.Red(fmt.Sprintf("▼ %d", -delta))
	default:
		arrow = m.Grey("no change")
	}
	if !m.Color {
		arrow = strings.NewReplacer("▲", "up", "▼", "down").Replace(arrow)
	}
	p.Line("%s %s %s     %d %s %s   %s", d.From, m.Arrow(), d.To, d.ScoreFrom, m.Arrow(), m.Number(fmt.Sprint(d.ScoreTo)), arrow)
	if d.FlipFrom != nil || d.FlipTo != nil {
		p.Line("%s", m.Grey(fmt.Sprintf("Flip rate %s %s %s", flipText(d.FlipFrom), m.Arrow(), flipText(d.FlipTo))))
	}
	p.Blank()
	if len(d.Fixed) > 0 {
		p.Line("%s %s", m.Ok(), m.Bold(fmt.Sprintf("Fixed (%d)", len(d.Fixed))))
		show := d.Fixed
		if !d.All && len(show) > 2 {
			show = show[:2]
		}
		for _, q := range show {
			p.Line("  %s", q)
		}
		if len(show) < len(d.Fixed) {
			p.Line("  %s", m.Grey(fmt.Sprintf("... %d more (--all)", len(d.Fixed)-len(show))))
		}
		p.Blank()
	}
	if len(d.Broken) > 0 {
		p.Line("%s %s", m.FailSym(), m.Bold(fmt.Sprintf("Newly broken (%d)", len(d.Broken))))
		for _, b := range d.Broken {
			p.Line("  %s", b.Question)
			p.Line("  %s", m.Grey(fmt.Sprintf("was %s   now %s", b.Was, b.Now)))
		}
		p.Blank()
	}
	if len(d.Flipping) > 0 {
		p.Line("%s %s", m.Unclear(), m.Bold(fmt.Sprintf("Now gives different answers between runs (%d)", len(d.Flipping))))
		for _, f := range d.Flipping {
			p.Line("  %s", f.Question)
			p.Line("  %s", m.Grey(f.Answers))
		}
		p.Blank()
	}
	p.Line("%s", m.Grey(fmt.Sprintf("%d unchanged", d.Unchanged)))
	p.Blank()
}
