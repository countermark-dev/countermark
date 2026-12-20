// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/gen"
)

type phrasingJSON struct {
	Score     int `json:"score"`
	Phrasings *struct {
		Max       int  `json:"max_per_question"`
		Checked   int  `json:"checked"`
		Sensitive int  `json:"sensitive"`
		Rate      int  `json:"consistency_rate"`
		FailOn    bool `json:"fail_on_phrasing"`
		Passed    bool `json:"passed"`
		Questions []struct {
			ID      string `json:"id"`
			Verdict string `json:"verdict"`
			Asked   []struct {
				Question string `json:"question"`
				Got      string `json:"got"`
				Main     bool   `json:"main"`
				Differs  bool   `json:"differs"`
			} `json:"asked"`
		} `json:"sensitive_questions"`
	} `json:"phrasings"`
	Tests []struct {
		ID        string `json:"id"`
		Verdict   string `json:"verdict"`
		Phrasings []struct {
			Question string `json:"question"`
			Got      string `json:"got"`
		} `json:"phrasings"`
		PhrasingSensitive bool `json:"phrasing_sensitive"`
	} `json:"tests"`
}

// TestPhrasings: the sample agent writes numbers another way when a
// question is worded another way, which is still the same answer, and
// reads one casual question with the wrong measure, which isn't.
func TestPhrasings(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "init", "--yes", "--agent", "demo"); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}
	tests, err := gen.ReadTests(gen.DefaultTestsPath)
	if err != nil {
		t.Fatal(err)
	}
	asked, others := 0, 0
	for _, tt := range tests {
		if tt.Status == "" {
			asked++
			others += min(2, len(tt.Phrasings))
		}
	}

	// Asked once, as written: nothing about phrasings.
	r := cm(t, "run", "--gate", "0", "--json")
	if r.code != 0 || strings.Contains(r.out, `"phrasings"`) || strings.Contains(r.out, "phrasing_sensitive") {
		t.Fatalf("run: %d\n%s", r.code, r.err)
	}
	var once phrasingJSON
	if err := json.Unmarshal([]byte(r.out), &once); err != nil {
		t.Fatal(err)
	}

	r = cm(t, "run", "--phrasings", "2", "--gate", "0", "--json")
	if r.code != 0 {
		t.Fatalf("run --phrasings 2: %d\n%s", r.code, r.err)
	}
	if want := questionCount(asked, 1, others); !strings.Contains(r.err, want) || !strings.Contains(want, "other phrasings of them") {
		t.Errorf("the count says no %q:\n%s", want, r.err)
	}
	var got phrasingJSON
	if err := json.Unmarshal([]byte(r.out), &got); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	p := got.Phrasings
	if p == nil || p.Max != 2 || p.Checked == 0 || p.Sensitive != 1 || len(p.Questions) != 1 || p.FailOn || !p.Passed {
		t.Fatalf("phrasings: %+v", p)
	}
	q := p.Questions[0]
	if len(q.Asked) != 3 || !q.Asked[0].Main || !q.Asked[2].Differs || q.Asked[1].Differs {
		t.Errorf("sensitive question: %+v", q)
	}
	// The verdict and the score are the main question's.
	if got.Score != once.Score || q.Verdict != "pass" {
		t.Errorf("score %d, asked once %d; verdict %s", got.Score, once.Score, q.Verdict)
	}
	html, _ := os.ReadFile("countermark-report.html")
	if !strings.Contains(string(html), "Asked in other words") || !strings.Contains(string(html), "Phrasing consistency") {
		t.Error("the report has no phrasing section")
	}

	// Plain output and the key=value line.
	r = cm(t, "run", "--phrasings", "2", "--gate", "0")
	if r.code != 0 || !strings.Contains(r.out, "phrasing-sensitive: ") ||
		!regexp.MustCompile(`phrasing_sensitive=1 phrasing_rate=\d+$`).MatchString(lastLine(r.out)) {
		t.Fatalf("plain: %d\n%s", r.code, r.out)
	}

	// --fail-on-phrasing fails the run, exit 1.
	if r = cm(t, "run", "--phrasings", "2", "--fail-on-phrasing", "--gate", "0"); r.code != ExitBelowGate || !strings.Contains(r.out, "[fail] 1 phrasing-sensitive") {
		t.Fatalf("--fail-on-phrasing: %d\n%s", r.code, r.out)
	}
	// Only the first phrasing, the short one, gets the same answer: it passes.
	if r = cm(t, "run", "--phrasings", "1", "--fail-on-phrasing", "--gate", "0"); r.code != 0 || !strings.Contains(r.out, "[ok] no phrasing-sensitive question") {
		t.Fatalf("--phrasings 1 --fail-on-phrasing: %d\n%s", r.code, r.out)
	}

	// Mistakes in the flags.
	if r = cm(t, "run", "--fail-on-phrasing"); r.code != ExitConfig || !strings.Contains(r.err, "needs --phrasings") {
		t.Errorf("--fail-on-phrasing alone: %d %s", r.code, r.err)
	}
	if r = cm(t, "run", "--phrasings", "11"); r.code != ExitConfig || !strings.Contains(r.err, "--phrasings 11") {
		t.Errorf("--phrasings 11: %d %s", r.code, r.err)
	}

	// The same from countermark.yaml.
	b, _ := os.ReadFile("countermark.yaml")
	cfg := string(b) + nl + "run: {phrasings: 2}" + nl + "score: {fail_on_phrasing: true}" + nl
	if err := os.WriteFile("countermark.yaml", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if r = cm(t, "run", "--gate", "0", "--json"); r.code != ExitBelowGate {
		t.Fatalf("config: %d\n%s", r.code, r.err)
	}
	var strict phrasingJSON
	if err := json.Unmarshal([]byte(r.out), &strict); err != nil || strict.Phrasings == nil || !strict.Phrasings.FailOn || strict.Phrasings.Passed {
		t.Fatalf("config json: %v %+v", err, strict.Phrasings)
	}
	if r = cm(t, "run", "--gate", "0", "--fail-on-phrasing=false"); r.code != 0 {
		t.Fatalf("--fail-on-phrasing=false: %d\n%s", r.code, r.out)
	}
	if err := os.WriteFile("countermark.yaml", b, 0o600); err != nil {
		t.Fatal(err)
	}

	// A phrasing added to the tests file by hand is asked, and gen keeps it.
	id := q.ID
	added := "In other words, " + strings.ToLower(q.Asked[0].Question[:1]) + q.Asked[0].Question[1:]
	for i := range tests {
		if tests[i].ID == id {
			tests[i].Phrasings = append(tests[i].Phrasings, added)
		}
	}
	if err := gen.WriteTests(gen.DefaultTestsPath, tests); err != nil {
		t.Fatal(err)
	}
	if r = cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen again: %d %s", r.code, r.err)
	}
	again, err := gen.ReadTests(gen.DefaultTestsPath)
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, tt := range again {
		if tt.ID == id {
			for _, ph := range tt.Phrasings {
				kept = kept || ph == added
			}
		}
	}
	if !kept {
		t.Fatalf("gen dropped the phrasing added by hand to %s", id)
	}
	r = cm(t, "run", "--phrasings", "3", "--gate", "0", "--json")
	var mine phrasingJSON
	if err := json.Unmarshal([]byte(r.out), &mine); err != nil || r.code != 0 {
		t.Fatalf("run --phrasings 3: %d %v\n%s", r.code, err, r.err)
	}
	asked3 := false
	for _, tt := range mine.Tests {
		if tt.ID == id {
			for _, ph := range tt.Phrasings {
				asked3 = asked3 || (ph.Question == added && ph.Got != "no clear number")
			}
		}
	}
	if !asked3 {
		t.Errorf("the phrasing added by hand wasn't asked and answered: %+v", mine.Phrasings)
	}
}

func TestQuestionCount(t *testing.T) {
	cases := []struct {
		n, repeat, others int
		want              string
	}{
		{60, 1, 0, "60 questions"},
		{1, 1, 0, "1 question"},
		{60, 3, 0, "60 questions, 3 times each (180 in all)"},
		{60, 1, 120, "60 questions and 120 other phrasings of them (180 in all)"},
		{1, 1, 1, "1 question and 1 other phrasing of it (2 in all)"},
		{60, 3, 120, "60 questions, 3 times each, and 120 other phrasings of them (300 in all)"},
	}
	for _, c := range cases {
		if got := questionCount(c.n, c.repeat, c.others); got != c.want {
			t.Errorf("questionCount(%d, %d, %d) = %q, want %q", c.n, c.repeat, c.others, got, c.want)
		}
	}
}
