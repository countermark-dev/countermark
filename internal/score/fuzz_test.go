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

// TestLongRepliesAreQuick keeps extraction linear: a 100 KB reply made of
// nothing but numbers and separators is read in well under the budget.
// Before the fix, 10 KB of "1,1,1," took nearly three seconds.
func TestLongRepliesAreQuick(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	for _, s := range []string{strings.Repeat("1,", 50000), strings.Repeat("1.1 ", 25000), strings.Repeat("$1", 50000), strings.Repeat("9", 100000)} {
		start := time.Now()
		Extract(s)
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%q... (%d bytes) took %v", s[:8], len(s), d)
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
