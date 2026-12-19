// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"math"
	"testing"
	"time"
)

// FuzzExtract checks number extraction always returns, never panics, and
// every number it finds is finite and comes from the reply.
func FuzzExtract(f *testing.F) {
	for _, s := range []string{
		"Revenue was $4.8M last quarter.", "1,234.5 and 1.234,5 and 1 234,5", "48% of 1,20,000",
		"Q3 2025: €2.5 Mrd.", "-12.5k", "0.0525", ".48", "top 3 100 orders",
		"0000000߇", "٣ orders", "١٢٣", "߀ and ०", "1e309", "−5 £",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		for _, n := range Extract(text) {
			if math.IsNaN(n.Value) || math.IsInf(n.Value, 0) {
				t.Fatalf("%q gave %v", text, n.Value)
			}
			if n.End <= n.Start || n.End > len(text) || n.Raw == "" {
				t.Fatalf("%q: span %d..%d, raw %q", text, n.Start, n.End, n.Raw)
			}
		}
	})
}

// TestDigitsFromOtherScripts: a digit Countermark doesn't read as a number,
// like ٣ or ߇, used to stop extraction from moving on, so the run hung.
func TestDigitsFromOtherScripts(t *testing.T) {
	for _, reply := range []string{"٣ orders, then 0000000߇ and finally 42", "١٢٣ then 42", "߀ ० 42"} {
		done := make(chan []Number, 1)
		go func() { done <- Extract(reply) }()
		select {
		case got := <-done:
			if len(got) == 0 || got[len(got)-1].Value != 42 {
				t.Errorf("%q: got %+v, want the 42 at the end", reply, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: Extract didn't return", reply)
		}
	}
}
