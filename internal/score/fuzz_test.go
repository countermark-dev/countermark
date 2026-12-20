// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// FuzzExtract checks number extraction never panics and every number it
// finds is finite, comes from the reply, and appears in order.
func FuzzExtract(f *testing.F) {
	for _, s := range []string{
		"Revenue was $4.8M last quarter.", "1,234.5 and 1.234,5 and 1 234,5", "48% of 1,20,000",
		"Q3 2025: €2.5 Mrd.", "-12.5k", "id 3f2a9c1e-0000-4000-8000-000000000001 is 7", "0.0525", ".48",
		"top 3 100 orders", "00$0", "0000000߇", "٣ orders", "1e309", "99999999999999999999999999 trillion", "−5 £",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		end := 0
		for _, n := range Extract(text) {
			if math.IsNaN(n.Value) || math.IsInf(n.Value, 0) {
				t.Fatalf("%q gave %v", text, n.Value)
			}
			if n.Start < end || n.End <= n.Start || n.End > len(text) {
				t.Fatalf("%q: span %d..%d after %d", text, n.Start, n.End, end)
			}
			if n.Raw == "" || !utf8.ValidString(n.Raw) && utf8.ValidString(text) {
				t.Fatalf("%q: raw %q", text, n.Raw)
			}
			end = n.End
		}
	})
}

// raceDetector is set when the tests run with -race.
var raceDetector bool

// TestLongRepliesAreQuick keeps extraction linear: a reply ten times longer
// takes about ten times as long, not a hundred. It compares times rather
// than setting a limit, so it holds on a slow machine. CI runs it without
// -race in the performance budgets step.
// Before the fix, 10 KB of "1,1,1," took nearly three seconds and 20 KB
// four times that.
func TestLongRepliesAreQuick(t *testing.T) {
	if testing.Short() || raceDetector {
		t.Skip("timing means nothing under -short or -race")
	}
	best := func(s string, tries int) time.Duration {
		var min time.Duration
		for i := 0; i < tries; i++ {
			start := time.Now()
			Extract(s)
			if d := time.Since(start); i == 0 || d < min {
				min = d
			}
		}
		return min
	}
	for _, unit := range []string{"1,", "1.1 ", "$1", "9"} {
		short, long := strings.Repeat(unit, 10000/len(unit)), strings.Repeat(unit, 100000/len(unit))
		a, b := best(short, 5), best(long, 3)
		if a < time.Millisecond {
			a = time.Millisecond // too quick to measure: compare with 1 ms
		}
		// Linear is about 10; quadratic is about 100. 40 leaves room for
		// garbage collection on a busy machine and still catches quadratic.
		if ratio := float64(b) / float64(a); ratio > 40 {
			t.Errorf("%q: 10 KB took %v and 100 KB %v, %.0f times as long", unit, a, b, ratio)
		}
	}
}

// TestDigitsFromOtherScripts: a digit Countermark doesn't read as a number,
// like ٣ or ߇, used to stop extraction from moving on, so the run hung.
func TestDigitsFromOtherScripts(t *testing.T) {
	done := make(chan []Number, 1)
	go func() { done <- Extract("٣ orders, then 0000000߇ and finally 42") }()
	select {
	case got := <-done:
		if len(got) == 0 || got[len(got)-1].Value != 42 {
			t.Errorf("got %+v, want the 42 at the end", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Extract didn't return")
	}
}
