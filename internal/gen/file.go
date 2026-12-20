// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package gen

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/model"
)

// DefaultTestsPath is where gen writes tests.
const DefaultTestsPath = "tests/countermark.tests.yaml"

const fileHeader = `# Countermark tests. Written by "countermark gen". Format 1.
# Safe to edit and review. gen only rewrites tests whose source changed.
# To add your own test, add an entry with "question" and "expected".
# Docs: https://countermark.sh/docs/tests-file
`

// ReadTests reads a test file. A missing file gives no tests and no error.
func ReadTests(path string) ([]model.Test, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var tests []model.Test
	if err := yaml.Unmarshal(b, &tests); err != nil {
		return nil, fmt.Errorf("%s doesn't parse: %w", path, err)
	}
	for i := range tests {
		t := &tests[i]
		if t.Question == "" {
			return nil, fmt.Errorf("%s: test %d has no question", path, i+1)
		}
		if t.ID == "" {
			return nil, fmt.Errorf("%s: test %q has no id", path, t.Question)
		}
		if t.Grade == "" {
			t.Grade = model.GradeB // hand-written
		}
		if !t.Grade.Valid() {
			return nil, fmt.Errorf("%s: test %s has grade %q, which should be A, B or C", path, t.ID, t.Grade)
		}
		if t.Unit == "" {
			t.Unit = guessUnit(t)
		}
	}
	return tests, nil
}

func guessUnit(t *model.Test) model.Unit {
	if len(t.Expected.List) > 0 {
		return model.UnitList
	}
	return model.UnitNumber
}

// WriteTests writes the test file, creating its folder.
func WriteTests(path string, tests []model.Test) error {
	var buf bytes.Buffer
	buf.WriteString(fileHeader)
	if len(tests) == 0 {
		buf.WriteString("[]\n")
	} else {
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(tests); err != nil {
			return err
		}
		if err := enc.Close(); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return WriteFileAtomic(path, buf.Bytes())
}

// WriteFileAtomic writes to a temporary file, then renames it into place,
// so a crash never leaves half a file behind.
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Describe is a short label for a test's source, for people: "Sales semantic model".
func Describe(source string) string {
	kind, name, _ := strings.Cut(source, ":")
	switch kind {
	case "semantic-model":
		return name + " semantic model"
	case "example-queries":
		return "Example queries on " + name
	case "verified-queries":
		return "Verified queries in " + name
	case "metric-view":
		return name + " metric view"
	case "semantic-view":
		return name + " semantic view"
	case "file":
		return filepath.Base(name)
	case "table":
		return name + " table"
	case "", "manual":
		return "Written by hand"
	}
	return source
}
