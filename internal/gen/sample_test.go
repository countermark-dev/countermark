// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"fmt"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

func TestSample(t *testing.T) {
	var tests []model.Test
	for i := range 60 {
		src, kind := "metric-view:a", "single"
		switch {
		case i%10 == 0:
			src, kind = "example-sql:s", "example"
		case i%3 == 0:
			kind = "top"
		}
		tests = append(tests, model.Test{ID: fmt.Sprintf("t%02d", i), Source: src, Kind: kind})
	}
	got := Sample(tests, 6, 7)
	if len(got) != 6 {
		t.Fatalf("%d tests", len(got))
	}
	seen := map[string]bool{}
	for i, tt := range got {
		seen[tt.Source+"|"+tt.Kind] = true
		if i > 0 && got[i-1].ID >= tt.ID {
			t.Fatal("order changed")
		}
	}
	if len(seen) != 3 {
		t.Fatalf("groups %v", seen)
	}
	again := Sample(tests, 6, 7)
	for i := range got {
		if got[i].ID != again[i].ID {
			t.Fatal("not the same with the same seed")
		}
	}
	if len(Sample(tests, 100, 7)) != 60 || len(Sample(tests, 0, 7)) != 60 {
		t.Fatal("n out of range changed the tests")
	}
}

func TestOnlyTrueFalse(t *testing.T) {
	for _, c := range []struct {
		vals []string
		want bool
	}{
		{[]string{"True", "False"}, true},
		{[]string{"false"}, true},
		{[]string{"True", "US"}, false},
		{nil, false},
	} {
		if got := onlyTrueFalse(c.vals); got != c.want {
			t.Errorf("onlyTrueFalse(%v) = %v, want %v", c.vals, got, c.want)
		}
	}
}
