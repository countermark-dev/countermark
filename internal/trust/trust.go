// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package trust records what a run was made from and checks it again
// later: the config and test files by hash, the data by the whole-table
// value of every measure the tests use, and the score by working it out
// again from the recorded answers.
package trust

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// FileSHA256 hashes a file with line endings made the same, so a checkout
// on Windows and one on Linux hash alike. A missing file hashes as "".
func FileSHA256(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	b = []byte(strings.ReplaceAll(string(b), "\r\n", "\n"))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Probe is one whole-table query: a measure with no filters, or a row
// count in table mode.
type probe struct {
	table, name string
	q           model.Query
}

func probes(tests []model.Test) []probe {
	seen := map[string]bool{}
	var out []probe
	for _, t := range tests {
		if t.Query == nil {
			continue
		}
		var p probe
		switch {
		case t.Query.Table != "":
			p = probe{table: t.Query.Table, name: "rows", q: model.Query{Table: t.Query.Table, Agg: model.AggCount}}
		case t.Query.Measure != "" && !strings.Contains(t.Query.Measure, "~"):
			table := t.Source
			if i := strings.Index(table, ":"); i >= 0 {
				table = table[i+1:]
			}
			p = probe{table: table, name: t.Query.Measure, q: model.Query{Measure: t.Query.Measure}}
		default:
			continue
		}
		k := p.table + "\x00" + p.name
		if !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].table != out[j].table {
			return out[i].table < out[j].table
		}
		return out[i].name < out[j].name
	})
	return out
}

// Fingerprint works out each table's fingerprint: one query per measure the
// tests use, with no filters. A query that fails is kept with its error, so
// verify can tell a change from a failure.
func Fingerprint(ctx context.Context, eng model.QueryEngine, tests []model.Test) []model.DataPrint {
	var out []model.DataPrint
	idx := map[string]int{}
	for _, p := range probes(tests) {
		mv := model.MeasureValue{Measure: p.name}
		text, err := eng.Compile(p.q)
		if err == nil {
			var r *model.ResultTable
			if r, err = eng.Execute(ctx, text); err == nil {
				if len(r.Rows) == 1 && len(r.Rows[0]) >= 1 && r.Rows[0][len(r.Rows[0])-1].Num != nil {
					v := *r.Rows[0][len(r.Rows[0])-1].Num
					mv.Value = &v
				} else {
					mv.Error = "no number"
				}
			}
		}
		if err != nil {
			mv.Error = err.Error()
		}
		i, ok := idx[p.table]
		if !ok {
			i = len(out)
			idx[p.table] = i
			out = append(out, model.DataPrint{Table: p.table})
		}
		out[i].Values = append(out[i].Values, mv)
	}
	for i := range out {
		out[i].SHA256 = printHash(out[i].Values)
	}
	return out
}

func printHash(vs []model.MeasureValue) string {
	h := sha256.New()
	for _, v := range vs {
		val := "error"
		if v.Value != nil {
			val = fmt.Sprintf("%.6g", *v.Value)
		}
		fmt.Fprintf(h, "%s=%s\n", v.Measure, val)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// DataChange is one table whose fingerprint differs.
type DataChange struct {
	Table, Measure string
	Was, Now       string
}

// CompareData lists what changed between two sets of fingerprints.
func CompareData(was, now []model.DataPrint) []DataChange {
	val := func(v model.MeasureValue) string {
		if v.Value == nil {
			if v.Error != "" {
				return "an error"
			}
			return "no number"
		}
		return model.FormatPlain(*v.Value)
	}
	nowBy := map[string]map[string]model.MeasureValue{}
	for _, d := range now {
		m := map[string]model.MeasureValue{}
		for _, v := range d.Values {
			m[v.Measure] = v
		}
		nowBy[d.Table] = m
	}
	var out []DataChange
	for _, d := range was {
		for _, v := range d.Values {
			n, ok := nowBy[d.Table][v.Measure]
			if !ok {
				out = append(out, DataChange{Table: d.Table, Measure: v.Measure, Was: val(v), Now: "not checked"})
				continue
			}
			if !same(v.Value, n.Value) {
				out = append(out, DataChange{Table: d.Table, Measure: v.Measure, Was: val(v), Now: val(n)})
			}
		}
	}
	return out
}

func same(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return math.Abs(*a-*b) <= 1e-9*math.Max(1, math.Abs(*a))
}

// Recheck works the run's score out again from its recorded results, and
// checks every scored numeric verdict against the recorded number and the
// right answer, with the run's tolerance. It returns the score it worked
// out, how many verdicts it checked, and each one that doesn't hold.
func Recheck(r *model.Run) (sc, checked int, wrong []string) {
	_, sc = score.Summarize(r.Tests, r.Results, r.Headline)
	tol, err := score.ParseTolerance(r.Tolerance)
	if err != nil {
		tol = score.DefaultTolerance
	}
	tests := map[string]model.Test{}
	for _, t := range r.Tests {
		tests[t.ID] = t
	}
	for _, res := range r.Results {
		t, ok := tests[res.TestID]
		if !ok || t.Expected.Num == nil || res.Got.Num == nil || len(res.Attempts) > 0 {
			continue
		}
		within := math.Abs(*res.Got.Num-*t.Expected.Num) <= tol.Allowed(*t.Expected.Num, t.Unit)
		switch res.Verdict {
		case model.Pass:
			checked++
			if !within {
				wrong = append(wrong, fmt.Sprintf("%s passed, but %s isn't within %s of %s", t.ID, model.FormatPlain(*res.Got.Num), r.Tolerance, model.FormatPlain(*t.Expected.Num)))
			}
		case model.Fail, model.Ambiguous:
			checked++
			if within {
				wrong = append(wrong, fmt.Sprintf("%s is %s, but %s is within %s of %s", t.ID, res.Verdict, model.FormatPlain(*res.Got.Num), r.Tolerance, model.FormatPlain(*t.Expected.Num)))
			}
		}
	}
	return sc, checked, wrong
}
