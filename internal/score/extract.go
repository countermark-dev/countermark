// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package score reads numbers out of agent replies, compares them with the
// expected answers, labels the cause of each failure and works out the score.
package score

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Number is one number found in a reply.
type Number struct {
	Value    float64 // with magnitude applied, percent still as written (48% is 48)
	Raw      string  // the text it came from, for example "$4.8M"
	Percent  bool
	Currency string // "$", "€", "USD", ... or empty
	Scaled   bool   // had a magnitude such as M, million or k
	Year     bool   // looks like a year (1900 to 2100, no separators, no unit)
	Start    int
	End      int
}

// Fraction returns the value as a fraction when it's a percentage (48% is 0.48).
func (n Number) Fraction() float64 {
	if n.Percent {
		return n.Value / 100
	}
	return n.Value
}

var currencySymbols = []string{"US$", "CA$", "A$", "R$", "$", "€", "£", "¥", "₹", "₦", "₩", "₽", "₺", "₪", "CHF", "USD", "EUR", "GBP", "CAD", "AUD", "JPY", "INR", "NGN", "NZD", "SEK", "NOK", "DKK", "ZAR"}

// magnitude is a word or letter that scales a number.
type magnitude struct {
	word    string
	mult    float64
	fold    bool // match any case
	spaceOK bool // may follow a space: "4.8 million", "4.8 M"
}

// magnitudes, longest first so "million" wins over "m".
var magnitudes = []magnitude{
	{"trillion", 1e12, true, true}, {"billion", 1e9, true, true}, {"million", 1e6, true, true}, {"thousand", 1e3, true, true},
	{"mrd.", 1e9, true, true}, {"mrd", 1e9, true, true}, {"mio.", 1e6, true, true}, {"mio", 1e6, true, true}, {"tsd.", 1e3, true, true},
	{"tn", 1e12, true, true}, {"bn", 1e9, true, true}, {"mn", 1e6, true, true}, {"MM", 1e6, false, true},
	{"K", 1e3, false, true}, {"M", 1e6, false, true}, {"B", 1e9, false, true},
	{"k", 1e3, false, false}, {"m", 1e6, false, false}, {"b", 1e9, false, false},
}

// numCore matches the digits of one number, with thousand separators in common
// locales: 1,234.5  1.234,5  1 234,5  1'234.5  1234.5  .48
// Plain spaces aren't accepted as separators: "top 3 100 orders" must not read as 3100.
// Indian grouping (1,20,000) is tried first.
var numCore = regexp.MustCompile(`^(?:\d{1,2}(?:,\d{2})+,\d{3}(?:\.\d+)?|\d{1,3}(?:(?:,|\.|'|’| | | )\d{3})+(?:[.,]\d+)?|\d+(?:[.,]\d+)?|[.,]\d+)`)

// numWhole is numCore for a whole string; numRun is the digits and
// separators a number can be made of.
var (
	numWhole = regexp.MustCompile(`^(?:` + strings.TrimPrefix(numCore.String(), "^") + `)$`)
	numRun   = regexp.MustCompile(`^[\d.,'\x{2019}\x{00a0}\x{202f}\x{2009}]+`)
)

// maxNumber is the longest number, in bytes, Countermark reads.
// No real number is longer, and trying every length of a long run of
// digits and commas would take time in the square of it.
const maxNumber = 64

// matchNumber returns the longest start of s that is a whole number and
// isn't followed by a digit. A plain leftmost match can stop inside a number:
// in "0.0525", ".052" looks like a thousands group, which would leave 0.052.
func matchNumber(s string) string {
	run := numRun.FindString(s[:min(len(s), maxNumber)])
	for l := len(run); l > 0; l-- {
		if l < len(s) && (!utf8.RuneStart(s[l]) || isASCIIDigit(s[l])) {
			continue // inside a separator's bytes, or the number goes on
		}
		if numWhole.MatchString(s[:l]) {
			return s[:l]
		}
	}
	return ""
}

// Extract finds every number in text, in order.
func Extract(text string) []Number {
	var out []Number
	i := 0
	for i < len(text) {
		r, size := utf8.DecodeRuneInString(text[i:])
		if !(unicode.IsDigit(r) || (r == '.' || r == ',') && i+1 < len(text) && isASCIIDigit(text[i+1])) {
			i += size
			continue
		}
		// A comma or dot directly after a digit belongs to the previous number; skip it.
		if (r == '.' || r == ',') && i > 0 && isASCIIDigit(text[i-1]) {
			i += size
			continue
		}
		if l := idAt(text, i); l > 0 {
			i += l // an ID like a GUID holds digits, not a number
			continue
		}
		if n, end, ok := parseAt(text, i); ok {
			if k := len(out); k > 0 && n.Start < out[k-1].End {
				// "5$10": the $ was the end of the first number, so it
				// can't also start this one.
				n.Start = out[k-1].End
				n.Raw = strings.TrimSpace(text[n.Start:n.End])
			}
			out = append(out, n)
			i = end
			continue
		}
		// Skip the rest of this digit run.
		from := i
		for i < len(text) && (isASCIIDigit(text[i]) || text[i] == '.' || text[i] == ',') {
			i++
		}
		if i == from {
			i += size // a digit from another script, like ٣, that isn't read as a number
		}
	}
	return out
}

func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

func isHex(b byte) bool { return isASCIIDigit(b) || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F' }

// guid matches an ID like 63acb575-33f9-47b8-b441-104dc2eb0145.
var guid = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// idAt returns the length of an ID that starts at i, or 0: a GUID, or a run
// of 8 or more hex characters with a letter in it, like a commit or an
// artifact ID. Agents name these when they can't answer ("grant access to
// 63acb575-..."), and their digits aren't an answer.
func idAt(text string, i int) int {
	if m := guid.FindString(text[i:]); m != "" {
		return len(m)
	}
	j, letter := i, false
	for ; j < len(text) && isHex(text[j]); j++ {
		if !isASCIIDigit(text[j]) {
			letter = true
		}
	}
	if j < len(text) {
		if r, _ := utf8.DecodeRuneInString(text[j:]); unicode.IsLetter(r) || unicode.IsDigit(r) {
			return 0 // a longer word, not a hex ID
		}
	}
	if letter && j-i >= 8 {
		return j - i
	}
	return 0
}

func parseAt(text string, start int) (Number, int, bool) {
	// Digits glued to letters before them are identifiers: Q3, FY2025, H1, t-0142, v0.1.
	if start > 0 {
		prev, _ := utf8.DecodeLastRuneInString(text[:start])
		if unicode.IsLetter(prev) && !isCurrencyEnd(text[:start]) {
			return Number{}, 0, false
		}
		if prev == '-' && start > 1 {
			pp, _ := utf8.DecodeLastRuneInString(text[:start-1])
			if unicode.IsLetter(pp) || unicode.IsDigit(pp) {
				return Number{}, 0, false // t-0142, 2025-01 date parts
			}
		}
		if prev == '/' || prev == ':' {
			return Number{}, 0, false // dates and times: 1/31, 09:14
		}
	}
	m := matchNumber(text[start:])
	if m == "" {
		return Number{}, 0, false
	}
	end := start + len(m)
	// A trailing separator with no digits after it ("5,") isn't part of the number.
	// Dates and times: 2025-01-31, 09:14, 1/31/2025.
	if end < len(text) {
		next, _ := utf8.DecodeRuneInString(text[end:])
		if (next == ':' || next == '/' || next == '-') && end+1 < len(text) && isASCIIDigit(text[end+1]) {
			return Number{}, 0, false
		}
	}
	value, plainInt, ok := parseCore(m)
	if !ok {
		return Number{}, 0, false
	}
	n := Number{Value: value, Start: start, End: end}

	// Look back for a sign and a currency.
	before := text[:start]
	trimmed := strings.TrimRight(before, "  ")
	for _, c := range currencySymbols {
		if strings.HasSuffix(trimmed, c) {
			// Codes must stand alone: "USD 5" but not "ABCUSD5".
			if isWordCode(c) {
				pre := trimmed[:len(trimmed)-len(c)]
				if r, _ := utf8.DecodeLastRuneInString(pre); pre != "" && unicode.IsLetter(r) {
					continue
				}
			}
			n.Currency = c
			trimmed = trimmed[:len(trimmed)-len(c)]
			n.Start = len(trimmed)
			break
		}
	}
	neg, parenOpen := false, false
	t2 := strings.TrimRight(trimmed, "  ")
	switch {
	case strings.HasSuffix(t2, "-") || strings.HasSuffix(t2, "−") || strings.HasSuffix(t2, "–"):
		// Only a minus when it isn't a range like "5-10" or a word joiner.
		_, sz := utf8.DecodeLastRuneInString(t2)
		pre := t2[:len(t2)-sz]
		if r, _ := utf8.DecodeLastRuneInString(pre); pre == "" || !(unicode.IsDigit(r) || unicode.IsLetter(r)) {
			neg = true
			n.Start = len(pre)
		}
	case strings.HasSuffix(t2, "("):
		parenOpen = true
	case hasWordSuffix(t2, "minus "), hasWordSuffix(t2, "minus"):
		neg = true
	}

	// Look ahead for magnitude, percent and a currency written after the number.
	rest := text[end:]
	pos := 0
	skipSpace := func() int {
		j := pos
		for j < len(rest) {
			r, sz := utf8.DecodeRuneInString(rest[j:])
			if r != ' ' && r != ' ' && r != ' ' {
				break
			}
			j += sz
		}
		return j
	}
	j := skipSpace()
	for _, mg := range magnitudes {
		if j > 0 && !mg.spaceOK {
			continue // "5 m" is too often metres or minutes
		}
		cand := rest[j:]
		if len(cand) < len(mg.word) {
			continue
		}
		head := cand[:len(mg.word)]
		if head != mg.word && !(mg.fold && strings.EqualFold(head, mg.word)) {
			continue
		}
		after := cand[len(mg.word):]
		if r, _ := utf8.DecodeRuneInString(after); after != "" && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			continue // "4 months", "3 mins", "5 Bikes"
		}
		value *= mg.mult
		n.Scaled = true
		pos = j + len(mg.word)
		break
	}
	j = skipSpace()
	switch {
	case strings.HasPrefix(rest[j:], "%"):
		n.Percent = true
		pos = j + 1
	case hasWordPrefix(rest[j:], "percent"), hasWordPrefix(rest[j:], "per cent"), hasWordPrefix(rest[j:], "pct"):
		n.Percent = true
		w := "percent"
		if hasWordPrefix(rest[j:], "per cent") {
			w = "per cent"
		} else if hasWordPrefix(rest[j:], "pct") {
			w = "pct"
		}
		pos = j + len(w)
	}
	if n.Currency == "" && !n.Percent {
		j = skipSpace()
		for _, c := range currencySymbols {
			if strings.HasPrefix(rest[j:], c) {
				after := rest[j+len(c):]
				if r, _ := utf8.DecodeRuneInString(after); isWordCode(c) && after != "" && unicode.IsLetter(r) {
					continue
				}
				n.Currency = c
				pos = j + len(c)
				break
			}
		}
	}
	// Accounting style: (1,234) or ($4.8M). A bare "(120)" in a list stays positive.
	if parenOpen && strings.HasPrefix(strings.TrimLeft(rest[pos:], " "), ")") && (strings.ContainsAny(m, ",.") || n.Currency != "" || n.Scaled) {
		neg = true
	}
	if neg {
		value = -value
	}
	n.Value = value
	n.End = end + pos
	n.Raw = strings.TrimSpace(text[n.Start:n.End])
	if neg && !strings.HasPrefix(n.Raw, "-") && !strings.HasPrefix(n.Raw, "−") && !strings.HasPrefix(n.Raw, "–") {
		n.Raw = "-" + n.Raw
	}
	n.Year = plainInt && !n.Scaled && !n.Percent && n.Currency == "" && value >= 1900 && value <= 2100 && math.Trunc(value) == value
	// Ordinals: 3rd, 2nd, 1st, 4th.
	if !n.Scaled && !n.Percent && n.Currency == "" {
		lr := strings.ToLower(rest[:min(len(rest), 4)]) // the longest suffix, and the byte after it
		for _, suf := range []string{"st", "nd", "rd", "th"} {
			if strings.HasPrefix(lr, suf) {
				after := lr[len(suf):]
				if r, _ := utf8.DecodeRuneInString(after); after == "" || !unicode.IsLetter(r) {
					return Number{}, 0, false
				}
			}
		}
	}
	return n, n.End, true
}

// hasWordSuffix reports whether s ends with w, in any case.
func hasWordSuffix(s, w string) bool {
	return len(s) >= len(w) && strings.EqualFold(s[len(s)-len(w):], w)
}

func hasWordPrefix(s, w string) bool {
	if len(s) < len(w) || !strings.EqualFold(s[:len(w)], w) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[len(w):])
	return len(s) == len(w) || !unicode.IsLetter(r)
}

func isWordCode(c string) bool {
	for _, r := range c {
		if !unicode.IsUpper(r) {
			return false
		}
	}
	return true
}

func isCurrencyEnd(s string) bool {
	s = strings.TrimRight(s, " ")
	for _, c := range currencySymbols {
		if isWordCode(c) && strings.HasSuffix(s, c) {
			return true
		}
	}
	return false
}

// parseCore turns the digits into a float, working out which separator is the decimal point.
func parseCore(s string) (value float64, plainInt bool, ok bool) {
	s = strings.NewReplacer("'", "", "’", "", " ", "", " ", "", " ", "").Replace(s)
	lastDot := strings.LastIndex(s, ".")
	lastComma := strings.LastIndex(s, ",")
	dots := strings.Count(s, ".")
	commas := strings.Count(s, ",")
	plainInt = dots == 0 && commas == 0
	switch {
	case dots > 0 && commas > 0:
		if lastComma > lastDot { // 1.234.567,89
			s = strings.ReplaceAll(s, ".", "")
			s = strings.Replace(s, ",", ".", 1)
		} else { // 1,234,567.89
			s = strings.ReplaceAll(s, ",", "")
		}
	case commas > 1:
		s = strings.ReplaceAll(s, ",", "")
	case dots > 1:
		s = strings.ReplaceAll(s, ".", "")
	case commas == 1:
		// 1,234 reads as thousands. 4,8 and 12,50 read as decimals.
		if len(s)-lastComma-1 == 3 && lastComma > 0 {
			s = strings.ReplaceAll(s, ",", "")
		} else {
			s = strings.Replace(s, ",", ".", 1)
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false, false
	}
	return v, plainInt, true
}
