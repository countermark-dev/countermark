// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

// historyRun is the full demo run with two tests marked as from query
// history: one that failed and one that passed.
func historyRun(t *testing.T) (*model.Run, string, string) {
	t.Helper()
	src := fullDemo(t)
	r := *src
	r.Tests = append([]model.Test(nil), src.Tests...)
	verdict := map[string]model.Verdict{}
	for _, res := range r.Results {
		verdict[res.TestID] = res.Verdict
	}
	var failed, passed string
	for i := range r.Tests {
		tt := &r.Tests[i]
		switch {
		case failed == "" && verdict[tt.ID] == model.Fail:
			failed = tt.ID
		case passed == "" && verdict[tt.ID] == model.Pass:
			passed = tt.ID
		default:
			continue
		}
		tt.Origin, tt.HistoryQueries, tt.Notes = model.OriginHistory, 40, model.HistoryNote(40)
	}
	if failed == "" || passed == "" {
		t.Fatal("the demo run has no failed or no passed test")
	}
	return &r, failed, passed
}

func TestHistoryMarkerInEveryFormat(t *testing.T) {
	r, failed, passed := historyRun(t)
	in := Input{Run: r, Currency: "$", Sample: true}
	v := Build(in)
	if v.FromHistory != 2 || v.HistoryQueries != 80 {
		t.Fatalf("view counts %d tests from history, %d queries", v.FromHistory, v.HistoryQueries)
	}

	var html bytes.Buffer
	if err := Write(&html, HTML, in); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "From query history: 2 tests, based on 80 queries from history") ||
		!strings.Contains(html.String(), "From query history, based on 40 queries from history") {
		t.Error("the HTML report has no history marker")
	}

	md := MarkdownText(v)
	if !strings.Contains(md, "From query history: 2 tests, based on 80 queries from history.") || !strings.Contains(md, "(from query history)") {
		t.Errorf("the Markdown report has no history marker:\n%s", md)
	}

	var js bytes.Buffer
	if err := Write(&js, JSON, in); err != nil {
		t.Fatal(err)
	}
	var j JSONReport
	if err := json.Unmarshal(js.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	if j.FromHistory == nil || j.FromHistory.Tests != 2 || j.FromHistory.Queries != 80 || j.FromHistory.Marker != "From query history" {
		t.Errorf("JSON from_history: %+v", j.FromHistory)
	}
	marked := 0
	for _, jt := range j.Tests {
		if jt.Origin == "history" {
			marked++
			if jt.HistoryQueries != 40 || jt.History != "based on 40 queries from history" || (jt.ID != failed && jt.ID != passed) {
				t.Errorf("JSON test %+v", jt)
			}
		}
	}
	if marked != 2 {
		t.Errorf("%d JSON tests marked, want 2", marked)
	}

	var ju bytes.Buffer
	if err := Write(&ju, JUnit, in); err != nil {
		t.Fatal(err)
	}
	var doc junitSuites
	if err := xml.Unmarshal(ju.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	set := doc.Suites[0]
	if set.Properties == nil || len(set.Properties.List) != 2 || set.Properties.List[0].Value != "2" {
		t.Errorf("JUnit suite properties: %+v", set.Properties)
	}
	marked = 0
	for _, c := range set.Cases {
		if c.Properties != nil {
			marked++
			if c.Properties.List[0].Value != "history" || c.Properties.List[1].Value != "From query history, based on 40 queries from history" {
				t.Errorf("JUnit case properties: %+v", c.Properties)
			}
		}
	}
	if marked != 2 {
		t.Errorf("%d JUnit cases marked, want 2", marked)
	}
}

func TestNoHistoryNoMarker(t *testing.T) {
	in := input(t)
	v := Build(in)
	if v.FromHistory != 0 {
		t.Fatal("the demo has no tests from history")
	}
	var html, js, ju bytes.Buffer
	_ = Write(&html, HTML, in)
	_ = Write(&js, JSON, in)
	_ = Write(&ju, JUnit, in)
	for name, s := range map[string]string{"html": html.String(), "json": js.String(), "junit": ju.String(), "md": MarkdownText(v)} {
		if strings.Contains(strings.ToLower(s), "query history") || strings.Contains(s, "from_history") {
			t.Errorf("%s mentions history with no tests from it", name)
		}
	}
}
