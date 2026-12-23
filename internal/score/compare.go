// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package score

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
)

// Tolerance is how far an answer may be from the expected one and still pass.
type Tolerance struct {
	Rel float64 // 0.005 is 0.5%
	Abs float64 // used instead of Rel when set
}

// DefaultTolerance is 0.5% relative.
var DefaultTolerance = Tolerance{Rel: 0.005}

// ParseTolerance reads "0.5%" (relative) or "2" (absolute, in the answer's own unit).
func ParseTolerance(s string) (Tolerance, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return DefaultTolerance, nil
	}
	if strings.HasSuffix(s, "%") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "%")), 64)
		if err != nil || v < 0 || v > 100 {
			return Tolerance{}, fmt.Errorf("tolerance %q isn't a percentage between 0%% and 100%%", s)
		}
		return Tolerance{Rel: v / 100}, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return Tolerance{}, fmt.Errorf("tolerance %q isn't a number or a percentage like 0.5%%", s)
	}
	return Tolerance{Abs: v}, nil
}

// String prints the tolerance the way people write it.
func (t Tolerance) String() string {
	if t.Abs > 0 {
		return model.FormatPlain(t.Abs)
	}
	return model.FormatPlain(math.Round(t.Rel*100*1e6)/1e6) + "%"
}

// Allowed is the largest difference that still passes. Values near zero use an
// absolute floor, so an expected 0 doesn't demand an exact 0.0000.
func (t Tolerance) Allowed(expected float64, unit model.Unit) float64 {
	if t.Abs > 0 {
		return t.Abs
	}
	floor := 0.005 // half a cent, half a unit of anything counted in hundredths
	if unit == model.UnitPercent {
		floor = 0.0005 // 0.05 percentage points
	}
	return math.Max(t.Rel*math.Abs(expected), floor)
}

var refusal = regexp.MustCompile(`(?i)\b(i can(?:no|')t|i(?: am|'m) (?:not able|unable)|unable to|i don'?t (?:have|know)|no data (?:available|found)|not enough (?:data|information)|i couldn'?t find|there is no data|sorry)\b`)

// noAccess matches an agent saying it can't reach its data, in the words
// agents use. A Fabric data agent called by an identity without access to
// its semantic model said: "I can’t retrieve this because I don’t have
// access to the required sales-data artifact. Please grant access to
// artifact 63acb575-..." Another said the artifact "isn’t accessible". A
// reply that only says the query failed isn't matched: that can be any error.
var noAccess = regexp.MustCompile(`(?i)\b(?:(?:don|doesn)['’]?t|do(?:es)? not|no longer) have (?:the )?(?:required )?(?:access|permissions?)\b|\baccess (?:to [^.]{0,80} )?(?:is |was )?(?:currently )?denied\b|\b(?:permission|access) denied\b|\binsufficient (?:permissions?|privileges|access)\b|\bnot (?:authorized|authorised|permitted) to (?:access|read|query|view)\b|\bgrant (?:me |us )?access to\b|\bplease grant (?:me |us )?access\b|\b(?:(?:is|are|was|were)n['’]?t|(?:is|are|was|were) not) (?:currently )?accessible\b|\b(?:can(?:no|['’])?t|unable to|could(?:n['’]?t| not)) access (?:the |this |that |your )?(?:[\w-]+ ){0,3}(?:data|artifact|model|dataset|tables?|lakehouse|warehouse|source)s?\b`)

// NoAccessFix is the fix when the agent can't reach its data.
const NoAccessFix = "give the account or service principal the agent runs as access to the data the agent uses, such as its semantic model or tables."

// quoteReply quotes the start of a reply for an error line.
func quoteReply(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "..."
	}
	return strconv.Quote(s)
}

// NoAccess reports whether a reply says the agent can't reach its data.
func NoAccess(text string) bool { return noAccess.MatchString(text) }

// Judge decides pass, fail or unclear for one reply. A reply saying the
// agent can't reach its data is Errored with CauseNoAccess: the question
// wasn't answered, so it isn't scored.
func Judge(t model.Test, r *model.Reply, tol Tolerance) model.Result {
	res := model.Result{TestID: t.ID, Question: t.Question}
	if r == nil {
		res.Verdict = model.Unclear
		res.CauseText = "no reply"
		return res
	}
	res.Reply = r.Text
	res.AgentQuery = r.Query
	res.AgentDialect = r.Dialect
	if NoAccess(r.Text) {
		res.Verdict = model.Errored
		res.Cause = CauseNoAccess
		res.Error = "the agent can't access the data: " + quoteReply(r.Text)
		return res
	}
	if len(t.Expected.List) > 0 {
		return judgeList(t, r, res)
	}
	if t.Expected.Num == nil {
		res.Verdict = model.Errored
		res.Error = "this test has no expected answer"
		return res
	}
	exp := *t.Expected.Num

	got, raw, ok := pickNumber(t, r)
	if !ok {
		res.Verdict = model.Unclear
		switch {
		case refusal.MatchString(r.Text):
			res.CauseText = "the agent didn't answer"
		case asksBack(r.Text):
			res.CauseText = "the agent asked a question back"
		default:
			res.CauseText = "no number in reply"
		}
		return res
	}
	res.Got = model.NumAnswer(got)
	res.GotText = raw
	if alt, ok := otherReading(t); ok {
		// Two plausible definitions give different numbers, and nothing
		// says which one your team means: neither a pass nor a fail.
		res.Verdict = model.Ambiguous
		res.Cause, res.CauseAgent, res.CauseRight = CauseDefinition, alt.Agent, alt.Right
		res.CauseText = fmt.Sprintf("two readings: %s gives %s, %s gives %s", alt.Right, model.FormatPlain(exp), alt.Agent, model.FormatPlain(*alt.Value))
		return res
	}
	allowed := tol.Allowed(exp, t.Unit)
	diff := math.Abs(got - exp)
	// OffBy stays 0 when the right answer is 0: there is no relative error,
	// and infinity can't be written to JSON.
	if exp != 0 {
		res.OffBy = diff / math.Abs(exp)
	}
	if diff <= allowed {
		res.Verdict = model.Pass
		return res
	}
	res.Verdict = model.Fail
	if alt, ok := matchAlternate(t, got, tol); ok {
		res.Cause, res.CauseAgent, res.CauseRight = alt.Cause, alt.Agent, alt.Right
		if alt.Cause == CauseDefinition {
			// Right by another definition the database also supports.
			res.Verdict = model.Ambiguous
		}
		if alt.Cause == CauseChangeCount {
			// "How much did it change" can fairly be answered with a count.
			res.Verdict = model.Unclear
			res.CauseText = ChangeCountText
		}
	} else if year, ok := fiscalInReply(t.Question, r.Text); ok {
		res.Cause, res.CauseAgent, res.CauseRight = CauseFiscal, "fiscal "+year, "calendar "+year
	}
	return res
}

var (
	yearWord   = regexp.MustCompile(`\b(19|20)\d\d\b`)
	fiscalWord = regexp.MustCompile(`(?i)\bfiscal\b|\bFY\s?'?\d`)
)

// fiscalInReply finds a reply that says it answered for a fiscal year when
// the question named that year and didn't say fiscal: "in FY2026" for "in 2026".
func fiscalInReply(question, reply string) (string, bool) {
	if fiscalWord.MatchString(question) {
		return "", false
	}
	for _, y := range yearWord.FindAllString(question, -1) {
		re := regexp.MustCompile(`(?i)\b(?:FY\s?'?(?:` + y + `|` + y[2:] + `)|fiscal(?:\s+year)?\s+` + y + `)\b`)
		if re.MatchString(reply) {
			return y, true
		}
	}
	return "", false
}

// ChangeCountText is the reason given when a percent change was answered as a count.
const ChangeCountText = "answered the change as a count, not a percent"

// otherReading is another definition of a two-readings question that gives
// a different number. gen keeps only alternates whose value differs from
// the right answer.
func otherReading(t model.Test) (model.Alternate, bool) {
	if !t.Readings {
		return model.Alternate{}, false
	}
	for _, a := range t.Alternates {
		if a.Cause == CauseDefinition && a.Value != nil && a.Unit == "" {
			return a, true
		}
	}
	return model.Alternate{}, false
}

// matchAlternate finds the mistake whose answer the agent gave.
func matchAlternate(t model.Test, got float64, tol Tolerance) (model.Alternate, bool) {
	for _, a := range t.Alternates {
		if a.Value == nil {
			continue
		}
		unit := a.Unit
		if unit == "" {
			unit = t.Unit
		}
		if math.Abs(got-*a.Value) <= tol.Allowed(*a.Value, unit) {
			return a, true
		}
	}
	return model.Alternate{}, false
}

// pickNumber chooses the number in a reply that answers the question.
// Structured results win over text. In text, numbers that already appear in the
// question (years, "top 3") are skipped, years are skipped when there's anything
// else, and a number with the right kind of unit is preferred.
func pickNumber(t model.Test, r *model.Reply) (float64, string, bool) {
	if r.Rows != nil && len(r.Rows.Rows) == 1 && len(r.Rows.Rows[0]) >= 1 {
		row := r.Rows.Rows[0]
		if v := row[len(row)-1]; v.Num != nil {
			if t.Unit == model.UnitPercent {
				if p, ok := percentPointsIn(r.Text, *v.Num); ok {
					return *v.Num / 100, p.Raw, true
				}
			}
			return *v.Num, model.FormatPlain(*v.Num), true
		}
	}
	if len(r.Numbers) == 1 {
		return r.Numbers[0], model.FormatPlain(r.Numbers[0]), true
	}
	all := Extract(r.Text)
	if len(all) == 0 {
		return 0, "", false
	}
	inQuestion := map[float64]bool{}
	for _, q := range Extract(t.Question) {
		inQuestion[q.Value] = true
	}
	var cands []Number
	for _, n := range all {
		if inQuestion[n.Value] && !n.Scaled && !n.Percent && n.Currency == "" {
			continue
		}
		cands = append(cands, n)
	}
	if len(cands) > 1 {
		var noYears []Number
		for _, n := range cands {
			if !n.Year {
				noYears = append(noYears, n)
			}
		}
		if len(noYears) > 0 {
			cands = noYears
		}
	}
	if len(cands) == 0 {
		return 0, "", false
	}
	best := cands[0]
	for _, n := range cands {
		if fitsUnit(n, t.Unit) {
			best = n
			break
		}
	}
	return toUnit(best, t.Unit), best.Raw, true
}

// percentPointsIn finds a percentage in the text that is the result value
// written in percentage points: a query that returns 13.942 with a reply that
// says "13.94%". The value then means 13.942%, not 13.942 as a fraction. It
// must match to the precision the percentage was written with, so a fraction
// such as 0.139 written as "13.9%" never matches.
func percentPointsIn(text string, v float64) (Number, bool) {
	for _, n := range Extract(text) {
		if n.Percent && math.Abs(n.Value-v) <= 0.5*math.Pow(10, -float64(decimals(n.Raw)))+1e-9 {
			return n, true
		}
	}
	return Number{}, false
}

// decimals counts the digits after the decimal point in a number as written.
func decimals(raw string) int {
	i := strings.LastIndexAny(raw, ".")
	if i < 0 {
		return 0
	}
	d := 0
	for _, c := range raw[i+1:] {
		if c < '0' || c > '9' {
			break
		}
		d++
	}
	return d
}

func fitsUnit(n Number, u model.Unit) bool {
	switch u {
	case model.UnitPercent:
		return n.Percent
	case model.UnitCurrency:
		return n.Currency != "" || n.Scaled
	default:
		return !n.Percent
	}
}

// toUnit turns what was written into the unit of the expected answer.
// Percent answers are stored as fractions: "38.9%" gives 0.389. A bare number
// is read as written, never scaled: "0.389" is 0.389, and "345" stays 345,
// because a bare 345 is more often a count than 345 percent.
func toUnit(n Number, u model.Unit) float64 {
	if u == model.UnitPercent && n.Percent {
		return n.Value / 100
	}
	return n.Value
}

func asksBack(text string) bool {
	s := strings.TrimSpace(text)
	return strings.HasSuffix(s, "?")
}

func judgeList(t model.Test, r *model.Reply, res model.Result) model.Result {
	text := r.Text
	if r.Rows != nil {
		var b strings.Builder
		for _, row := range r.Rows.Rows {
			for _, v := range row {
				b.WriteString(v.Text + " ")
			}
			b.WriteString("\n")
		}
		text = b.String() + "\n" + text
	}
	lower := strings.ToLower(text)
	positions := make([]int, len(t.Expected.List))
	found := 0
	for i, item := range t.Expected.List {
		positions[i] = indexWord(lower, strings.ToLower(item))
		if positions[i] >= 0 {
			found++
		}
	}
	got := namesInOrder(t.Expected.List, positions)
	res.Got = model.Answer{List: got}
	res.GotText = strings.Join(got, ", ")
	if found == 0 {
		if len(Extract(text)) == 0 || refusal.MatchString(text) || asksBack(text) {
			res.Verdict = model.Unclear
			res.CauseText = "no list in reply"
			return res
		}
		res.Verdict = model.Fail
		return res
	}
	if found < len(t.Expected.List) {
		res.Verdict = model.Fail
		res.CauseText = fmt.Sprintf("%d of %d names", found, len(t.Expected.List))
		return res
	}
	for i := 1; i < len(positions); i++ {
		if positions[i] < positions[i-1] {
			res.Verdict = model.Fail
			res.CauseText = "right names, wrong order"
			return res
		}
	}
	res.Verdict = model.Pass
	return res
}

func namesInOrder(items []string, pos []int) []string {
	type p struct {
		name string
		at   int
	}
	var ps []p
	for i, it := range items {
		if pos[i] >= 0 {
			ps = append(ps, p{it, pos[i]})
		}
	}
	for i := 1; i < len(ps); i++ {
		for j := i; j > 0 && ps[j].at < ps[j-1].at; j-- {
			ps[j], ps[j-1] = ps[j-1], ps[j]
		}
	}
	out := make([]string, len(ps))
	for i := range ps {
		out[i] = ps[i].name
	}
	return out
}

// indexWord finds w in s on word boundaries.
func indexWord(s, w string) int {
	from := 0
	for {
		i := strings.Index(s[from:], w)
		if i < 0 {
			return -1
		}
		i += from
		before := i == 0 || !isWordByte(s[i-1])
		after := i+len(w) >= len(s) || !isWordByte(s[i+len(w)])
		if before && after {
			return i
		}
		from = i + 1
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
