// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/countermark-dev/countermark/internal/pbir"
)

// Limits on what a report folder may hold, so a wrong path can't make
// Countermark read a whole disk.
const (
	maxReportFiles = 5000
	maxReportBytes = 64 << 20
)

// ReadReportFolder reads a report from a Power BI project (PBIP) folder on
// disk: p is a <name>.Report folder, a folder that holds exactly one, or a
// .pbip file. It returns the .Report folder and its definition files by
// path, as Get Report Definition names them (definition.pbir,
// definition/report.json, ...). Nothing is sent anywhere.
// https://learn.microsoft.com/power-bi/developer/projects/projects-report
func ReadReportFolder(p string) (string, map[string]string, error) {
	if strings.TrimSpace(p) == "" {
		return "", nil, errors.New("no path: is set for it. Point path: at the report's Power BI project folder, like path: reports/Sales.Report")
	}
	dir, err := reportDir(p)
	if err != nil {
		return "", nil, err
	}
	// Every read goes through a root at the report folder, so a link inside
	// it can't lead out of it.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, fmt.Errorf("can't read the report folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	fsys := root.FS()
	files := map[string]string{}
	total := 0
	err = fs.WalkDir(fsys, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel != "." && rel != "definition" && !strings.HasPrefix(rel, "definition/") {
				return filepath.SkipDir
			}
			return nil
		}
		if rel != "definition.pbir" && rel != "report.json" && !(strings.HasPrefix(rel, "definition/") && strings.HasSuffix(rel, ".json")) {
			return nil
		}
		if len(files) >= maxReportFiles {
			return fmt.Errorf("the folder %s holds more than %d report files", dir, maxReportFiles)
		}
		b, err := fs.ReadFile(fsys, rel)
		if err != nil {
			return err
		}
		if total += len(b); total > maxReportBytes {
			return fmt.Errorf("the report files in %s are larger than %d MB", dir, maxReportBytes>>20)
		}
		files[rel] = string(b)
		return nil
	})
	if err != nil {
		return "", nil, fmt.Errorf("can't read the report folder: %w", err)
	}
	return dir, files, nil
}

// reportDir finds the .Report folder p names.
func reportDir(p string) (string, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("its path %s can't be read: %w. Point path: at the report's Power BI project folder, like path: reports/Sales.Report", p, err)
	}
	if !fi.IsDir() {
		if !strings.EqualFold(filepath.Ext(p), ".pbip") {
			return "", fmt.Errorf("its path %s is a file, not a Power BI project folder or a .pbip file", p)
		}
		return pbipReport(p)
	}
	if isReportDir(p) {
		return p, nil
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return "", fmt.Errorf("can't read the folder %s: %w", p, err)
	}
	var found []string
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".report") && isReportDir(filepath.Join(p, e.Name())) {
			found = append(found, filepath.Join(p, e.Name()))
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("the folder %s isn't a Power BI project report folder: it has no definition.pbir and no <name>.Report folder. "+
			"Save the report as a Power BI project (File, Save as, .pbip) and point path: at its .Report folder", p)
	}
	var names []string
	for _, f := range found {
		names = append(names, filepath.Base(f))
	}
	return "", fmt.Errorf("the folder %s holds %d reports (%s). Point path: at one of them", p, len(found), strings.Join(names, ", "))
}

func isReportDir(p string) bool {
	if _, err := os.Stat(filepath.Join(p, "definition.pbir")); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Join(p, "report.json")) // PBIR-Legacy: Parse says so
	return err == nil
}

// pbipReport reads a .pbip file for the report folder it points at.
func pbipReport(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("can't read %s: %w", file, err)
	}
	var f struct {
		Artifacts []struct {
			Report *struct {
				Path string `json:"path"`
			} `json:"report"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(trimBOM(b), &f); err != nil {
		return "", fmt.Errorf("%s isn't a .pbip file Countermark can read: %w", file, err)
	}
	for _, a := range f.Artifacts {
		if a.Report != nil && a.Report.Path != "" {
			dir := filepath.Join(filepath.Dir(file), filepath.FromSlash(a.Report.Path))
			if !isReportDir(dir) {
				return "", fmt.Errorf("%s points at %s, which has no definition.pbir", file, a.Report.Path)
			}
			return dir, nil
		}
	}
	return "", fmt.Errorf("%s names no report", file)
}

func trimBOM(b []byte) []byte {
	return []byte(strings.TrimPrefix(string(b), "\uFEFF"))
}

// localModel reads the semantic model's TMDL from the project folder, when
// the report binds to a model folder beside it (byPath). It gives hierarchy
// levels, calculation groups and units, with no permission at all.
func localModel(reportDir string, ref pbir.ModelRef) (*TMDLModel, string) {
	const without = ", so visuals with hierarchy levels are skipped, calculation groups can't be told from other tables, and units come from measure names"
	if ref.Path == "" || reportDir == "" {
		return nil, "the report binds to a published semantic model, and its definition is read only with api: true" + without
	}
	dir := filepath.Join(reportDir, filepath.FromSlash(strings.ReplaceAll(ref.Path, `\`, "/")))
	var parts []Part
	root, err := os.OpenRoot(dir)
	if err == nil {
		defer func() { _ = root.Close() }()
		fsys := root.FS()
		err = fs.WalkDir(fsys, "definition", func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(rel, ".tmdl") {
				return nil
			}
			if len(parts) >= maxReportFiles {
				return fmt.Errorf("more than %d files", maxReportFiles)
			}
			b, err := fs.ReadFile(fsys, rel)
			if err != nil {
				return err
			}
			parts = append(parts, Part{Path: path.Clean(rel), Payload: base64.StdEncoding.EncodeToString(b), PayloadType: "InlineBase64"})
			return nil
		})
	}
	if err == nil && len(parts) == 0 {
		err = errors.New("it has no TMDL files (a model.bim model isn't read)")
	}
	var tm *TMDLModel
	if err == nil {
		tm, err = ParseTMDL(parts)
	}
	if err != nil {
		return nil, "the semantic model folder " + ref.Path + " wasn't read (" + err.Error() + ")" + without
	}
	return tm, ""
}
