// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"math/rand/v2"
	"sort"

	"github.com/countermark-dev/countermark/internal/model"
)

// Sample picks n tests for a small trial run. It's random but seeded, so the
// same seed picks the same tests, and stratified: tests are grouped by source
// and kind, and the groups take turns, so a small sample still touches every
// source and kind. The picked tests keep their order.
func Sample(tests []model.Test, n int, seed int64) []model.Test {
	if n <= 0 || n >= len(tests) {
		return tests
	}
	groups := map[string][]int{}
	var keys []string
	for i, t := range tests {
		k := t.Source + "|" + t.Kind
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], i)
	}
	sort.Strings(keys)
	r := rand.New(rand.NewPCG(uint64(seed), 0x5a3b1e))
	r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	for _, k := range keys {
		g := groups[k]
		r.Shuffle(len(g), func(i, j int) { g[i], g[j] = g[j], g[i] })
	}
	picked := map[int]bool{}
	for round := 0; len(picked) < n; round++ {
		took := false
		for _, k := range keys {
			if len(picked) == n {
				break
			}
			if g := groups[k]; round < len(g) {
				picked[g[round]] = true
				took = true
			}
		}
		if !took {
			break
		}
	}
	out := make([]model.Test, 0, n)
	for i, t := range tests {
		if picked[i] {
			out = append(out, t)
		}
	}
	return out
}
