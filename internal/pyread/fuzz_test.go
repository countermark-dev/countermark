// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package pyread

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzRead checks that no input makes Read panic: agents write anything.
func FuzzRead(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.py")
	for _, name := range files {
		if b, err := os.ReadFile(name); err == nil {
			f.Add(string(b))
		}
	}
	f.Add("df[(df['a'] >= '2026-01-01') & (df.b.str.lower() == 'x')].groupby('c')['d'].sum().nlargest(3)")
	f.Add("s.query(\"a == 1 and b > @x\")['c'].mean()")
	f.Fuzz(func(t *testing.T, src string) {
		q, err := Read(src)
		if err == nil {
			q.Period()
		}
	})
}
