// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"math"
	"testing"
)

type extractCase struct {
	in       string
	want     []float64 // every number found, in order
	percent  bool      // of the first number
	currency string    // of the first number
}

var extractCases = []extractCase{
	// IDs hold digits, not answers. A Fabric data agent with no access said this.
	{"Please grant access to artifact **63acb575-33f9-47b8-b441-104dc2eb0145**.", nil, false, ""},
	{"Grant access to artifact `63acb575-33f9-47b8-b441-104dc2eb0145` and I'll calculate it.", nil, false, ""},
	{"Model 63acb575 has $1,234 in revenue", []float64{1234}, false, "$"},
	{"commit 8ee2955dfdf2 gave 42", []float64{42}, false, ""},
	{"Revenue was 12345678 dollars", []float64{12345678}, false, ""},
	{"4.8bn in sales", []float64{4.8e9}, false, ""},
	// Plain numbers and thousand separators.
	{"4812336.52", []float64{4812336.52}, false, ""},
	{"4,812,336.52", []float64{4812336.52}, false, ""},
	{"4.812.336,52", []float64{4812336.52}, false, ""},
	{"4 812 336,52", []float64{4812336.52}, false, ""},
	{"4 812 336,52", []float64{4812336.52}, false, ""},
	{"4'812'336.52", []float64{4812336.52}, false, ""},
	{"4’812’336.52", []float64{4812336.52}, false, ""},
	{"1,204", []float64{1204}, false, ""},
	{"1.204.000", []float64{1204000}, false, ""},
	{"12,50", []float64{12.5}, false, ""},
	{"4,8", []float64{4.8}, false, ""},
	{"0.48", []float64{0.48}, false, ""},
	{".48", []float64{0.48}, false, ""},
	{"0", []float64{0}, false, ""},
	{"1204 orders", []float64{1204}, false, ""},
	{"There were 1,204 orders.", []float64{1204}, false, ""},
	{"The answer is 42.", []float64{42}, false, ""},
	{"Revenue was 4,812,336.52, up from last year.", []float64{4812336.52}, false, ""},
	// Currency.
	{"$4,812,336.52", []float64{4812336.52}, false, "$"},
	{"$198.40", []float64{198.40}, false, "$"},
	{"€1.234,56", []float64{1234.56}, false, "€"},
	{"£12", []float64{12}, false, "£"},
	{"¥3,000", []float64{3000}, false, "¥"},
	{"₦45,000", []float64{45000}, false, "₦"},
	{"₹1,20,000", []float64{120000}, false, "₹"},
	{"12,34,567.50", []float64{1234567.5}, false, ""},
	{"USD 4.8M", []float64{4.8e6}, false, "USD"},
	{"4.8M USD", []float64{4.8e6}, false, "USD"},
	{"1.234,56 €", []float64{1234.56}, false, "€"},
	{"4,8 Mio. €", []float64{4.8e6}, false, "€"},
	{"US$ 12", []float64{12}, false, "US$"},
	{"CA$5", []float64{5}, false, "CA$"},
	{"R$ 10,50", []float64{10.5}, false, "R$"},
	{"EUR 1,000", []float64{1000}, false, "EUR"},
	// Magnitudes.
	{"$4.8M", []float64{4.8e6}, false, "$"},
	{"$4.6M", []float64{4.6e6}, false, "$"},
	{"4.8m", []float64{4.8e6}, false, ""},
	{"4.8 million", []float64{4.8e6}, false, ""},
	{"about 4.8 million", []float64{4.8e6}, false, ""},
	{"4.8 Million dollars", []float64{4.8e6}, false, ""},
	{"4.8 MILLION", []float64{4.8e6}, false, ""},
	{"$4.8 M", []float64{4.8e6}, false, "$"},
	{"4.8bn", []float64{4.8e9}, false, ""},
	{"4.8 billion", []float64{4.8e9}, false, ""},
	{"$1.2B", []float64{1.2e9}, false, "$"},
	{"12k", []float64{12000}, false, ""},
	{"12K", []float64{12000}, false, ""},
	{"12 thousand", []float64{12000}, false, ""},
	{"3 mn", []float64{3e6}, false, ""},
	{"$3MM", []float64{3e6}, false, "$"},
	{"2 trillion", []float64{2e12}, false, ""},
	{"1,5 Mrd. €", []float64{1.5e9}, false, "€"},
	{"4 months", []float64{4}, false, ""},
	{"5 Bikes", []float64{5}, false, ""},
	{"walked 5 m", []float64{5}, false, ""},
	// Percentages.
	{"48%", []float64{48}, true, ""},
	{"48 %", []float64{48}, true, ""},
	{"38.9%", []float64{38.9}, true, ""},
	{"38,9 %", []float64{38.9}, true, ""},
	{"48 percent", []float64{48}, true, ""},
	{"48 per cent", []float64{48}, true, ""},
	{"2.1 pct", []float64{2.1}, true, ""},
	{"Gross margin was 41.2% in Q3.", []float64{41.2}, true, ""},
	{"-3.2%", []float64{-3.2}, true, ""},
	// Negative numbers.
	{"-1,204", []float64{-1204}, false, ""},
	{"−1,204", []float64{-1204}, false, ""},
	{"(1,204)", []float64{-1204}, false, ""},
	{"minus 12", []float64{-12}, false, ""},
	{"-$4.8M", []float64{-4.8e6}, false, "$"},
	{"Change: -12.5%", []float64{-12.5}, true, ""},
	{"between 5 and 10 units", []float64{5, 10}, false, ""},
	{"($4.8M)", []float64{-4.8e6}, false, "$"},
	// Things that aren't numbers.
	{"Q3", nil, false, ""},
	{"FY2025", nil, false, ""},
	{"H1 sales", nil, false, ""},
	{"test t-0142", nil, false, ""},
	{"countermark v0.1", nil, false, ""},
	{"on 2025-01-31", nil, false, ""},
	{"at 09:14", nil, false, ""},
	{"on 1/31/2025", nil, false, ""},
	{"the 3rd product", nil, false, ""},
	{"the 2nd", nil, false, ""},
	{"I can't answer that.", nil, false, ""},
	{"", nil, false, ""},
	// Several numbers.
	{"In 2025 Bikes brought in about $4.6M.", []float64{2025, 4.6e6}, false, ""},
	{"Q3 margin was 41.2%, Q2 was 39%.", []float64{41.2, 39}, true, ""},
	{"Top 3: Helmets (120), Gloves (98), Locks (75)", []float64{3, 120, 98, 75}, false, ""},
	{"1,204 orders from 312 customers", []float64{1204, 312}, false, ""},
	{"Revenue grew 12% to $4.8M", []float64{12, 4.8e6}, true, ""},
	{"It was 5, then 6.", []float64{5, 6}, false, ""},
	{"Values: 1.5, 2.5 and 3", []float64{1.5, 2.5, 3}, false, ""},
	{"top 3 100 orders", []float64{3, 100}, false, ""},
	{"**$4,812,336.52**", []float64{4812336.52}, false, "$"},
	{"| Bikes | 4812336.52 |", []float64{4812336.52}, false, ""},
	{"Revenue: 4 812 336", []float64{4, 812, 336}, false, ""},
	{"The change was 0.0525.", []float64{0.0525}, false, ""},
	{"A ratio of 1.2345", []float64{1.2345}, false, ""},
	{"Revenue was 1,234.5678", []float64{1234.5678}, false, ""},
}

func TestExtract(t *testing.T) {
	if len(extractCases) < 80 {
		t.Fatalf("want at least 80 cases, have %d", len(extractCases))
	}
	for _, c := range extractCases {
		got := Extract(c.in)
		if len(got) != len(c.want) {
			t.Errorf("Extract(%q): got %d numbers %v, want %v", c.in, len(got), values(got), c.want)
			continue
		}
		for i := range got {
			if !close(got[i].Value, c.want[i]) {
				t.Errorf("Extract(%q)[%d] = %v, want %v", c.in, i, got[i].Value, c.want[i])
			}
		}
		if len(got) > 0 {
			if got[0].Percent != c.percent {
				t.Errorf("Extract(%q)[0].Percent = %v, want %v", c.in, got[0].Percent, c.percent)
			}
			if got[0].Currency != c.currency {
				t.Errorf("Extract(%q)[0].Currency = %q, want %q", c.in, got[0].Currency, c.currency)
			}
		}
	}
}

func TestExtractYearFlag(t *testing.T) {
	got := Extract("In 2025 it was 2025 dollars, $2025 and 2,025")
	want := []bool{true, true, false, false}
	if len(got) != len(want) {
		t.Fatalf("got %v", values(got))
	}
	for i := range want {
		if got[i].Year != want[i] {
			t.Errorf("number %d (%s): Year = %v, want %v", i, got[i].Raw, got[i].Year, want[i])
		}
	}
}

func TestExtractRaw(t *testing.T) {
	cases := map[string]string{
		"Bikes brought in about $4.6M in 2025.": "$4.6M",
		"Margin: 38.9 %":                        "38.9 %",
		"It was -$4.8M":                         "-$4.8M",
		"4.8 million dollars":                   "4.8 million",
	}
	for in, want := range cases {
		got := Extract(in)
		if len(got) == 0 || got[0].Raw != want {
			t.Errorf("Extract(%q)[0].Raw = %q, want %q", in, rawOf(got), want)
		}
	}
}

func values(ns []Number) []float64 {
	out := make([]float64, len(ns))
	for i, n := range ns {
		out[i] = n.Value
	}
	return out
}

func rawOf(ns []Number) string {
	if len(ns) == 0 {
		return ""
	}
	return ns[0].Raw
}

func close(a, b float64) bool {
	if a == b {
		return true
	}
	return math.Abs(a-b) <= 1e-9*math.Max(math.Abs(a), math.Abs(b))
}
