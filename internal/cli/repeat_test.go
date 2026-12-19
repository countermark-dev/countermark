// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/exampleagent"
	"github.com/countermark-dev/countermark/internal/platform"
)

// flipServer is an HTTP agent that answers like the example agent, except
// that for about half of the questions it changes the number in its answer
// on purpose on the 2nd, 5th, 8th... time it's asked.
func flipServer(t *testing.T) *httptest.Server {
	t.Helper()
	ex, err := exampleagent.New(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	digit := regexp.MustCompile(`\d`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Question string `json:"question"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		seen[in.Question]++
		k := seen[in.Question]
		mu.Unlock()
		rep, err := ex.Ask(r.Context(), in.Question)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		text := rep.Text
		h := fnv.New32a()
		h.Write([]byte(in.Question))
		if k%3 == 2 && h.Sum32()%2 == 0 {
			if loc := digit.FindStringIndex(text); loc != nil {
				text = text[:loc[0]] + "9" + text[loc[0]:]
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"answer": map[string]any{"text": text}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

type repeatJSON struct {
	Score       int  `json:"score"`
	Credit      bool `json:"credit"`
	Repeat      int  `json:"repeat"`
	Consistency *struct {
		Repeat     int `json:"repeat"`
		Asked      int `json:"asked"`
		RightEvery int `json:"right_every_time"`
		Flipped    int `json:"flipped"`
		FlipRate   int `json:"flip_rate"`
		Flips      []struct {
			ID       string   `json:"id"`
			Question string   `json:"question"`
			Answers  []string `json:"answers"`
		} `json:"flips"`
	} `json:"consistency"`
	Causes []struct {
		Cause string `json:"cause"`
	} `json:"causes"`
	Tests []struct {
		ID      string   `json:"id"`
		Verdict string   `json:"verdict"`
		Runs    []string `json:"runs"`
		Agreed  *bool    `json:"agreed"`
		Why     string   `json:"why"`
	} `json:"tests"`
}

func TestRepeatFindsFlips(t *testing.T) {
	t.Chdir(t.TempDir())
	srv := flipServer(t)
	cfg := "version: 1" + nl + "agent:" + nl + "  kind: http" + nl + "  url: " + srv.URL + "/ask" + nl + "  answer: $.answer.text" + nl +
		"sources: [auto]" + nl + "engine: {demo: {}}" + nl
	if err := os.WriteFile("countermark.yaml", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cm(t, "gen", "--max", "16"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}

	// Asked once: no consistency anywhere.
	r := cm(t, "run", "--gate", "0", "--json")
	if r.code != 0 {
		t.Fatalf("run: %d\n%s\n%s", r.code, r.out, r.err)
	}
	for _, key := range []string{`"consistency"`, `"repeat"`, `"runs"`, `"agreed"`} {
		if strings.Contains(r.out, key) {
			t.Errorf("asked once, the JSON has %s", key)
		}
	}
	var once repeatJSON
	if err := json.Unmarshal([]byte(r.out), &once); err != nil || !once.Credit {
		t.Fatalf("json: %v credit=%v", err, once.Credit)
	}
	html, _ := os.ReadFile("countermark-report.html")
	if strings.Contains(string(html), "Right every time") || !strings.Contains(string(html), `<a href="https://countermark.sh">Tested with Countermark</a>`) {
		t.Errorf("asked once, the report shows consistency or has no credit link")
	}

	// Asked three times: the flips show, and they fail.
	r = cm(t, "run", "--repeat", "3", "--gate", "0", "--json")
	if r.code != 0 {
		t.Fatalf("run --repeat 3: %d\n%s\n%s", r.code, r.out, r.err)
	}
	if !strings.Contains(r.err, "3 times each") {
		t.Errorf("no repeat in the question count:\n%s", r.err)
	}
	var got repeatJSON
	if err := json.Unmarshal([]byte(r.out), &got); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	c := got.Consistency
	if got.Repeat != 3 || c == nil || c.Repeat != 3 || c.Flipped == 0 || c.Flipped != len(c.Flips) || c.Asked == 0 || c.FlipRate == 0 {
		t.Fatalf("consistency: repeat %d %+v", got.Repeat, c)
	}
	flipped := map[string]bool{}
	for _, f := range c.Flips {
		if len(f.Answers) != 3 || f.Answers[0] == f.Answers[1] || f.Question == "" {
			t.Errorf("flip %s answers: %q", f.ID, f.Answers)
		}
		flipped[f.ID] = true
	}
	agreedFalse := 0
	for _, tt := range got.Tests {
		if tt.Verdict == "conflict" || tt.Verdict == "not-run" {
			continue
		}
		if len(tt.Runs) != 3 || tt.Agreed == nil {
			t.Errorf("%s: runs %q agreed %v", tt.ID, tt.Runs, tt.Agreed)
			continue
		}
		if !*tt.Agreed {
			agreedFalse++
			if tt.Verdict != "fail" {
				t.Errorf("%s gave different answers but is %s", tt.ID, tt.Verdict)
			}
			if flipped[tt.ID] && !strings.Contains(tt.Why, "different answers in 3 runs") {
				t.Errorf("%s why: %q", tt.ID, tt.Why)
			}
		}
	}
	if agreedFalse < c.Flipped {
		t.Errorf("%d tests disagreed, %d flips", agreedFalse, c.Flipped)
	}
	hasFlipCause := false
	for _, cs := range got.Causes {
		hasFlipCause = hasFlipCause || cs.Cause == "flipped"
	}
	if !hasFlipCause {
		t.Errorf("no flipped cause in %+v", got.Causes)
	}
	if got.Score >= once.Score {
		t.Errorf("score with flips %d, asked once %d: flips should cost points", got.Score, once.Score)
	}
	html, _ = os.ReadFile("countermark-report.html")
	for _, want := range []string{"Right every time", "Flip rate", "Each run&#39;s answer", "Tested with Countermark"} {
		if !strings.Contains(string(html), want) {
			t.Errorf("report has no %q", want)
		}
	}

	// The diff compares a run asked once with one asked three times.
	r = cm(t, "diff", "--format", "md")
	if r.code != 0 || !strings.Contains(r.out, "Flip rate: asked once →") || !strings.Contains(r.out, "Now gives different answers") {
		t.Fatalf("diff md: %d\n%s", r.code, r.out)
	}
	r = cm(t, "diff")
	if r.code != 0 || !strings.Contains(r.out, "Flip rate asked once") || !strings.Contains(r.out, "Now gives different answers between runs") {
		t.Fatalf("diff: %d\n%s", r.code, r.out)
	}

	// Plain output: the summary lines and the key=value line.
	r = cm(t, "run", "--repeat", "3", "--gate", "0")
	if r.code != 0 || !strings.Contains(r.out, "right every time") || !strings.Contains(r.out, "flipped: ") ||
		!regexp.MustCompile(`repeat=3 flip_rate=\d+$`).MatchString(lastLine(r.out)) {
		t.Fatalf("plain: %d\n%s", r.code, r.out)
	}

	// --min-consistency fails the run when the flip rate is above it.
	if r = cm(t, "run", "--repeat", "3", "--gate", "0", "--min-consistency", "0"); r.code != ExitBelowGate || !strings.Contains(r.out, "[fail] flip rate") {
		t.Fatalf("--min-consistency 0: %d\n%s", r.code, r.out)
	}
	r = cm(t, "run", "--repeat", "3", "--gate", "0", "--min-consistency", "0", "--json")
	var strict struct {
		GatePassed  bool `json:"gate_passed"`
		Consistency struct {
			MaxFlipRate *int `json:"max_flip_rate"`
			Passed      bool `json:"passed"`
		} `json:"consistency"`
	}
	if err := json.Unmarshal([]byte(r.out), &strict); err != nil || r.code != ExitBelowGate || !strict.GatePassed ||
		strict.Consistency.MaxFlipRate == nil || *strict.Consistency.MaxFlipRate != 0 || strict.Consistency.Passed {
		t.Fatalf("--min-consistency 0 --json: %d %v %+v", r.code, err, strict)
	}
	html, _ = os.ReadFile("countermark-report.html")
	if !strings.Contains(string(html), "allowed: 0%") {
		t.Error("report doesn't say the flip rate allowed")
	}
	if r = cm(t, "run", "--repeat", "3", "--gate", "0", "--min-consistency", "100"); r.code != 0 || !strings.Contains(r.out, "[ok] flip rate") {
		t.Fatalf("--min-consistency 100: %d\n%s", r.code, r.out)
	}

	// Mistakes in the flags.
	if r = cm(t, "run", "--repeat", "6"); r.code != ExitConfig || !strings.Contains(r.err, "--repeat 6") {
		t.Errorf("--repeat 6: %d %s", r.code, r.err)
	}
	if r = cm(t, "run", "--min-consistency", "10"); r.code != ExitConfig || !strings.Contains(r.err, "needs --repeat") {
		t.Errorf("--min-consistency without --repeat: %d %s", r.code, r.err)
	}
	if r = cm(t, "run", "--repeat", "2", "--min-consistency", "120"); r.code != ExitConfig {
		t.Errorf("--min-consistency 120: %d %s", r.code, r.err)
	}

	// run.repeat and report.credit in countermark.yaml.
	cfg += "run: {repeat: 2}" + nl + "report: {credit: false}" + nl
	if err := os.WriteFile("countermark.yaml", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	r = cm(t, "run", "--gate", "0", "--json")
	var off repeatJSON
	if err := json.Unmarshal([]byte(r.out), &off); err != nil || r.code != 0 || off.Repeat != 2 || off.Credit {
		t.Fatalf("config repeat and credit: %d %v repeat=%d credit=%v\n%s", r.code, err, off.Repeat, off.Credit, r.err)
	}
	html, _ = os.ReadFile("countermark-report.html")
	if strings.Contains(string(html), "Tested with Countermark") {
		t.Error("report.credit: false, but the report has the link")
	}
	// countermark report remembers the choice.
	if r = cm(t, "report", "--format", "md", "--out", "-"); r.code != 0 || strings.Contains(r.out, "Tested with Countermark") || !strings.Contains(r.out, "Flip rate") {
		t.Errorf("report md: %d\n%s", r.code, r.out)
	}
}

// TestRepeatDemoAgent: the demo agent gives the same answer every time, so
// asking twice finds no flips and the score doesn't change.
func TestRepeatDemoAgent(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := cm(t, "init", "--yes", "--agent", "demo"); r.code != 0 {
		t.Fatalf("init: %d %s", r.code, r.err)
	}
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %d %s", r.code, r.err)
	}
	var once, twice repeatJSON
	r := cm(t, "run", "--gate", "0", "--json")
	if err := json.Unmarshal([]byte(r.out), &once); err != nil {
		t.Fatalf("%v\n%s", err, r.err)
	}
	r = cm(t, "run", "--repeat", "2", "--gate", "0", "--json")
	if err := json.Unmarshal([]byte(r.out), &twice); err != nil {
		t.Fatalf("%v\n%s", err, r.err)
	}
	c := twice.Consistency
	if c == nil || c.Flipped != 0 || c.FlipRate != 0 || len(c.Flips) != 0 || twice.Score != once.Score {
		t.Fatalf("demo agent asked twice: score %d vs %d, %+v", twice.Score, once.Score, c)
	}
}

// TestAnswerTimeout: a platform with slow agents, like Fabric, gets its
// longer timeout unless run.timeout is set in countermark.yaml.
func TestAnswerTimeout(t *testing.T) {
	cfg, err := config.Parse([]byte("agent: {kind: demo}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := answerTimeout(cfg.Run, platform.FabricTimeout); got != 3*time.Minute {
		t.Errorf("Fabric with no run.timeout: %s, want 3m", got)
	}
	if got := answerTimeout(cfg.Run, 0); got != time.Minute {
		t.Errorf("no platform timeout: %s, want the 60s default", got)
	}
	set, err := config.Parse([]byte("agent: {kind: demo}\nrun: {timeout: 45s}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := answerTimeout(set.Run, platform.FabricTimeout); got != 45*time.Second {
		t.Errorf("run.timeout 45s on Fabric: %s, want 45s", got)
	}
}
