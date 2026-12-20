// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/trust"
)

var update = flag.Bool("update", false, "rewrite golden files")

var demoRun *model.Run

// fullDemo is a real `countermark demo --full` run, made once per test binary.
func fullDemo(t *testing.T) *model.Run {
	t.Helper()
	if demoRun != nil {
		return demoRun
	}
	p, err := demo.Prepare(context.Background(), demo.Full, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := p.Run(context.Background(), demo.RunOptions{Version: "0.1.0"})
	r.Duration = 6*time.Minute + 12*time.Second // the real time varies
	r.ID = "20270203-090000-demo-full"          // the real one comes from the clock
	r.Provenance = &model.Provenance{Version: "0.1.0", ConfigSHA256: strings.Repeat("c", 64), TestsSHA256: strings.Repeat("7", 64),
		Data: trust.Fingerprint(context.Background(), demo.NewEngine(), p.Tests)}
	demoRun = r
	return r
}

func input(t *testing.T) Input {
	return Input{Run: fullDemo(t), Currency: "$", Sample: true}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "golden", "report", name)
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
		t.Fatalf("%v (run go test ./internal/report -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file (run with -update if this is intended)", name)
	}
}

func TestViewOfFullDemo(t *testing.T) {
	v := Build(input(t))
	if v.Score != 81 || v.Scored != 164 || v.Counts.Fail != 24 {
		t.Fatalf("score %d, scored %d, fail %d; want 81, 164, 24", v.Score, v.Scored, v.Counts.Fail)
	}
	if len(v.Failures) != 24 {
		t.Errorf("%d failure cards, want 24", len(v.Failures))
	}
	sum := 0
	for _, c := range v.Causes {
		sum += c.Count
	}
	if sum != 24 || v.Causes[0].Width != 100 {
		t.Errorf("causes add up to %d, first width %d", sum, v.Causes[0].Width)
	}
	if len(v.Conflicts) != 1 {
		t.Errorf("%d conflicts, want 1", len(v.Conflicts))
	}
	if len(v.Weakest) == 0 || len(v.Weakest) > 4 {
		t.Errorf("%d weakest measures", len(v.Weakest))
	}
	for i := 1; i < len(v.Weakest); i++ {
		if v.Weakest[i].Percent < v.Weakest[i-1].Percent {
			t.Errorf("weakest measures out of order: %+v", v.Weakest)
		}
	}
	f := v.Failures[0]
	if f.Prompt == "" || !strings.Contains(f.Prompt, "countermark run --only failed") || f.Why == "" || f.Fix == "" {
		t.Errorf("first failure is missing its fix: %+v", f)
	}
	hl := false
	for _, f := range v.Failures {
		for _, s := range f.AgentQuery {
			hl = hl || s.Hl
		}
	}
	if !hl {
		t.Error("no failure highlights the wrong part of the agent's query")
	}
	if v.Subtitle == "" || !strings.Contains(v.Subtitle, "6m 12s") {
		t.Errorf("subtitle %q", v.Subtitle)
	}
}

func TestHTML(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, HTML, input(t)); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{"SalesAgent", ">81<", "133 pass", "Why it failed", "Weakest measures", "Copy fix prompt",
		`class="hl"`, "source conflict", `id="search"`, "Export JSON", "Copy as Markdown", "sample data"} {
		if !strings.Contains(s, want) {
			t.Errorf("report is missing %q", want)
		}
	}
	if n := strings.Count(s, "Copy fix prompt"); n != 24 {
		t.Errorf("%d fix prompt buttons, want one per failure (24)", n)
	}
	noNetwork(t, s)
	golden(t, "full-demo.html", b.Bytes())
}

// noNetwork checks the page loads nothing from anywhere.
func noNetwork(t *testing.T, s string) {
	t.Helper()
	for _, re := range []string{`(?i)<(script|img|link|iframe)[^>]+(src|href)=`, `(?i)url\(\s*['"]?https?:`, `(?i)@import`, `(?i)fetch\(`, `(?i)XMLHttpRequest`} {
		if m := regexp.MustCompile(re).FindString(s); m != "" {
			t.Errorf("report loads something from outside: %q", m)
		}
	}
}

func TestHTMLEscapes(t *testing.T) {
	r := *fullDemo(t)
	r.Agent.Name = `<script>alert(1)</script>`
	tests := append([]model.Test(nil), r.Tests...)
	tests[0].Question = `What about "</pre><script>x()</script>"?`
	r.Tests = tests
	var b bytes.Buffer
	if err := Write(&b, HTML, Input{Run: &r}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "<script>alert") || strings.Contains(b.String(), "<script>x()") {
		t.Error("text from a run was not escaped")
	}
}

func TestHTMLSizeFor500Tests(t *testing.T) {
	r := big(500)
	var b bytes.Buffer
	if err := Write(&b, HTML, Input{Run: r, Currency: "$"}); err != nil {
		t.Fatal(err)
	}
	if b.Len() >= 1<<20 {
		t.Errorf("report for 500 tests is %d bytes, want under 1 MB", b.Len())
	}
	t.Logf("500 tests: %d KB", b.Len()/1024)
}

// big makes a run with n tests, a third of them failing with long replies and queries.
func big(n int) *model.Run {
	r := &model.Run{Version: "0.1.0", Agent: model.AgentInfo{Name: "BigAgent", Platform: "HTTP agent"}, Headline: []model.Grade{"A", "B"},
		Tolerance: "0.5%", StartedAt: time.Date(2027, 2, 3, 9, 0, 0, 0, time.UTC), Duration: time.Hour}
	q := "EVALUATE ROW(\"v\",\n  CALCULATE([Revenue],\n    'Product'[Category] = \"Bikes\",\n    'Date'[Year] = 2025))"
	for i := 0; i < n; i++ {
		v := 1234567.89 + float64(i)
		t := model.Test{ID: fmt.Sprintf("t-%04d", i+1), Grade: model.GradeA, Source: "semantic-model:Sales", Kind: "filtered",
			Question: fmt.Sprintf("What was revenue for product line number %d in fiscal year 2025?", i), Query: &model.Query{Measure: "Revenue"},
			QueryText: q, Unit: model.UnitCurrency, Expected: model.NumAnswer(v), ComputedBy: "powerbi-dax"}
		res := model.Result{TestID: t.ID, Question: t.Question, Verdict: model.Pass, Got: model.NumAnswer(v)}
		if i%3 == 0 {
			res.Verdict, res.Got = model.Fail, model.NumAnswer(v*1.05)
			res.Reply = strings.Repeat("The product line brought in a lot of money that year. ", 4)
			res.AgentQuery = strings.Replace(q, "[Revenue]", "SUM(Sales[SalesAmount])", 1)
			res.Diff = []model.Span{{Start: 37, End: 60}}
			res.Cause, res.CauseAgent, res.CauseRight, res.OffBy = "wrong-measure", "Sales Amount", "Revenue", 0.05
		}
		r.Tests = append(r.Tests, t)
		r.Results = append(r.Results, res)
		if res.Verdict == model.Pass {
			r.Counts.Pass++
		} else {
			r.Counts.Fail++
		}
	}
	r.Score = r.Counts.Pass * 100 / n
	return r
}

func TestMarkdownAndJSON(t *testing.T) {
	var md, js bytes.Buffer
	if err := Write(&md, Markdown, input(t)); err != nil {
		t.Fatal(err)
	}
	if err := Write(&js, JSON, input(t)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md.String(), "**Score 81 / 100**") || !strings.Contains(md.String(), "| Why it failed |") {
		t.Errorf("markdown:\n%s", md.String())
	}
	var j JSONReport
	if err := json.Unmarshal(js.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	if j.Format != 1 || j.Score != 81 || len(j.Causes) == 0 || !j.Sample {
		t.Errorf("json: format %d score %d causes %d", j.Format, j.Score, len(j.Causes))
	}
	golden(t, "full-demo.md", md.Bytes())
	golden(t, "full-demo.json", js.Bytes())
}

func TestJUnit(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, JUnit, input(t)); err != nil {
		t.Fatal(err)
	}
	var doc junitSuites
	if err := xml.Unmarshal(b.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	// Unclear answers count as failures; grade C and conflicts are skipped.
	if doc.Failures != 24+7 || doc.Errors != 0 || doc.Skipped == 0 {
		t.Errorf("junit: %d failures, %d errors, %d skipped", doc.Failures, doc.Errors, doc.Skipped)
	}
	golden(t, "full-demo.junit.xml", b.Bytes())
}

func TestSinceLastRun(t *testing.T) {
	cur := fullDemo(t)
	prev := *cur
	prev.Score = 77
	prev.StartedAt = time.Date(2027, 1, 27, 9, 0, 0, 0, time.UTC)
	prev.Results = append([]model.Result(nil), cur.Results...)
	flipped := 0
	for i := range prev.Results {
		if prev.Results[i].Verdict == model.Pass && flipped < 3 {
			prev.Results[i].Verdict = model.Fail
			flipped++
		}
	}
	v := Build(Input{Run: cur, Previous: &prev})
	if v.Delta == nil || *v.Delta != 4 || v.SinceDate != "Jan 27" {
		t.Fatalf("delta %v since %q", v.Delta, v.SinceDate)
	}
	if v.Since.Fixed != 3 || v.Since.Broken != 0 {
		t.Errorf("since: %+v", v.Since)
	}
}

func TestBadge(t *testing.T) {
	for s, want := range map[int]string{100: "#0B6E4F", 85: "#0B6E4F", 84: "#B54708", 70: "#B54708", 69: "#B42318", 0: "#B42318"} {
		if got := BadgeColor(s); got != want {
			t.Errorf("BadgeColor(%d) = %s, want %s", s, got, want)
		}
	}
	b := Badge(81)
	if !bytes.Contains(b, []byte("81/100")) || xml.Unmarshal(b, new(struct{})) != nil {
		t.Errorf("badge:\n%s", b)
	}
}

func TestSegments(t *testing.T) {
	got := segments("abcdef", []model.Span{{Start: 4, End: 5}, {Start: 1, End: 3}, {Start: 2, End: 9}})
	want := []Seg{{"a", false}, {"bc", true}, {"d", false}, {"e", true}, {"f", false}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("segments = %v, want %v", got, want)
	}
}

func TestParseFormat(t *testing.T) {
	for in, want := range map[string]Format{"html": HTML, "MD": Markdown, "markdown": Markdown, "json": JSON, "junit": JUnit} {
		if got, err := ParseFormat(in); err != nil || got != want {
			t.Errorf("ParseFormat(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := ParseFormat("pdf"); err == nil {
		t.Error("pdf accepted")
	}
}
