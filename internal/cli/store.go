// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// RunsDir is where runs are saved, next to countermark.yaml.
const RunsDir = ".countermark/runs"

// store saves and loads runs in one folder.
type store struct{ dir string }

func (s store) path(id string) string { return filepath.Join(s.dir, id+".json") }

func (s store) save(r *model.Run) (string, error) {
	// Saved runs hold questions and answers, so only the user can open the folder.
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	p := s.path(r.ID)
	return p, gen.WriteFileAtomic(p, b)
}

func (s store) load(id string) (*model.Run, error) {
	b, err := os.ReadFile(s.path(id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no saved run called %s", id)
		}
		return nil, err
	}
	var r model.Run
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("saved run %s doesn't parse: %w", id, err)
	}
	return &r, nil
}

// ids lists saved runs, oldest first. Run IDs start with the time, so names sort in order.
func (s store) ids() []string {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if n := e.Name(); !e.IsDir() && strings.HasSuffix(n, ".json") {
			out = append(out, strings.TrimSuffix(n, ".json"))
		}
	}
	sort.Strings(out)
	return out
}

// latest returns the newest run that matches keep, or nil.
func (s store) latest(keep func(*model.Run) bool) *model.Run {
	ids := s.ids()
	for i := len(ids) - 1; i >= 0; i-- {
		r, err := s.load(ids[i])
		if err == nil && (keep == nil || keep(r)) {
			return r
		}
	}
	return nil
}

// before returns the newest finished run older than id.
func (s store) before(id string) *model.Run {
	ids := s.ids()
	for i := len(ids) - 1; i >= 0; i-- {
		if ids[i] >= id {
			continue
		}
		if r, err := s.load(ids[i]); err == nil && r.Finished {
			return r
		}
	}
	return nil
}

// newID names a run by its start time, to the millisecond, so IDs sort by
// time. A clash with a saved run gets a suffix.
func (s store) newID(t time.Time) string {
	id := t.UTC().Format("20060102-150405.000")
	for i := 2; ; i++ {
		if _, err := os.Stat(s.path(id)); err != nil {
			return id
		}
		id = fmt.Sprintf("%s-%d", t.UTC().Format("20060102-150405.000"), i)
	}
}

func finished(r *model.Run) bool { return r.Finished }

// openBrowser opens a file in the default browser.
func openBrowser(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", abs)
	case "darwin":
		cmd = exec.Command("open", abs)
	default:
		cmd = exec.Command("xdg-open", abs)
	}
	return cmd.Start()
}
