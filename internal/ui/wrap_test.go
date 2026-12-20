// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package ui

import "testing"

func TestWrap(t *testing.T) {
	text := "one two three four " + Mode{Color: true}.Bold("five") + " https://adb-1234567890123456.7.azuredatabricks.net/sql/1.0/warehouses/abc"
	got := Wrap(text, 50)
	for _, l := range got {
		if Columns(l) > 50 {
			t.Errorf("line wider than 50: %q", l)
		}
	}
	if len(got) != 3 || got[0] != "one two three four \x1b[1mfive\x1b[0m https://" {
		t.Errorf("got %q", got)
	}
}
