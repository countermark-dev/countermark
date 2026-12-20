// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// Progress is called after each answer.
type Progress func(done, total int)

// Failed is a test whose answer couldn't be worked out.
type Failed struct {
	Test model.Test
	Err  error
}

// Answer compiles each test's query, runs it on the engine and stores the result.
// Tests that already have an expected answer (from a question file) are left alone.
// Tests whose query fails or returns nothing are dropped and reported.
// Alternates are worked out in the same batches; one that fails is dropped
// quietly, because it only helps name a mistake. A definition alternate is
// different: without its value an ambiguous answer would be called wrong,
// so when it fails the test fails too.
func Answer(ctx context.Context, eng model.QueryEngine, computedBy string, now time.Time, tests []model.Test, progress Progress) ([]model.Test, []Failed, error) {
	type ref struct{ test, alt, part int } // alt -1 is the test itself; part 1 is an alternate's Less
	var texts []string
	var refs []ref
	compileErr := map[int]error{}
	defErr := map[int]error{} // a definition alternate that couldn't be worked out
	run := map[int]bool{}
	tests = append([]model.Test(nil), tests...)
	for i := range tests {
		t := &tests[i]
		if !t.Expected.IsZero() {
			continue
		}
		if t.QueryText == "" && t.Query != nil {
			text, err := eng.Compile(*t.Query)
			if err != nil {
				compileErr[i] = err
				continue
			}
			t.QueryText = text
		}
		run[i] = true
		texts, refs = append(texts, t.QueryText), append(refs, ref{i, -1, 0})
		t.Alternates = append([]model.Alternate(nil), t.Alternates...)
		for a := range t.Alternates {
			alt := &t.Alternates[a]
			alt.Value = nil
			parts := []struct {
				q    *model.Query
				text *string
			}{{alt.Query, &alt.QueryText}, {alt.Less, &alt.LessText}}
			for k, p := range parts {
				if p.q == nil {
					continue
				}
				if *p.text == "" {
					text, err := eng.Compile(*p.q)
					if err != nil {
						if alt.Cause == score.CauseDefinition && defErr[i] == nil {
							defErr[i] = fmt.Errorf("another definition, %s, couldn't be worked out: %w", alt.Agent, err)
						}
						continue
					}
					*p.text = text
				}
				texts, refs = append(texts, *p.text), append(refs, ref{i, a, k})
			}
		}
	}

	res, errs, err := executeAll(ctx, eng, texts, progress)
	if err != nil {
		return nil, nil, err
	}
	type got struct {
		table *model.ResultTable
		err   error
		ran   bool
	}
	main := map[int]got{}
	altVals := map[[3]int]float64{}
	for k, r := range refs {
		if r.alt < 0 {
			main[r.test] = got{res[k], errs[k], true}
			continue
		}
		if errs[k] != nil {
			if alt := tests[r.test].Alternates[r.alt]; alt.Cause == score.CauseDefinition && defErr[r.test] == nil {
				defErr[r.test] = fmt.Errorf("another definition, %s, couldn't be worked out: %w", alt.Agent, errs[k])
			}
			continue
		}
		if a, ok := fromTable(res[k], model.UnitNumber); ok && a.Num != nil {
			altVals[[3]int{r.test, r.alt, r.part}] = *a.Num
		}
	}

	var out []model.Test
	var failed []Failed
	for i, t := range tests {
		j := main[i]
		switch {
		case !t.Expected.IsZero():
			out = append(out, t)
			continue
		case compileErr[i] != nil:
			failed = append(failed, Failed{t, compileErr[i]})
			continue
		case !run[i]:
			failed = append(failed, Failed{t, fmt.Errorf("the test has no query")})
			continue
		case j.err != nil:
			failed = append(failed, Failed{t, j.err})
			continue
		case defErr[i] != nil:
			failed = append(failed, Failed{t, defErr[i]})
			continue
		}
		ans, ok := fromTable(j.table, t.Unit)
		if !ok {
			failed = append(failed, Failed{t, fmt.Errorf("the query returned nothing")})
			continue
		}
		if ans.List != nil && t.Unit == "" {
			t.Unit = model.UnitList
		}
		t.Expected = ans
		if t.Kind != KindReport || t.ComputedBy == "" {
			// A report test says how its own answer is worked out.
			t.ComputedBy = computedBy
		}
		t.ComputedAt = now.UTC().Truncate(time.Second)
		t.Alternates = keptAlternates(t, i, altVals)
		out = append(out, t)
	}
	return out, failed, nil
}

// keptAlternates keeps the alternates whose values were worked out and that
// differ from the right answer: a mistake that gives the right number can't
// be told apart from a right answer.
func keptAlternates(t model.Test, i int, vals map[[3]int]float64) []model.Alternate {
	var kept []model.Alternate
	for a, alt := range t.Alternates {
		v, ok := vals[[3]int{i, a, 0}]
		if !ok {
			continue
		}
		if alt.Less != nil {
			less, ok := vals[[3]int{i, a, 1}]
			if !ok {
				continue
			}
			v -= less
		}
		if t.Expected.Num != nil && alt.Unit == "" && math.Abs(v-*t.Expected.Num) <= 1e-9*math.Max(1, math.Abs(v)) {
			continue
		}
		alt.Value = &v
		kept = append(kept, alt)
	}
	return kept
}

// executeAll runs queries in batches when the engine can, one at a time
// otherwise. Each query gets its own result or error.
func executeAll(ctx context.Context, eng model.QueryEngine, texts []string, progress Progress) ([]*model.ResultTable, []error, error) {
	res := make([]*model.ResultTable, len(texts))
	errs := make([]error, len(texts))
	batch, canBatch := eng.(model.BatchEngine)
	step := 1
	if canBatch {
		step = 100
	}
	for k := 0; k < len(texts); k += step {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		end := min(k+step, len(texts))
		if canBatch {
			r, e := batch.ExecuteBatch(ctx, texts[k:end])
			copy(res[k:end], r)
			copy(errs[k:end], e)
		} else {
			res[k], errs[k] = eng.Execute(ctx, texts[k])
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if progress != nil {
			progress(end, len(texts))
		}
	}
	return res, errs, nil
}

// fromTable reads a one-value result or a one-column list.
func fromTable(t *model.ResultTable, unit model.Unit) (model.Answer, bool) {
	if t == nil || len(t.Rows) == 0 {
		return model.Answer{}, false
	}
	if unit != model.UnitList && len(t.Rows) == 1 {
		row := t.Rows[0]
		v := row[len(row)-1]
		if v.Num != nil {
			if math.IsNaN(*v.Num) || math.IsInf(*v.Num, 0) {
				return model.Answer{}, false
			}
			return model.NumAnswer(*v.Num), true
		}
		if f, err := strconv.ParseFloat(v.Text, 64); err == nil {
			return model.NumAnswer(f), true
		}
	}
	var list []string
	for _, row := range t.Rows {
		if len(row) == 0 {
			continue
		}
		v := row[0]
		if v.Text != "" {
			list = append(list, v.Text)
		} else if v.Num != nil {
			list = append(list, model.FormatPlain(*v.Num))
		}
	}
	if len(list) == 0 {
		return model.Answer{}, false
	}
	return model.Answer{List: list}, true
}

var nonWord = regexp.MustCompile(`[^a-z0-9%]+`)

// NormQuestion makes two ways of writing the same question compare equal.
func NormQuestion(q string) string {
	return strings.TrimSpace(nonWord.ReplaceAllString(strings.ToLower(q), " "))
}

// Reconcile drops duplicates and marks source conflicts.
// Tests earlier in the list win a tie, so pass higher-trust sources first.
// Two tests are the same question when their question text or query matches.
// Same answer: the later one is a duplicate and is dropped.
// Different answers: both are marked as a conflict and kept out of the score.
func Reconcile(tests []model.Test, tol score.Tolerance) (kept []model.Test, dropped int) {
	byQ := map[string]int{}
	byKey := map[string]int{}
	drop := map[int]bool{}
	for i := range tests {
		t := &tests[i]
		j, found := -1, false
		if k, ok := byQ[NormQuestion(t.Question)]; ok {
			j, found = k, true
		} else if t.Query != nil {
			if k, ok := byKey[t.Query.Key()]; ok {
				j, found = k, true
			}
		}
		if !found {
			byQ[NormQuestion(t.Question)] = i
			if t.Query != nil {
				byKey[t.Query.Key()] = i
			}
			continue
		}
		o := &tests[j]
		if o.Source == t.Source && o.Kind == t.Kind && o.Query != nil && t.Query != nil && o.Query.Key() == t.Query.Key() {
			drop[i] = true // the same question twice from one source
			keepHistory(o, t)
			continue
		}
		if sameAnswer(o.Expected, t.Expected, t.Unit, tol) {
			drop[i] = true
			keepHistory(o, t)
			continue
		}
		o.Status, t.Status = model.StatusConflict, model.StatusConflict
		o.ConflictOf, t.ConflictOf = "#"+strconv.Itoa(i), "#"+strconv.Itoa(j)
	}
	idx := map[int]int{}
	for i, t := range tests {
		if drop[i] {
			dropped++
			continue
		}
		idx[i] = len(kept)
		kept = append(kept, t)
	}
	// Conflict links point at list positions until IDs are assigned.
	for i := range kept {
		if kept[i].ConflictOf != "" && strings.HasPrefix(kept[i].ConflictOf, "#") {
			n, _ := strconv.Atoi(kept[i].ConflictOf[1:])
			kept[i].ConflictOf = "#" + strconv.Itoa(idx[n])
		}
	}
	return kept, dropped
}

// keepHistory marks the test kept as from history when the duplicate
// dropped was: one test, history-backed.
func keepHistory(kept *model.Test, dropped *model.Test) {
	if !dropped.FromHistory() {
		return
	}
	if !kept.FromHistory() {
		kept.Origin = model.OriginHistory
		if kept.Notes == "" {
			kept.Notes = model.HistoryNote(dropped.HistoryQueries)
		}
	}
	if dropped.HistoryQueries > kept.HistoryQueries {
		kept.HistoryQueries = dropped.HistoryQueries
		if isHistoryNote(kept.Notes) {
			kept.Notes = model.HistoryNote(kept.HistoryQueries)
		}
	}
}

// isHistoryNote reports whether a test's notes are only the history note
// gen writes.
func isHistoryNote(n string) bool {
	return strings.HasPrefix(n, "based on ") && strings.HasSuffix(n, " from history")
}

func sameAnswer(a, b model.Answer, unit model.Unit, tol score.Tolerance) bool {
	if a.Num != nil && b.Num != nil {
		return math.Abs(*a.Num-*b.Num) <= tol.Allowed(*a.Num, unit)
	}
	if len(a.List) > 0 && len(a.List) == len(b.List) {
		for i := range a.List {
			if !strings.EqualFold(a.List[i], b.List[i]) {
				return false
			}
		}
		return true
	}
	return false
}

// Change is one difference between the old and new test file.
type Change struct {
	ID       string
	Question string
	What     string // "added", "changed", "removed"
}

// Merge keeps IDs stable across runs. A new test that matches an old one keeps
// its ID; if what it was built from is unchanged, the old test is kept as it
// was (including hand edits). New tests get the next free ID.
func Merge(old, fresh []model.Test) ([]model.Test, []Change) {
	match := func(t model.Test) string {
		if t.Query != nil {
			return t.Source + "|q|" + t.Query.Key()
		}
		return t.Source + "|t|" + NormQuestion(t.Question)
	}
	oldBy := map[string]model.Test{}
	maxID := 0
	for _, t := range old {
		oldBy[match(t)] = t
		if n, ok := idNumber(t.ID); ok && n > maxID {
			maxID = n
		}
	}
	var out []model.Test
	var changes []Change
	seen := map[string]bool{}
	posToID := map[int]string{}
	for i, t := range fresh {
		k := match(t)
		seen[k] = true
		if o, ok := oldBy[k]; ok {
			if o.SourceHash == t.SourceHash && o.Status == t.Status {
				// Kept as it was, hand edits and all, but the mistakes to
				// look for and the period are worked out fresh each time.
				o.Alternates, o.Relative = t.Alternates, t.Relative
				// So is whether it's from history, and how many queries.
				o.Origin, o.HistoryQueries = t.Origin, t.HistoryQueries
				switch {
				case t.FromHistory() && (o.Notes == "" || isHistoryNote(o.Notes)):
					o.Notes = t.Notes
				case !t.FromHistory() && isHistoryNote(o.Notes):
					o.Notes = ""
				}
				posToID[i] = o.ID
				out = append(out, o)
				continue
			}
			t.ID = o.ID
			t.Phrasings = keepPhrasings(o, t)
			changes = append(changes, Change{ID: t.ID, Question: t.Question, What: "changed"})
		} else {
			maxID++
			t.ID = FormatID(maxID)
			changes = append(changes, Change{ID: t.ID, Question: t.Question, What: "added"})
		}
		posToID[i] = t.ID
		out = append(out, t)
	}
	// Resolve conflict links from list positions to IDs.
	for i := range out {
		if strings.HasPrefix(out[i].ConflictOf, "#") {
			n, _ := strconv.Atoi(out[i].ConflictOf[1:])
			out[i].ConflictOf = posToID[n]
		}
	}
	for _, t := range old {
		if seen[match(t)] {
			continue
		}
		if IsHandWritten(t) {
			out = append(out, t) // hand-written tests always stay
			continue
		}
		changes = append(changes, Change{ID: t.ID, Question: t.Question, What: "removed"})
	}
	SortForFile(out)
	return out, changes
}

// keepPhrasings is the phrasings of a test gen writes again: the fresh
// ones, then every old phrasing gen doesn't write now, so phrasings someone
// added to the tests file by hand stay. The query is the same, so they
// still ask the same thing.
func keepPhrasings(old, fresh model.Test) []string {
	out := append([]string(nil), fresh.Phrasings...)
	seen := map[string]bool{NormQuestion(fresh.Question): true}
	for _, p := range fresh.Phrasings {
		seen[NormQuestion(p)] = true
	}
	for _, p := range old.Phrasings {
		if k := NormQuestion(p); strings.TrimSpace(p) != "" && !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}

// IsHandWritten reports whether someone added the test to the file by hand.
func IsHandWritten(t model.Test) bool { return t.Source == "" || strings.HasPrefix(t.Source, "manual") }

// FormatID writes test IDs as t-0001.
func FormatID(n int) string { return fmt.Sprintf("t-%04d", n) }

func idNumber(id string) (int, bool) {
	if !strings.HasPrefix(id, "t-") {
		return 0, false
	}
	n, err := strconv.Atoi(id[2:])
	return n, err == nil
}
