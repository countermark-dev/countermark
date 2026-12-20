// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/model"
)

// phrasingDemo is the quick demo asked with up to 2 other phrasings of each
// question. The sample agent writes numbers another way for other
// phrasings, and reads one casual question with the wrong measure.
func phrasingDemo(t *testing.T) *model.Run {
	t.Helper()
	p, err := demo.Prepare(context.Background(), demo.Quick, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := p.Run(context.Background(), demo.RunOptions{Version: "0.4.0", Phrasings: 2})
	return r
}

func TestPhrasingView(t *testing.T) {
	r := phrasingDemo(t)
	if r.Phrasings != 2 {
		t.Fatalf("run phrasings %d", r.Phrasings)
	}
	for _, in := range []Input{{Run: r, Currency: "$"}, {Run: r, Currency: "$", FailOnPhrasing: true}} {
		v := Build(in)
		p := v.Phrasing
		if p == nil || p.Max != 2 || p.Checked < 20 || p.Sensitive != 1 || len(p.Questions) != 1 || p.Passed == in.FailOnPhrasing || p.Gate != in.FailOnPhrasing {
			t.Fatalf("phrasing view: %+v", p)
		}
		if p.Rate != (100*(p.Checked-1)+p.Checked/2)/p.Checked {
			t.Errorf("rate %d for 1 of %d", p.Rate, p.Checked)
		}
		q := p.Questions[0]
		if len(q.Phrasing) != 3 || !q.Phrasing[0].Main || q.Phrasing[1].Differs || !q.Phrasing[2].Differs || q.Phrasing[0].Said == q.Phrasing[2].Said {
			t.Errorf("sensitive question: %+v", q)
		}
		// The verdict stays the main question's: the demo agent gets it right.
		if q.Verdict != "pass" {
			t.Errorf("verdict %s", q.Verdict)
		}
	}

	in := Input{Run: r, Currency: "$", FailOnPhrasing: true}
	var html, md, js, ju bytes.Buffer
	for f, b := range map[Format]*bytes.Buffer{HTML: &html, Markdown: &md, JSON: &js, JUnit: &ju} {
		if err := Write(b, f, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"Asked in other words", "Phrasing consistency", "Phrasing-sensitive", "different in other words", "fail on phrasing"} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("html has no %q", want)
		}
	}
	for _, want := range []string{"Other phrasings asked: up to 2 per question.", "**Phrasing consistency:**", "| Phrasing-sensitive | Asked as | Agent said |", "(different)", "Fail on phrasing: **failed**."} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown has no %q", want)
		}
	}
	var j JSONReport
	if err := json.Unmarshal(js.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	if j.Phrasings == nil || j.Phrasings.Sensitive != 1 || !j.Phrasings.FailOn || j.Phrasings.Passed || len(j.Phrasings.Questions) != 1 || len(j.Phrasings.Questions[0].Asked) != 3 {
		t.Fatalf("json phrasings: %+v", j.Phrasings)
	}
	sensitive := 0
	for _, tt := range j.Tests {
		if tt.PhrasingSensitive {
			sensitive++
			if tt.ID != j.Phrasings.Questions[0].ID || len(tt.Phrasings) != 2 {
				t.Errorf("json test %s: %+v", tt.ID, tt.Phrasings)
			}
		}
	}
	if sensitive != 1 {
		t.Errorf("%d phrasing-sensitive tests in the json", sensitive)
	}
	var doc junitSuites
	if err := xml.Unmarshal(ju.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range doc.Suites[0].Cases {
		if c.Failure != nil && c.Failure.Type == "phrasing" {
			found = true
			if !strings.Contains(c.Failure.Body, "(different)") {
				t.Errorf("junit body: %q", c.Failure.Body)
			}
		}
	}
	if !found {
		t.Error("with --fail-on-phrasing, junit has no phrasing failure")
	}

	// Without the gate, JUnit notes it and fails nothing more.
	ju.Reset()
	if err := Write(&ju, JUnit, Input{Run: r, Currency: "$"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ju.String(), `type="phrasing"`) || !strings.Contains(ju.String(), "<system-out>Phrasing-sensitive.") {
		t.Errorf("junit without the gate:\n%s", ju.String())
	}
}

// A run that asked no other phrasings shows nothing about them anywhere.
func TestNoPhrasingSection(t *testing.T) {
	in := input(t)
	var html, md, js, ju bytes.Buffer
	for f, b := range map[Format]*bytes.Buffer{HTML: &html, Markdown: &md, JSON: &js, JUnit: &ju} {
		if err := Write(b, f, in); err != nil {
			t.Fatal(err)
		}
	}
	for name, s := range map[string]string{"html": html.String(), "md": md.String(), "json": js.String(), "junit": ju.String()} {
		for _, bad := range []string{"other words", "Phrasing", "phrasing"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s has %q", name, bad)
			}
		}
	}
}
