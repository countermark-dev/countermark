// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// Explainer labels failure causes for the sample, using the model's measure definitions.
func Explainer() func(t model.Test, r model.Result) score.Cause {
	exprs := map[string]string{}
	for _, m := range Catalog().Measures {
		exprs[m.Name] = m.Expression
	}
	return func(t model.Test, r model.Result) score.Cause {
		return score.ExplainFailure(t, t.QueryText, r, exprs)
	}
}
