// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pbir

import (
	"regexp"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// litText writes a value the way a question says it.
func litText(l Lit) string {
	switch l.Kind {
	case LitInt, LitNum:
		return model.FormatPlain(l.Num)
	case LitDate:
		return dayText(l.Time)
	case LitBool:
		if l.Bool {
			return "true"
		}
		return "false"
	case LitNull:
		return "(blank)"
	}
	return monthText(l.Text)
}

var reMonth = regexp.MustCompile(`^(\d{4})-(\d{2})$`)

// monthText says a month label like 2025-04 the way gen says months:
// "April 2025". Other text is left as it is.
func monthText(v string) string {
	if !reMonth.MatchString(v) {
		return v
	}
	t, err := time.Parse("2006-01", v)
	if err != nil {
		return v
	}
	return gen.PeriodLabel(gen.PeriodMonth, t)
}

var (
	reYearOnly = regexp.MustCompile(`^in (\d{4})$`)
	reHasYear  = regexp.MustCompile(`(?:January|February|March|April|May|June|July|August|September|October|November|December) (\d{4})$`)
)

// dropImpliedYears leaves out "in 2025" when another phrase already says a
// month or a day of 2025: "in April 2025", not "in April 2025 in 2025".
// A range keeps it, since a range can cross into another year.
func dropImpliedYears(phrases []string) []string {
	said := map[string]bool{}
	for _, p := range phrases {
		if strings.HasPrefix(p, "from ") || strings.HasPrefix(p, "between ") {
			continue
		}
		if m := reHasYear.FindStringSubmatch(p); m != nil {
			said[m[1]] = true
		}
	}
	out := phrases[:0:0]
	for _, p := range phrases {
		if m := reYearOnly.FindStringSubmatch(p); m != nil && said[m[1]] {
			continue
		}
		out = append(out, p)
	}
	return out
}

func dimOf(f Field) model.Dimension {
	return model.Dimension{Table: f.Table, Column: f.Column, Noun: strings.ToLower(f.Column)}
}

// joinWith lists values: "a", "a or b", "a, b or c".
func joinWith(vals []string, word string) string {
	switch len(vals) {
	case 0:
		return ""
	case 1:
		return vals[0]
	}
	return strings.Join(vals[:len(vals)-1], ", ") + " " + word + " " + vals[len(vals)-1]
}

// maxListed is the most values a question lists for one filter. A filter
// with more would make a question nobody asks.
const maxListed = 8

// condWords words a condition for a question. where is set when the words
// are a clause ("where Amount is at least 10") rather than a phrase that
// follows the measure ("in Lagos"). The reason is set when it can't be
// said plainly.
func condWords(c *Cond) (text string, where bool, why string) {
	switch c.Op {
	case "and", "or":
		l, lw, why := condWords(c.L)
		if why != "" {
			return "", false, why
		}
		r, rw, why := condWords(c.R)
		if why != "" {
			return "", false, why
		}
		if !lw && !rw && c.Op == "and" {
			return l + " " + r, false, ""
		}
		return strings.TrimPrefix(asClause(l, lw), "where ") + " " + c.Op + " " + strings.TrimPrefix(asClause(r, rw), "where "), true, ""
	case "not":
		inner := c.L
		if inner.Op == "in" && len(inner.Fields) == 1 {
			if len(inner.Rows) > maxListed {
				return "", false, "one of its filters leaves out more values than a question can list"
			}
			var vals []string
			for _, r := range inner.Rows {
				vals = append(vals, litText(r[0]))
			}
			return inner.Fields[0].Column + " isn't " + joinWith(vals, "or"), true, ""
		}
		t, w, why := condWords(inner)
		if why != "" {
			return "", false, why
		}
		return "it isn't true that " + strings.TrimPrefix(asClause(t, w), "where "), true, ""
	case "in":
		if len(c.Rows) > maxListed {
			return "", false, "one of its filters keeps more values than a question can list"
		}
		if len(c.Rows) == 0 {
			return "", false, "one of its filters keeps no values"
		}
		if len(c.Fields) == 1 {
			var vals []string
			blank := false
			for _, r := range c.Rows {
				if r[0].Kind == LitNull {
					blank = true
					continue
				}
				vals = append(vals, litText(r[0]))
			}
			if blank {
				if len(vals) == 0 {
					return c.Fields[0].Column + " is blank", true, ""
				}
				return c.Fields[0].Column + " is " + joinWith(append(vals, "blank"), "or"), true, ""
			}
			return gen.FilterWords(dimOf(c.Fields[0]), joinWith(vals, "or")), false, ""
		}
		var rows []string
		for _, r := range c.Rows {
			var parts []string
			for i, l := range r {
				parts = append(parts, c.Fields[i].Column+" is "+litText(l))
			}
			rows = append(rows, strings.Join(parts, " and "))
		}
		return strings.Join(rows, ", or "), true, ""
	case "cmp":
		col := c.Fields[0].Column
		v := litText(c.Lit)
		if c.Lit.Kind == LitNull {
			if c.Cmp == 0 {
				return col + " is blank", true, ""
			}
			return "", false, "one of its filters compares with a blank value"
		}
		word := map[int]string{0: "is", 1: "is more than", 2: "is at least", 3: "is less than", 4: "is at most"}[c.Cmp]
		if c.Lit.Kind == LitDate {
			word = map[int]string{0: "is", 1: "is after", 2: "is on or after", 3: "is before", 4: "is on or before"}[c.Cmp]
		}
		return col + " " + word + " " + v, true, ""
	case "contains":
		return c.Fields[0].Column + ` contains "` + c.Lit.Text + `"`, true, ""
	case "starts":
		return c.Fields[0].Column + ` starts with "` + c.Lit.Text + `"`, true, ""
	case "range":
		t, w := rangeWords(c)
		return t, w, ""
	}
	return "", false, "one of its filters can't be said plainly"
}

// rangeWords words a range. A date range reads "from 1 October 2026 to 20
// December 2026"; an open end at midnight shows as the last day inside the
// range. where is false only for that "from ... to ..." phrase.
func rangeWords(c *Cond) (string, bool) {
	col := c.Fields[0].Column
	lo, hi := "", ""
	hiIn := true
	if c.Lo != nil {
		lo = litText(*c.Lo)
	}
	if c.Hi != nil {
		h := *c.Hi
		if c.HiOpen {
			t := h.Time
			if h.Kind == LitDate && t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 {
				h.Time = t.AddDate(0, 0, -1)
			} else {
				hiIn = false
			}
		}
		hi = litText(h)
	}
	isDate := (c.Lo != nil && c.Lo.Kind == LitDate) || (c.Hi != nil && c.Hi.Kind == LitDate)
	switch {
	case lo != "" && hi != "" && hiIn:
		if isDate {
			return "from " + lo + " to " + hi, false
		}
		return col + " is from " + lo + " to " + hi, true
	case lo != "" && hi != "":
		return col + " is from " + lo + " up to but not including " + hi, true
	case lo != "" && isDate:
		return col + " is on or after " + lo, true
	case lo != "":
		return col + " is at least " + lo, true
	case hi != "" && hiIn && isDate:
		return col + " is on or before " + hi, true
	case hi != "" && hiIn:
		return col + " is at most " + hi, true
	case hi != "" && isDate:
		return col + " is before " + hi, true
	case hi != "":
		return col + " is less than " + hi, true
	}
	return col + " has any value", true
}

func asClause(text string, where bool) string {
	if where && !strings.HasPrefix(text, "where ") {
		return "where " + text
	}
	return text
}
