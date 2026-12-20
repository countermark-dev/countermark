// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package ui

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite golden files")

var modes = map[string]Mode{"color": {Color: true, Animate: true, Width: 80}, "plain": Plain}

// golden compares output with testdata/golden/ui/<name>.<mode>.txt.
func golden(t *testing.T, name, mode string, got []byte) {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "golden", "ui", name+"."+mode+".txt")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/ui -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s.%s differs from the golden file (run with -update if this is intended)\ngot:\n%s\nwant:\n%s", name, mode, got, want)
	}
}

func forModes(t *testing.T, name string, draw func(w *bytes.Buffer, m Mode)) {
	for mode, m := range modes {
		var b bytes.Buffer
		draw(&b, m)
		golden(t, name, mode, b.Bytes())
	}
}

func TestHelp(t *testing.T) {
	forModes(t, "01-help", func(w *bytes.Buffer, m Mode) { Help(w, m, "0.1.0") })
}

func TestInitFound(t *testing.T) {
	forModes(t, "03-init-found", func(w *bytes.Buffer, m Mode) {
		InitFound(w, m, "analyst@contoso.com", "Found workspace Northwind Sales, agent SalesAgent", []FoundSource{
			{"A", "Sales semantic model", "41 measures · 18 columns"},
			{"A", "Example queries on agent", "12 queries"},
			{"C", "SalesLakehouse.orders", "table mode (not scored)"},
		})
	})
}

func TestDoctor(t *testing.T) {
	forModes(t, "04-doctor", func(w *bytes.Buffer, m Mode) {
		Doctor(w, m, "SalesAgent", []Check{
			{Name: "Agent reachable", OK: true, Detail: "320 ms"},
			{Name: "Semantic model: Read + Build", OK: true},
			{Name: "Tenant allows executeQueries API", OK: true},
			{Name: "Lakehouse SQL endpoint reachable", OK: true},
			{Name: "Signed in as a service principal", Warn: true, Why: "Models with row-level security can't be queried this way.", Fix: "sign in as a user:", Command: "countermark init --auth user"},
			{Name: "Example queries: can't read agent definition", Why: "You need Contributor on the workspace to read them.", Fix: "ask an admin, or skip them:", Command: "countermark init --force --no-discovery",
				Note: "You can still run. 12 tests from example queries will be skipped."},
		})
	})
}

func TestGenSteps(t *testing.T) {
	forModes(t, "05-gen", func(w *bytes.Buffer, m Mode) {
		clock := time.Date(2027, 1, 12, 9, 14, 0, 0, time.UTC)
		s := NewSteps(w, m, "Writing tests for SalesAgent", "running DAX on Power BI")
		s.now = func() time.Time { return clock }
		s.Start("Reading the model")
		s.Done("Reading the model", "41 measures, 4 date columns")
		s.Start("Sampling real values")
		s.Done("Sampling real values", "Bikes, Canada, 2025, Q3 ...")
		s.Start("Writing questions")
		s.Done("Writing questions", "176 questions, 3 ways each")
		s.Start("Getting right answers")
		clock = clock.Add(40 * time.Second)
		s.Progress(131, 176)
		s.Done("Getting right answers", "176 right answers")
	})
}

func TestRunLive(t *testing.T) {
	forModes(t, "06-run-live", func(w *bytes.Buffer, m Mode) {
		v := NewRunView(w, m, "SalesAgent", 6, 4, 1, false)
		start := time.Date(2027, 1, 12, 9, 14, 0, 0, time.UTC)
		v.start = start
		v.now = func() time.Time { return start.Add(3 * time.Second) }
		v.Add(Latest{Verdict: "pass", Question: "Orders from Canada last month", Got: "1,204"})
		v.Add(Latest{Verdict: "fail", Question: "Gross margin for Q3", Got: "41.2%", Expected: "38.9%"})
		v.Add(Latest{Verdict: "pass", Question: "Average order value in 2025", Got: "$198.40"})
		v.Add(Latest{Verdict: "unclear", Question: "Top 3 products by returns", Note: "no number in reply"})
		v.now = func() time.Time { return start.Add(6*time.Minute + 41*time.Second) }
		v.Finish()
	})
}

func TestResult(t *testing.T) {
	four := 4
	forModes(t, "07-result", func(w *bytes.Buffer, m Mode) {
		ResultBlock(w, m, Result{
			Agent: "SalesAgent", Score: 81, Delta: &four, Since: "Jan 27", Pass: 133, Fail: 24, Unclear: 7,
			Causes: []Cause{
				{11, `wrong measure (Sales Amount ≠ Revenue)`},
				{6, "fiscal year read as calendar year"},
				{4, `filter value ("UK" ≠ "United Kingdom")`},
				{1, "units"},
			},
			GradeC: 12, Conflicts: 1, ReportPath: "./countermark-report.html", Opened: true, Gate: 75,
			Files: []string{"countermark-report.html", "countermark-results.json", "countermark-junit.xml"},
		})
	})
}

func TestDiff(t *testing.T) {
	forModes(t, "08-diff", func(w *bytes.Buffer, m Mode) {
		fixed := []string{"Revenue for Bikes in 2025", "Revenue by country, Q4"}
		for i := 0; i < 10; i++ {
			fixed = append(fixed, "another fixed question")
		}
		Diff(w, m, DiffView{From: "Jan 27", To: "today", ScoreFrom: 81, ScoreTo: 88, Fixed: fixed,
			Broken: []DiffBroken{{"Returns rate for Helmets this year", "2.1%", "2,100 units"}}, Unchanged: 163})
	})
}

func TestError(t *testing.T) {
	forModes(t, "09-error", func(w *bytes.Buffer, m Mode) {
		p := Printer{w, m}
		p.Blank()
		p.Problem(Problem{
			What: "Can't reach Genie",
			Why: []string{"Databricks said: 429 Too Many Requests", "Genie allows a limited number of questions per minute",
				"per workspace. I retried 5 times over 2 minutes."},
			Fixes: []Fix{{"Fix", "run slower:", "countermark run --concurrency 1"}, {"Or", "pick up later:", "countermark run --resume"}},
			Note:  "88 of 140 answers saved. Nothing was lost.",
		})
	})
}

func TestPlainHasNoEscapes(t *testing.T) {
	var b bytes.Buffer
	Help(&b, Plain, "0.1.0")
	ResultBlock(&b, Plain, Result{Agent: "x", Score: 50})
	Doctor(&b, Plain, "x", []Check{{Name: "a", OK: true}, {Name: "b", Warn: true}})
	if strings.Contains(b.String(), "\x1b") {
		t.Error("plain mode wrote escape codes")
	}
	for _, r := range b.String() {
		if r > 127 {
			t.Errorf("plain mode wrote %q", r)
		}
	}
}

func TestHelpers(t *testing.T) {
	if got := Duration(372 * time.Second); got != "6m 12s" {
		t.Errorf("Duration = %q", got)
	}
	if got := Duration(320 * time.Millisecond); got != "320 ms" {
		t.Errorf("Duration = %q", got)
	}
	if got := DurationCompact(401 * time.Second); got != "6m41s" {
		t.Errorf("DurationCompact = %q", got)
	}
	if got := Plain.Bar(5, 10, 10); got != "[#####-----]" {
		t.Errorf("Bar = %q", got)
	}
	if got := Rich.Bar(15, 20, 20); got != "▰▰▰▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱▱" {
		t.Errorf("Bar = %q", got)
	}
	if VisibleLen(Rich.Green("abc")) != 3 || Truncate("abcdef", 4) != "abc…" {
		t.Error("VisibleLen or Truncate")
	}
}

// A failed or warned check shows its detail, why, and the fix, with or
// without a command to run.
func TestDoctorShowsWhyAndFix(t *testing.T) {
	var b strings.Builder
	Doctor(&b, Plain, "x", []Check{
		{Name: "Agent answers", Detail: "Foundry answered HTTP 429", Fix: "Lower run.concurrency."},
		{Name: "Signed in", Warn: true, Detail: "token expired", Why: "The sign-in timed out.", Fix: "Sign in again:", Command: "countermark doctor"},
	})
	out := b.String()
	for _, want := range []string{"Foundry answered HTTP 429", "Fix: Lower run.concurrency.", "token expired", "The sign-in timed out.", "Fix: Sign in again: countermark doctor"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// Before the first answer, the live run keeps its clock moving and says
// what it's waiting for.
func TestRunLiveBeforeFirstAnswer(t *testing.T) {
	var b syncBuffer
	m := Mode{Animate: true, Width: 100}
	v := &RunView{p: Printer{&b, m}, total: 6, conc: 4, start: time.Now(), now: time.Now, agent: "SalesAgent", repeat: 1}
	v.tick(5*time.Millisecond, v.draw)
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(b.String(), FirstAnswerNote) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	v.Finish()
	if !strings.Contains(b.String(), FirstAnswerNote) || !strings.Contains(b.String(), "0/6") {
		t.Errorf("no redraw before the first answer:\n%q", b.String())
	}
}

func TestWaiting(t *testing.T) {
	var plain bytes.Buffer
	w := StartWaiting(&plain, Plain, "Asking the agent a test question.")
	w.Stop()
	if plain.String() != "[....] Asking the agent a test question.\n" {
		t.Errorf("plain: %q", plain.String())
	}

	var b syncBuffer
	x := StartWaiting(&b, Mode{Animate: true, Width: 80}, "Asking the agent a test question.")
	x.now = func() time.Time { return x.start.Add(12 * time.Second) }
	x.draw()
	x.Stop()
	x.Stop()
	out := b.String()
	if !strings.Contains(out, "Asking the agent a test question. 12s") || !strings.HasSuffix(out, "\r\x1b[K") || strings.Contains(out, "\n") {
		t.Errorf("animated: %q", out)
	}
}

// syncBuffer is a bytes.Buffer safe for a writer goroutine and a reader.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestResultRepeat(t *testing.T) {
	forModes(t, "07-result-repeat", func(w *bytes.Buffer, m Mode) {
		flips := []Flip{
			{"Revenue for Bikes in 2025?", []string{"$4.2M", "$3.9M", "$4.2M"}},
			{"Returns rate for Helmets this year?", []string{"2.1%", "2,100 units", "2.1%"}},
		}
		for i := 0; i < 5; i++ {
			flips = append(flips, Flip{"another flipped question", []string{"1", "2", "1"}})
		}
		ResultBlock(w, m, Result{
			Agent: "SalesAgent", Score: 76, Pass: 125, Fail: 32, Unclear: 7,
			Causes:     []Cause{{11, "wrong measure"}, {7, "different answers between runs"}},
			ReportPath: "./countermark-report.html", Gate: 75,
			Repeat: &Repeat{Runs: 3, Asked: 164, RightEvery: 125, Flipped: 7, FlipRate: 4, Max: 2, Flips: flips},
		})
	})
}

func TestDiffRepeat(t *testing.T) {
	forModes(t, "08-diff-repeat", func(w *bytes.Buffer, m Mode) {
		from, to := 1, 4
		Diff(w, m, DiffView{From: "Jan 27", To: "today", ScoreFrom: 81, ScoreTo: 79,
			Broken:    []DiffBroken{{"Revenue for Bikes in 2025?", "$4.2M · $4.2M · $4.2M", "$4.2M · $3.9M · $4.2M"}},
			Unchanged: 163, FlipFrom: &from, FlipTo: &to,
			Flipping: []DiffFlip{{"Revenue for Bikes in 2025?", "$4.2M · $3.9M · $4.2M"}}})
	})
}

func TestRunLiveRepeat(t *testing.T) {
	forModes(t, "06-run-live-repeat", func(w *bytes.Buffer, m Mode) {
		v := NewRunView(w, m, "Sales Agent", 40, 4, 3, false)
		start := time.Date(2027, 1, 12, 9, 14, 0, 0, time.UTC)
		v.start = start
		v.now = func() time.Time { return start.Add(2 * time.Minute) }
		// Four questions are under way: answers move the count before any
		// question has all three.
		for i := 0; i < 6; i++ {
			v.Answered()
		}
		v.now = func() time.Time { return start.Add(4 * time.Minute) }
		v.Answered()
		v.Add(Latest{Verdict: "pass", Question: "Orders from Canada last month", Got: "1,204"})
		v.now = func() time.Time { return start.Add(31*time.Minute + 5*time.Second) }
		v.Finish()
	})
}

// TestPlainProgress: in plain mode a long run prints a progress line every
// PlainEvery, so CI logs never go quiet for long.
func TestPlainProgress(t *testing.T) {
	old := PlainEvery
	PlainEvery = 20 * time.Millisecond
	defer func() { PlainEvery = old }()
	var mu sync.Mutex
	var b bytes.Buffer
	w := lockedWriter{&mu, &b}
	v := NewRunView(w, Plain, "Sales Agent", 40, 4, 3, false)
	v.Answered()
	v.Answered()
	time.Sleep(120 * time.Millisecond)
	v.Finish()
	mu.Lock()
	out := b.String()
	mu.Unlock()
	if !strings.Contains(out, "[....] asking 40 questions, 3 times each.") || !strings.Contains(out, "[....] 2 of 120 answers in, 0 of 40 questions done") {
		t.Fatalf("plain progress:\n%s", out)
	}
	var once bytes.Buffer
	v = NewRunView(&once, Plain, "Sales Agent", 10, 4, 1, false)
	v.Add(Latest{Verdict: "pass"})
	time.Sleep(60 * time.Millisecond)
	v.Finish()
	if !strings.Contains(once.String(), "[....] 1 of 10 questions answered") {
		t.Fatalf("plain progress, asked once:\n%s", once.String())
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// TestRunLiveFitsNarrowTerminal: no live line may be wider than the
// terminal. A line that wraps takes two rows, so the cursor-up of the next
// redraw comes up short and old progress lines stack on screen. Seen live in
// a 108-column terminal with a long failed answer.
func TestRunLiveFitsNarrowTerminal(t *testing.T) {
	for _, width := range []int{40, 60, 80, 108} {
		for _, color := range []bool{false, true} {
			var b bytes.Buffer
			m := Mode{Color: color, Animate: true, Width: width}
			v := &RunView{p: Printer{&b, m}, total: 40, conc: 4, start: time.Now(), now: time.Now, agent: "Sales Agent", repeat: 3}
			v.draw() // before the first answer: the long note
			v.Add(Latest{Verdict: "fail", Question: "What were the top 3 productnames by customers in 2025?",
				Got: "Locks 1, Accessories 3", Expected: "Locks 1, Accessories 1, Accessories 3"})
			v.Add(Latest{Verdict: "unclear", Question: "どの製品カテゴリーの売上が2025年に最も多かったですか", Note: "the agent's reply had no number in it at all"})
			v.Add(Latest{Verdict: "pass", Question: "Revenue last month?", Got: "$997,602.64"})
			v.draw()
			// Between redraws, the cursor must go up exactly as many rows as
			// were printed.
			printed := 0
			for _, chunk := range strings.SplitAfter(b.String(), "\n") {
				if up := cursorUp.FindStringSubmatch(chunk); up != nil {
					if n, _ := strconv.Atoi(up[1]); n != printed {
						t.Errorf("width %d, colour %v: cursor up %d after %d rows", width, color, n, printed)
					}
					printed = 0
				}
				row := cursorUp.ReplaceAllString(strings.TrimSuffix(chunk, "\n"), "")
				if c := Columns(row); c >= width {
					t.Errorf("width %d, colour %v: a %d-column line would wrap: %q", width, color, c, row)
				}
				if strings.HasSuffix(chunk, "\n") {
					printed++
				}
			}
		}
	}
}

var cursorUp = regexp.MustCompile(`\x1b\[(\d+)A\x1b\[J`)

func TestFit(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"short", 10, "short"},
		{"exactly ten", 11, "exactly ten"},
		{"a longer line here", 8, "a longe…"},
		{"\x1b[31mred text here\x1b[0m", 6, "\x1b[31mred t…\x1b[0m"},
		{"売上が最も多い", 6, "売上…"},
	} {
		if got := Fit(c.in, c.n); got != c.want {
			t.Errorf("Fit(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
		if Columns(Fit(c.in, c.n)) > c.n {
			t.Errorf("Fit(%q, %d) is %d columns", c.in, c.n, Columns(Fit(c.in, c.n)))
		}
	}
}
