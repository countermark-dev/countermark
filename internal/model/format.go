// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package model

import (
	"math"
	"strconv"
	"strings"
)

// Commas writes 4812336.52 as 4,812,336.52 with the given number of decimals.
func Commas(v float64, decimals int) string {
	s := strconv.FormatFloat(math.Abs(v), 'f', decimals, 64)
	intPart, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String()
	if frac != "" {
		out += "." + frac
	}
	if v < 0 && out != "0" && strings.Trim(out, "0.,") != "" {
		out = "-" + out
	}
	return out
}

// FormatValue writes a number for people, in full: $4,812,336.52, 38.9%, 1,204.
// Percent values are stored as fractions. symbol is the currency symbol, if known.
func FormatValue(v float64, u Unit, symbol string) string {
	switch u {
	case UnitCurrency:
		if v < 0 {
			return "-" + symbol + Commas(-v, 2)
		}
		return symbol + Commas(v, 2)
	case UnitPercent:
		p := v * 100
		d := 1
		for d < 4 && math.Abs(math.Round(p*math.Pow10(d))/math.Pow10(d)-p) > 1e-9 {
			d++
		}
		return strconv.FormatFloat(p, 'f', d, 64) + "%"
	case UnitCount:
		return Commas(v, 0)
	default:
		if v == math.Trunc(v) {
			return Commas(v, 0)
		}
		return Commas(v, 2)
	}
}

// FormatAnswer writes an answer for people. Lists are joined with commas.
func FormatAnswer(a Answer, u Unit, symbol string) string {
	if a.Num != nil {
		return FormatValue(*a.Num, u, symbol)
	}
	return strings.Join(a.List, ", ")
}
