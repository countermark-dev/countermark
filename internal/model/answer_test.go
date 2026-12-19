// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package model

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAnswerYAML(t *testing.T) {
	for _, v := range []float64{2699, 4812336.52, -5, 0, 0.0125, 1e20} {
		b, err := yaml.Marshal(struct{ Expected Answer }{Answer{Num: &v}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "!!") {
			t.Errorf("%v written with a tag: %s", v, b)
		}
		var back struct{ Expected Answer }
		if err := yaml.Unmarshal(b, &back); err != nil || back.Expected.Num == nil || *back.Expected.Num != v {
			t.Errorf("%v didn't read back: %s %v", v, b, err)
		}
	}
	b, _ := yaml.Marshal(struct{ Expected Answer }{Answer{Num: new(float64)}})
	if got := strings.TrimSpace(string(b)); got != "expected: 0" {
		t.Errorf("got %q", got)
	}
}
